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
	"strings"
	"time"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/spiffeutil"
	"github.com/golang-jwt/jwt/v5"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

type tokenClaims struct {
	jwt.RegisteredClaims
	Scope string   `json:"scope,omitempty"`
	SCP   []string `json:"scp,omitempty"`
	CNF   struct {
		X5TS256 string `json:"x5t#S256"`
	} `json:"cnf"`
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

func fetchOAuthPublicKey(ctx context.Context, client *http.Client, jwksURL string) (*rsa.PublicKey, error) {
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
			Use string `json:"use"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode jwks: %w", err)
	}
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
		return &rsa.PublicKey{
			N: n,
			E: int(e.Int64()),
		}, nil
	}
	return nil, errors.New("jwks response missing RSA signing key")
}

func parseAndValidateToken(tokenString string, publicKey any, expectedIssuer, expectedAudience string) (*tokenClaims, error) {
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
		return nil, fmt.Errorf("parse token: %w", err)
	}
	if !token.Valid {
		return nil, errors.New("token is not valid")
	}
	return claims, nil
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
