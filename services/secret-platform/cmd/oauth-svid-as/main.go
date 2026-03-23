package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/authorization"
	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/spiffeutil"
	"github.com/golang-jwt/jwt/v5"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

type oauthConfig struct {
	ListenAddr     string
	Issuer         string
	Audience       string
	TokenTTL       time.Duration
	SigningKeyPath string
	PolicyPath     string
	TrustDomain    string
}

type tokenClaims struct {
	jwt.RegisteredClaims
	Scope    string   `json:"scope,omitempty"`
	SCP      []string `json:"scp,omitempty"`
	TokenUse string   `json:"token_use,omitempty"`
	CNF   struct {
		X5TS256 string `json:"x5t#S256"`
	} `json:"cnf"`
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
	Scope       string `json:"scope"`
}

type jwksResponse struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type oauthServer struct {
	cfg        oauthConfig
	privateKey *rsa.PrivateKey
	publicKey  *rsa.PublicKey
	kid        string
	scopeByID  map[string]map[string]struct{}
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	privateKey, publicKey, err := loadSigningKey(cfg.SigningKeyPath)
	if err != nil {
		log.Fatalf("load signing key: %v", err)
	}

	policy, err := authorization.Load(cfg.PolicyPath)
	if err != nil {
		log.Fatalf("load authorization policy: %v", err)
	}
	scopeByID := authorization.ScopeByID(policy)
	peerAuthorizer, err := spiffeutil.AuthorizerForStrings(authorization.SubjectIDs(policy))
	if err != nil {
		log.Fatalf("build peer authorizer: %v", err)
	}

	ctx := context.Background()
	source, err := workloadapi.NewX509Source(ctx)
	if err != nil {
		log.Fatalf("create x509 source: %v", err)
	}
	defer source.Close()

	server := &oauthServer{
		cfg:        cfg,
		privateKey: privateKey,
		publicKey:  publicKey,
		kid:        keyIDForPublicKey(publicKey),
		scopeByID:  scopeByID,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", server.handleHealthz)
	mux.HandleFunc("/.well-known/jwks.json", server.handleJWKS)
	mux.HandleFunc("/oauth2/token", server.handleToken)

	httpServer := &http.Server{
		Addr:      cfg.ListenAddr,
		Handler:   mux,
		TLSConfig: tlsconfig.MTLSServerConfig(source, source, peerAuthorizer),
	}

	log.Printf("oauth-svid-as listening on %s", cfg.ListenAddr)
	if err := httpServer.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("listen and serve: %v", err)
	}
}

func loadConfig() (oauthConfig, error) {
	cfg := oauthConfig{
		ListenAddr:     getEnv("LISTEN_ADDR", ":8443"),
		Issuer:         getEnv("OAUTH_ISSUER", "https://oauth-svid-as.secret-store.svc.cluster.local:8443"),
		Audience:       getEnv("OAUTH_AUDIENCE", "secret-store-api"),
		SigningKeyPath: getEnv("SIGNING_KEY_PATH", "/etc/oauth/keys/private.pem"),
		PolicyPath:     getEnv("POLICY_PATH", "/etc/oauth/policy/policy.json"),
		TrustDomain:    getEnv("TRUST_DOMAIN", "cluster.local"),
	}

	tokenTTL, err := time.ParseDuration(getEnv("TOKEN_TTL", "5m"))
	if err != nil {
		return oauthConfig{}, fmt.Errorf("parse token ttl: %w", err)
	}
	cfg.TokenTTL = tokenTTL
	return cfg, nil
}

func loadSigningKey(path string) (*rsa.PrivateKey, *rsa.PublicKey, error) {
	keyBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read signing key: %w", err)
	}
	block, _ := pem.Decode(keyBytes)
	if block == nil {
		return nil, nil, errors.New("signing key missing PEM block")
	}
	if privateKey, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return privateKey, &privateKey.PublicKey, nil
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse private key: %w", err)
	}
	privateKey, ok := keyAny.(*rsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("signing key is not RSA")
	}
	return privateKey, &privateKey.PublicKey, nil
}

func (s *oauthServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *oauthServer) handleJWKS(w http.ResponseWriter, _ *http.Request) {
	response := jwksResponse{
		Keys: []jwk{
			{
				Kty: "RSA",
				Kid: s.kid,
				Use: "sig",
				Alg: "RS256",
				N:   base64.RawURLEncoding.EncodeToString(s.publicKey.N.Bytes()),
				E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(s.publicKey.E)).Bytes()),
			},
		},
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *oauthServer) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.logAudit("", nil, "deny", "method_not_allowed")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}

	if err := r.ParseForm(); err != nil {
		s.logAudit("", nil, "deny", "invalid_form")
		writeError(w, http.StatusBadRequest, "invalid_form")
		return
	}
	if grantType := r.Form.Get("grant_type"); grantType != "client_credentials" {
		s.logAudit("", nil, "deny", "unsupported_grant_type")
		writeError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}

	cert, spiffeID, err := clientSPIFFEID(r, s.cfg.TrustDomain)
	if err != nil {
		s.logAudit("", nil, "deny", "invalid_client_certificate")
		writeError(w, http.StatusUnauthorized, "invalid_client_certificate")
		return
	}

	allowedScopes, ok := s.scopeByID[spiffeID]
	if !ok {
		s.logAudit(spiffeID, nil, "deny", "client_not_authorized")
		writeError(w, http.StatusForbidden, "client_not_authorized")
		return
	}

	requestedScopes := strings.Fields(r.Form.Get("scope"))
	if len(requestedScopes) == 0 {
		requestedScopes = filterManagementScopes(sortedKeys(allowedScopes))
	}
	if !managementScopesOnly(requestedScopes) {
		s.logAudit(spiffeID, requestedScopes, "deny", "read_scope_not_allowed")
		writeError(w, http.StatusForbidden, "read_scope_not_allowed")
		return
	}
	for _, scope := range requestedScopes {
		if _, ok := allowedScopes[scope]; !ok {
			s.logAudit(spiffeID, requestedScopes, "deny", "scope_not_allowed")
			writeError(w, http.StatusForbidden, "scope_not_allowed")
			return
		}
	}

	tokenString, err := s.issueToken(cert, spiffeID, requestedScopes)
	if err != nil {
		s.logAudit(spiffeID, requestedScopes, "deny", "token_issue_failed")
		log.Printf("issue token: %v", err)
		writeError(w, http.StatusInternalServerError, "token_issue_failed")
		return
	}

	s.logAudit(spiffeID, requestedScopes, "allow", "")

	writeJSON(w, http.StatusOK, tokenResponse{
		AccessToken: tokenString,
		TokenType:   "Bearer",
		ExpiresIn:   int64(s.cfg.TokenTTL.Seconds()),
		Scope:       strings.Join(requestedScopes, " "),
	})
}

func (s *oauthServer) issueToken(cert *x509.Certificate, spiffeID string, scopes []string) (string, error) {
	now := time.Now().UTC()
	jti, err := randomTokenID()
	if err != nil {
		return "", fmt.Errorf("generate jti: %w", err)
	}

	claims := tokenClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.cfg.Issuer,
			Subject:   spiffeID,
			Audience:  jwt.ClaimStrings{s.cfg.Audience},
			ExpiresAt: jwt.NewNumericDate(now.Add(s.cfg.TokenTTL)),
			NotBefore: jwt.NewNumericDate(now.Add(-30 * time.Second)),
			IssuedAt:  jwt.NewNumericDate(now),
			ID:        jti,
		},
		Scope:    strings.Join(scopes, " "),
		SCP:      scopes,
		TokenUse: "management",
	}
	claims.CNF.X5TS256 = certThumbprint(cert)

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = s.kid
	token.Header["typ"] = "JWT"
	tokenString, err := token.SignedString(s.privateKey)
	if err != nil {
		return "", fmt.Errorf("sign token: %w", err)
	}
	return tokenString, nil
}

func clientSPIFFEID(r *http.Request, trustDomain string) (*x509.Certificate, string, error) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return nil, "", errors.New("missing peer certificate")
	}
	cert := r.TLS.PeerCertificates[0]
	for _, uri := range cert.URIs {
		if uri == nil || uri.Scheme != "spiffe" {
			continue
		}
		if uri.Host != trustDomain {
			continue
		}
		return cert, uri.String(), nil
	}
	return nil, "", errors.New("missing SPIFFE URI SAN")
}

func certThumbprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func keyIDForPublicKey(publicKey *rsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(publicKey)
	if err != nil {
		return "oauth-svid-as"
	}
	sum := sha256.Sum256(der)
	return base64.RawURLEncoding.EncodeToString(sum[:8])
}

func randomTokenID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *oauthServer) logAudit(spiffeID string, scopes []string, decision, reason string) {
	payload := map[string]any{
		"component": "oauth-svid-as",
		"event":     "token_issue",
		"decision":  decision,
		"spiffe_id": spiffeID,
		"scopes":    scopes,
		"reason":    reason,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		log.Printf("oauth audit marshal failed: %v", err)
		return
	}
	log.Print(string(encoded))
}

func sortedKeys(items map[string]struct{}) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	// Scope order is not semantically important; stable lexical output keeps tests simple.
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return keys
}

func managementScopesOnly(scopes []string) bool {
	for _, scope := range scopes {
		if strings.HasPrefix(strings.TrimSpace(scope), "secret:read:") {
			return false
		}
	}
	return true
}

func filterManagementScopes(scopes []string) []string {
	filtered := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		if strings.HasPrefix(strings.TrimSpace(scope), "secret:read:") {
			continue
		}
		filtered = append(filtered, scope)
	}
	return filtered
}

func writeError(w http.ResponseWriter, status int, errCode string) {
	writeJSON(w, status, map[string]string{"error": errCode})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func getEnv(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
