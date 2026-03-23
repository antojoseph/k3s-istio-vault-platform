package main

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/spiffeutil"
	"github.com/golang-jwt/jwt/v5"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

type authError struct {
	Code  string
	Cause error
	KeyID string
}

func (e *authError) Error() string {
	if e == nil {
		return ""
	}
	return e.Code
}

func (e *authError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

type oauthVerifier struct {
	client           *http.Client
	jwksURL          string
	expectedIssuer   string
	expectedAudience string
	refreshInterval  time.Duration

	mu          sync.RWMutex
	keys        map[string]*rsa.PublicKey
	lastRefresh time.Time
}

type tokenClaims struct {
	jwt.RegisteredClaims
	Scope    string   `json:"scope,omitempty"`
	SCP      []string `json:"scp,omitempty"`
	TokenUse string   `json:"token_use,omitempty"`
	RunID    string   `json:"run_id,omitempty"`
	CNF   struct {
		X5TS256 string `json:"x5t#S256"`
	} `json:"cnf"`
}

type tokenPreview struct {
	Claims *tokenClaims
	KeyID  string
}

func (c *tokenClaims) scopes() []string {
	if len(c.SCP) > 0 {
		return append([]string(nil), c.SCP...)
	}
	if strings.TrimSpace(c.Scope) == "" {
		return nil
	}
	return strings.Fields(c.Scope)
}

func newSPIFFEHTTPClient(source *workloadapi.X509Source, expectedServerID string) (*http.Client, error) {
	authorizer, err := spiffeutil.AuthorizerForStrings([]string{expectedServerID})
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsconfig.MTLSClientConfig(source, source, authorizer)
	return &http.Client{Transport: transport}, nil
}

func newOAuthVerifier(ctx context.Context, client *http.Client, jwksURL, expectedIssuer, expectedAudience string, refreshInterval time.Duration) (*oauthVerifier, error) {
	if refreshInterval <= 0 {
		refreshInterval = time.Minute
	}
	verifier := &oauthVerifier{
		client:           client,
		jwksURL:          jwksURL,
		expectedIssuer:   expectedIssuer,
		expectedAudience: expectedAudience,
		refreshInterval:  refreshInterval,
		keys:             map[string]*rsa.PublicKey{},
	}
	if err := verifier.refresh(ctx, "startup", ""); err != nil {
		return nil, err
	}
	return verifier, nil
}

func requestAccessToken(ctx context.Context, client *http.Client, tokenURL, scope string) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	if scope != "" {
		form.Set("scope", scope)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("build token request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("do token request: %w", err)
	}
	defer response.Body.Close()

	var payload struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode token response: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		if payload.Error == "" {
			payload.Error = response.Status
		}
		return "", fmt.Errorf("token request failed: %s", payload.Error)
	}
	if payload.AccessToken == "" {
		return "", errors.New("token response missing access_token")
	}
	return payload.AccessToken, nil
}

func fetchOAuthPublicKeys(ctx context.Context, client *http.Client, jwksURL string) (map[string]*rsa.PublicKey, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build jwks request: %w", err)
	}

	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch jwks: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch jwks: unexpected status %s", response.Status)
	}

	var payload struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode jwks: %w", err)
	}

	keys := make(map[string]*rsa.PublicKey)
	for _, key := range payload.Keys {
		if key.Kty != "RSA" {
			continue
		}
		if key.Use != "" && key.Use != "sig" {
			continue
		}
		if key.Alg != "" && key.Alg != "RS256" {
			continue
		}

		modulus, err := base64.RawURLEncoding.DecodeString(key.N)
		if err != nil {
			return nil, fmt.Errorf("decode jwks modulus: %w", err)
		}
		exponent, err := base64.RawURLEncoding.DecodeString(key.E)
		if err != nil {
			return nil, fmt.Errorf("decode jwks exponent: %w", err)
		}
		n := new(big.Int).SetBytes(modulus)
		e := new(big.Int).SetBytes(exponent)
		if !e.IsInt64() || e.Int64() <= 0 {
			return nil, errors.New("jwks exponent is invalid")
		}

		publicKey := &rsa.PublicKey{
			N: n,
			E: int(e.Int64()),
		}
		kid := strings.TrimSpace(key.Kid)
		if kid == "" {
			kid = publicKeyID(publicKey)
		}
		keys[kid] = publicKey
	}

	if len(keys) == 0 {
		return nil, errors.New("jwks response missing RSA signing key")
	}
	return keys, nil
}

func inspectToken(tokenString string) (tokenPreview, error) {
	claims := &tokenClaims{}
	parser := jwt.NewParser()
	token, _, err := parser.ParseUnverified(tokenString, claims)
	if err != nil {
		return tokenPreview{}, err
	}
	kid, _ := token.Header["kid"].(string)
	return tokenPreview{
		Claims: claims,
		KeyID:  strings.TrimSpace(kid),
	}, nil
}

func parseAndValidateToken(tokenString string, publicKey *rsa.PublicKey, expectedIssuer, expectedAudience string) (*tokenClaims, error) {
	claims := &tokenClaims{}
	token, err := jwt.ParseWithClaims(
		tokenString,
		claims,
		func(token *jwt.Token) (any, error) {
			if token.Method.Alg() != jwt.SigningMethodRS256.Alg() {
				return nil, fmt.Errorf("unexpected signing method %s", token.Method.Alg())
			}
			return publicKey, nil
		},
		jwt.WithAudience(expectedAudience),
		jwt.WithIssuer(expectedIssuer),
		jwt.WithLeeway(10*time.Second),
	)
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, errors.New("token is not valid")
	}
	return claims, nil
}

func (v *oauthVerifier) ValidateToken(ctx context.Context, tokenString string) (*tokenClaims, tokenPreview, *authError) {
	preview, err := inspectToken(tokenString)
	if err != nil {
		return nil, tokenPreview{}, &authError{
			Code:  "token_malformed",
			Cause: err,
		}
	}

	if err := v.refreshIfStale(ctx); err != nil {
		logStructured(map[string]any{
			"component": "secret-store-api",
			"event":     "jwks_refresh",
			"trigger":   "interval",
			"outcome":   "failure",
			"error":     err.Error(),
			"kid":       preview.KeyID,
		})
	}

	claims, authErr := v.validateWithCurrentKeys(tokenString, preview.KeyID)
	if authErr == nil {
		return claims, preview, nil
	}
	if !shouldRetryAfterRefresh(authErr) {
		return nil, preview, authErr
	}

	logStructured(map[string]any{
		"component": "secret-store-api",
		"event":     "jwks_validation_retry",
		"reason":    authErr.Code,
		"kid":       preview.KeyID,
	})
	if err := v.refresh(ctx, "retry", preview.KeyID); err != nil {
		return nil, preview, &authError{
			Code:  "token_jwks_refresh_failed",
			Cause: err,
			KeyID: preview.KeyID,
		}
	}

	claims, authErr = v.validateWithCurrentKeys(tokenString, preview.KeyID)
	if authErr != nil {
		return nil, preview, authErr
	}
	return claims, preview, nil
}

func (v *oauthVerifier) validateWithCurrentKeys(tokenString, keyID string) (*tokenClaims, *authError) {
	publicKey, code := v.currentKey(keyID)
	if publicKey == nil {
		return nil, &authError{
			Code:  code,
			KeyID: keyID,
		}
	}

	claims, err := parseAndValidateToken(tokenString, publicKey, v.expectedIssuer, v.expectedAudience)
	if err != nil {
		return nil, classifyTokenError(err, keyID)
	}
	return claims, nil
}

func (v *oauthVerifier) currentKey(keyID string) (*rsa.PublicKey, string) {
	v.mu.RLock()
	defer v.mu.RUnlock()

	if keyID != "" {
		key, ok := v.keys[keyID]
		if !ok {
			return nil, "token_unknown_kid"
		}
		return key, ""
	}

	if len(v.keys) == 1 {
		for _, key := range v.keys {
			return key, ""
		}
	}
	return nil, "token_missing_kid"
}

func (v *oauthVerifier) refreshIfStale(ctx context.Context) error {
	v.mu.RLock()
	lastRefresh := v.lastRefresh
	v.mu.RUnlock()

	if !lastRefresh.IsZero() && time.Since(lastRefresh) < v.refreshInterval {
		return nil
	}
	return v.refresh(ctx, "interval", "")
}

func (v *oauthVerifier) refresh(ctx context.Context, trigger, keyID string) error {
	keys, err := fetchOAuthPublicKeys(ctx, v.client, v.jwksURL)
	if err != nil {
		logStructured(map[string]any{
			"component": "secret-store-api",
			"event":     "jwks_refresh",
			"trigger":   trigger,
			"outcome":   "failure",
			"error":     err.Error(),
			"kid":       keyID,
		})
		return err
	}

	kids := make([]string, 0, len(keys))
	for kid := range keys {
		kids = append(kids, kid)
	}
	sort.Strings(kids)

	v.mu.Lock()
	v.keys = keys
	v.lastRefresh = time.Now().UTC()
	v.mu.Unlock()

	logStructured(map[string]any{
		"component": "secret-store-api",
		"event":     "jwks_refresh",
		"trigger":   trigger,
		"outcome":   "success",
		"key_count": len(keys),
		"kids":      kids,
		"kid":       keyID,
	})
	return nil
}

func shouldRetryAfterRefresh(err *authError) bool {
	if err == nil {
		return false
	}
	switch err.Code {
	case "token_unknown_kid", "token_signature_invalid":
		return true
	default:
		return false
	}
}

func classifyTokenError(err error, keyID string) *authError {
	switch {
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return &authError{Code: "token_signature_invalid", Cause: err, KeyID: keyID}
	case errors.Is(err, jwt.ErrTokenInvalidIssuer):
		return &authError{Code: "token_issuer_invalid", Cause: err, KeyID: keyID}
	case errors.Is(err, jwt.ErrTokenInvalidAudience):
		return &authError{Code: "token_audience_invalid", Cause: err, KeyID: keyID}
	case errors.Is(err, jwt.ErrTokenExpired):
		return &authError{Code: "token_expired", Cause: err, KeyID: keyID}
	case errors.Is(err, jwt.ErrTokenNotValidYet):
		return &authError{Code: "token_not_valid_yet", Cause: err, KeyID: keyID}
	case errors.Is(err, jwt.ErrTokenMalformed):
		return &authError{Code: "token_malformed", Cause: err, KeyID: keyID}
	default:
		return &authError{Code: "token_parse_failed", Cause: err, KeyID: keyID}
	}
}

func publicKeyID(publicKey *rsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(publicKey)
	if err != nil {
		return "oauth-jwks"
	}
	sum := sha256.Sum256(der)
	return base64.RawURLEncoding.EncodeToString(sum[:8])
}

func certThumbprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func peerSPIFFEID(cert *x509.Certificate, trustDomain string) (string, error) {
	for _, uri := range cert.URIs {
		if uri == nil || uri.Scheme != "spiffe" {
			continue
		}
		if uri.Host != trustDomain {
			continue
		}
		return uri.String(), nil
	}
	return "", errors.New("SPIFFE URI SAN not found")
}

func scopeAllows(scopes []string, action, tenant, environment, app, name string) bool {
	requiredPrefix := fmt.Sprintf("secret:%s:%s/%s/%s/", action, tenant, environment, app)
	for _, scope := range scopes {
		if !strings.HasPrefix(scope, requiredPrefix) {
			continue
		}
		suffix := strings.TrimPrefix(scope, requiredPrefix)
		switch suffix {
		case "*":
			return true
		case name:
			return true
		case name + "/*":
			return true
		}
	}
	return false
}

func bearerToken(header string) string {
	if !strings.HasPrefix(header, "Bearer ") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
}

func mustJSONRequest(method, endpoint string, body any, token string) (*http.Request, error) {
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			return nil, fmt.Errorf("encode request body: %w", err)
		}
	}
	request, err := http.NewRequest(method, endpoint, &payload)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request, nil
}
