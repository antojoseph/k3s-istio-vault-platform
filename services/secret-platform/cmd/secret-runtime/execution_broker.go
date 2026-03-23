package main

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/authorization"
	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/dblease"
	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/spiffeutil"
	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

type executionBrokerConfig struct {
	ListenAddr                 string
	PostgresDatabase           string
	PostgresHost               string
	PostgresPort               int
	PostgresSSLMode            string
	PostgresDBRole             string
	PostgresLeaseRefreshBefore time.Duration
	TrustDomain                string
	Issuer                     string
	Audience                   string
	TokenTTL                   time.Duration
	MaxRunRegistrationTTL      time.Duration
	SigningKeyPath             string
	ControllerPolicyPath       string
	VaultAddress               string
	VaultCACertPath            string
	VaultServerName            string
	VaultCertRole              string
}

type executionBroker struct {
	cfg           executionBrokerConfig
	db            *dblease.PoolManager
	store         executionBrokerStore
	privateKey    *rsa.PrivateKey
	publicKey     *rsa.PublicKey
	kid           string
	controllerIDs map[string]struct{}
}

type executionBrokerStore interface {
	insertRegistration(context.Context, runRegistrationRequest, string) error
	loadRegistration(context.Context, string, string) (runRegistrationRecord, error)
	revokeRegistration(context.Context, string) error
	writeAudit(context.Context, string, string, string, string, string, string)
}

var errDuplicateRun = errors.New("duplicate_run")

type runRegistrationRequest struct {
	RunID          string    `json:"run_id"`
	Namespace      string    `json:"namespace"`
	ServiceAccount string    `json:"service_account"`
	SPIFFEID       string    `json:"spiffe_id"`
	ReadScopes     []string  `json:"read_scopes"`
	ExpiresAt      time.Time `json:"expires_at"`
}

type runRegistrationRecord struct {
	RunID      string
	SPIFFEID   string
	ReadScopes []string
	ExpiresAt  time.Time
}

func runExecutionBroker(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadExecutionBrokerConfig()
	if err != nil {
		return err
	}

	privateKey, publicKey, err := loadJWTSigningKey(cfg.SigningKeyPath)
	if err != nil {
		return err
	}
	policy, err := authorization.Load(cfg.ControllerPolicyPath)
	if err != nil {
		return err
	}

	vaultClient, err := newVaultClient(cfg.VaultAddress, cfg.VaultServerName, cfg.VaultCertRole, cfg.VaultCACertPath, source)
	if err != nil {
		return err
	}
	defer vaultClient.Close()

	server := &executionBroker{
		cfg:           cfg,
		db:            newPostgresPoolManager(vaultClient, cfg.PostgresDatabase, cfg.PostgresHost, cfg.PostgresPort, cfg.PostgresSSLMode, cfg.PostgresDBRole, cfg.PostgresLeaseRefreshBefore),
		privateKey:    privateKey,
		publicKey:     publicKey,
		kid:           publicKeyID(publicKey),
		controllerIDs: idsToSet(authorization.SubjectIDs(policy)),
	}
	defer server.db.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", server.handleHealthz)
	mux.HandleFunc("/.well-known/jwks.json", server.handleJWKS)
	mux.HandleFunc("/v1/runs/register", server.handleRegisterRun)
	mux.HandleFunc("/v1/runs/", server.handleRevokeRun)
	mux.HandleFunc("/oauth2/run-token", server.handleRunToken)

	httpServer := &http.Server{
		Addr:      cfg.ListenAddr,
		Handler:   mux,
		TLSConfig: tlsconfig.MTLSServerConfig(source, source, tlsconfig.AuthorizeAny()),
	}

	log.Printf("execution-broker listening on %s", cfg.ListenAddr)
	if err := httpServer.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func loadExecutionBrokerConfig() (executionBrokerConfig, error) {
	postgresPort, err := strconv.Atoi(getEnv("POSTGRES_PORT", "6432"))
	if err != nil {
		return executionBrokerConfig{}, fmt.Errorf("parse postgres port: %w", err)
	}
	leaseRefreshBefore, err := time.ParseDuration(getEnv("POSTGRES_LEASE_REFRESH_BEFORE", "2m"))
	if err != nil {
		return executionBrokerConfig{}, fmt.Errorf("parse postgres lease refresh before: %w", err)
	}
	tokenTTL, err := time.ParseDuration(getEnv("EXECUTION_BROKER_TOKEN_TTL", "5m"))
	if err != nil {
		return executionBrokerConfig{}, fmt.Errorf("parse execution broker token ttl: %w", err)
	}
	maxRunRegistrationTTL, err := time.ParseDuration(getEnv("EXECUTION_BROKER_MAX_RUN_TTL", "2h"))
	if err != nil {
		return executionBrokerConfig{}, fmt.Errorf("parse execution broker max run ttl: %w", err)
	}
	return executionBrokerConfig{
		ListenAddr:                 getEnv("LISTEN_ADDR", ":8443"),
		PostgresDatabase:           mustEnv("POSTGRES_DATABASE"),
		PostgresHost:               mustEnv("POSTGRES_HOST"),
		PostgresPort:               postgresPort,
		PostgresSSLMode:            getEnv("POSTGRES_SSLMODE", "disable"),
		PostgresDBRole:             mustEnv("POSTGRES_DB_ROLE"),
		PostgresLeaseRefreshBefore: leaseRefreshBefore,
		TrustDomain:                getEnv("TRUST_DOMAIN", "cluster.local"),
		Issuer:                     mustEnv("EXECUTION_BROKER_ISSUER"),
		Audience:                   getEnv("EXECUTION_BROKER_AUDIENCE", "secret-store-api"),
		TokenTTL:                   tokenTTL,
		MaxRunRegistrationTTL:      maxRunRegistrationTTL,
		SigningKeyPath:             getEnv("EXECUTION_BROKER_SIGNING_KEY_PATH", "/etc/execution-broker/keys/private.pem"),
		ControllerPolicyPath:       getEnv("EXECUTION_BROKER_POLICY_PATH", "/etc/execution-broker/policy/policy.json"),
		VaultAddress:               mustEnv("VAULT_ADDR"),
		VaultCACertPath:            getEnv("VAULT_CACERT", "/etc/vault/tls/ca.crt"),
		VaultServerName:            getEnv("VAULT_SERVER_NAME", "vault.vault.svc.cluster.local"),
		VaultCertRole:              getEnv("VAULT_CERT_ROLE", "execution-broker"),
	}, nil
}

func (s *executionBroker) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *executionBroker) handleJWKS(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"keys": []map[string]string{
			{
				"kty": "RSA",
				"kid": s.kid,
				"use": "sig",
				"alg": "RS256",
				"n":   base64URLEncoded(s.publicKey.N.Bytes()),
				"e":   base64URLEncoded(bigIntBytes(s.publicKey.E)),
			},
		},
	})
}

func (s *executionBroker) handleRegisterRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.logAudit(r.Context(), "", "", "register_run", "deny", "method_not_allowed", "")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	spiffeID, authErr := s.requireController(r)
	if authErr != nil {
		s.logAudit(r.Context(), "", "", "register_run", "deny", authErr.Code, "")
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}

	var request runRegistrationRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		s.logAudit(r.Context(), "", spiffeID, "register_run", "deny", "invalid_request", "")
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if err := s.validateRegistrationRequest(&request); err != nil {
		s.logAudit(r.Context(), request.RunID, spiffeID, "register_run", "deny", "invalid_registration", "")
		writeError(w, http.StatusBadRequest, "invalid_registration")
		return
	}

	if err := s.insertRegistration(r.Context(), request, spiffeID); err != nil {
		if errors.Is(err, errDuplicateRun) {
			s.logAudit(r.Context(), request.RunID, spiffeID, "register_run", "deny", "duplicate_run", "")
			writeError(w, http.StatusConflict, "duplicate_run")
			return
		}
		log.Printf("register run: %v", err)
		s.logAudit(r.Context(), request.RunID, spiffeID, "register_run", "deny", "register_failed", "")
		writeError(w, http.StatusInternalServerError, "register_failed")
		return
	}

	s.logAudit(r.Context(), request.RunID, spiffeID, "register_run", "allow", "", "")
	writeJSON(w, http.StatusOK, request)
}

func (s *executionBroker) handleRevokeRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		s.logAudit(r.Context(), "", "", "revoke_run", "deny", "method_not_allowed", "")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}

	runID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/runs/"), "/")
	if runID == "" || strings.Contains(runID, "/") {
		http.NotFound(w, r)
		return
	}

	spiffeID, authErr := s.requireController(r)
	if authErr != nil {
		s.logAudit(r.Context(), runID, "", "revoke_run", "deny", authErr.Code, "")
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	if err := s.revokeRegistration(r.Context(), runID); err != nil {
		log.Printf("revoke run: %v", err)
		s.logAudit(r.Context(), runID, spiffeID, "revoke_run", "deny", "revoke_failed", "")
		writeError(w, http.StatusInternalServerError, "revoke_failed")
		return
	}
	s.logAudit(r.Context(), runID, spiffeID, "revoke_run", "allow", "", "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *executionBroker) handleRunToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.logAudit(r.Context(), "", "", "issue_run_token", "deny", "method_not_allowed", "")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.logAudit(r.Context(), "", "", "issue_run_token", "deny", "invalid_form", "")
		writeError(w, http.StatusBadRequest, "invalid_form")
		return
	}

	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		s.logAudit(r.Context(), "", "", "issue_run_token", "deny", "missing_peer_certificate", "")
		writeError(w, http.StatusUnauthorized, "invalid_client_certificate")
		return
	}
	peerCert := r.TLS.PeerCertificates[0]
	spiffeID, err := peerSPIFFEID(peerCert, s.cfg.TrustDomain)
	if err != nil {
		s.logAudit(r.Context(), "", "", "issue_run_token", "deny", "invalid_client_certificate", "")
		writeError(w, http.StatusUnauthorized, "invalid_client_certificate")
		return
	}

	registration, err := s.loadRegistration(r.Context(), spiffeID, strings.TrimSpace(r.Form.Get("run_id")))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.logAudit(r.Context(), "", spiffeID, "issue_run_token", "deny", "run_not_registered", "")
			writeError(w, http.StatusForbidden, "run_not_registered")
			return
		}
		log.Printf("load run registration: %v", err)
		s.logAudit(r.Context(), "", spiffeID, "issue_run_token", "deny", "registration_lookup_failed", "")
		writeError(w, http.StatusInternalServerError, "registration_lookup_failed")
		return
	}
	if !registration.ExpiresAt.After(time.Now().UTC()) {
		s.logAudit(r.Context(), registration.RunID, spiffeID, "issue_run_token", "deny", "run_not_registered", "")
		writeError(w, http.StatusForbidden, "run_not_registered")
		return
	}

	tokenString, tokenID, err := s.issueRunToken(peerCert, registration)
	if err != nil {
		log.Printf("issue run token: %v", err)
		s.logAudit(r.Context(), registration.RunID, spiffeID, "issue_run_token", "deny", "token_issue_failed", "")
		writeError(w, http.StatusInternalServerError, "token_issue_failed")
		return
	}

	s.logAudit(r.Context(), registration.RunID, spiffeID, "issue_run_token", "allow", "", tokenID)
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": tokenString,
		"token_type":   "Bearer",
		"expires_in":   int64(s.cfg.TokenTTL.Seconds()),
		"scope":        strings.Join(registration.ReadScopes, " "),
	})
}

func (s *executionBroker) requireController(r *http.Request) (string, *authError) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return "", &authError{Code: "missing_peer_certificate"}
	}
	spiffeID, err := peerSPIFFEID(r.TLS.PeerCertificates[0], s.cfg.TrustDomain)
	if err != nil {
		return "", &authError{Code: "invalid_peer_spiffe_id", Cause: err}
	}
	if _, ok := s.controllerIDs[spiffeID]; !ok {
		return "", &authError{Code: "controller_not_authorized"}
	}
	return spiffeID, nil
}

func (s *executionBroker) validateRegistrationRequest(request *runRegistrationRequest) error {
	if strings.TrimSpace(request.RunID) == "" {
		return errors.New("run_id is required")
	}
	if strings.TrimSpace(request.Namespace) == "" || strings.TrimSpace(request.ServiceAccount) == "" {
		return errors.New("namespace and service_account are required")
	}
	if strings.TrimSpace(request.SPIFFEID) == "" {
		return errors.New("spiffe_id is required")
	}
	if _, err := peerIDForString(request.SPIFFEID, s.cfg.TrustDomain); err != nil {
		return err
	}
	expectedSPIFFEID := fmt.Sprintf("spiffe://%s/ns/%s/sa/%s", s.cfg.TrustDomain, request.Namespace, request.ServiceAccount)
	if request.SPIFFEID != expectedSPIFFEID {
		return fmt.Errorf("spiffe_id %q does not match namespace/service_account", request.SPIFFEID)
	}
	if len(request.ReadScopes) == 0 {
		return errors.New("read_scopes is required")
	}
	if !readScopesOnly(request.ReadScopes) {
		return errors.New("read_scopes must be read-only")
	}
	now := time.Now().UTC()
	if request.ExpiresAt.IsZero() || !request.ExpiresAt.After(now) {
		return errors.New("expires_at must be in the future")
	}
	if request.ExpiresAt.After(now.Add(s.cfg.MaxRunRegistrationTTL)) {
		return errors.New("expires_at exceeds max run ttl")
	}
	return nil
}

func (s *executionBroker) insertRegistration(ctx context.Context, request runRegistrationRequest, createdBy string) error {
	if s.store != nil {
		return s.store.insertRegistration(ctx, request, createdBy)
	}
	pool, err := s.db.Pool(ctx)
	if err != nil {
		return err
	}
	readScopesJSON, err := json.Marshal(request.ReadScopes)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO run_registrations (
			run_id, namespace, service_account, spiffe_id, read_scopes,
			status, expires_at, created_by
		)
		VALUES ($1, $2, $3, $4, $5, 'active', $6, $7)
	`, request.RunID, request.Namespace, request.ServiceAccount, request.SPIFFEID, readScopesJSON, request.ExpiresAt.UTC(), createdBy)
	if err != nil && (strings.Contains(err.Error(), "run_registrations_active_run_id_idx") || strings.Contains(err.Error(), "run_registrations_active_spiffe_id_idx")) {
		return errDuplicateRun
	}
	return err
}

func (s *executionBroker) loadRegistration(ctx context.Context, spiffeID, runID string) (runRegistrationRecord, error) {
	if s.store != nil {
		return s.store.loadRegistration(ctx, spiffeID, runID)
	}
	pool, err := s.db.Pool(ctx)
	if err != nil {
		return runRegistrationRecord{}, err
	}
	query := `
		SELECT run_id, spiffe_id, read_scopes, expires_at
		FROM run_registrations
		WHERE spiffe_id = $1 AND status = 'active' AND expires_at > now()
	`
	args := []any{spiffeID}
	if runID != "" {
		query += ` AND run_id = $2`
		args = append(args, runID)
	}
	query += ` ORDER BY created_at DESC LIMIT 1`

	var record runRegistrationRecord
	var readScopesJSON []byte
	if err := pool.QueryRow(ctx, query, args...).Scan(&record.RunID, &record.SPIFFEID, &readScopesJSON, &record.ExpiresAt); err != nil {
		return runRegistrationRecord{}, err
	}
	if err := json.Unmarshal(readScopesJSON, &record.ReadScopes); err != nil {
		return runRegistrationRecord{}, err
	}
	return record, nil
}

func (s *executionBroker) revokeRegistration(ctx context.Context, runID string) error {
	if s.store != nil {
		return s.store.revokeRegistration(ctx, runID)
	}
	pool, err := s.db.Pool(ctx)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `
		UPDATE run_registrations
		SET status = 'revoked', revoked_at = now()
		WHERE run_id = $1 AND status = 'active'
	`, runID)
	return err
}

func (s *executionBroker) issueRunToken(cert *x509.Certificate, registration runRegistrationRecord) (string, string, error) {
	now := time.Now().UTC()
	jti, err := randomTokenID()
	if err != nil {
		return "", "", err
	}
	claims := tokenClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.cfg.Issuer,
			Subject:   registration.SPIFFEID,
			Audience:  jwt.ClaimStrings{s.cfg.Audience},
			ExpiresAt: jwt.NewNumericDate(now.Add(s.cfg.TokenTTL)),
			NotBefore: jwt.NewNumericDate(now.Add(-30 * time.Second)),
			IssuedAt:  jwt.NewNumericDate(now),
			ID:        jti,
		},
		SCP:      append([]string(nil), registration.ReadScopes...),
		Scope:    strings.Join(registration.ReadScopes, " "),
		TokenUse: "run_read",
		RunID:    registration.RunID,
	}
	claims.CNF.X5TS256 = certThumbprint(cert)

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = s.kid
	token.Header["typ"] = "JWT"
	tokenString, err := token.SignedString(s.privateKey)
	if err != nil {
		return "", "", err
	}
	return tokenString, jti, nil
}

func (s *executionBroker) logAudit(ctx context.Context, runID, callerSPIFFEID, action, decision, reason, tokenJTI string) {
	logStructured(map[string]any{
		"component":        "execution-broker",
		"run_id":           runID,
		"caller_spiffe_id": callerSPIFFEID,
		"action":           action,
		"decision":         decision,
		"reason":           reason,
		"token_jti":        tokenJTI,
	})

	if s.store != nil {
		s.store.writeAudit(ctx, runID, callerSPIFFEID, action, decision, reason, tokenJTI)
		return
	}
	pool, err := s.db.Pool(ctx)
	if err != nil {
		return
	}
	_, _ = pool.Exec(ctx, `
		INSERT INTO execution_broker_audit (run_id, caller_spiffe_id, action, decision, reason, token_jti)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, runID, callerSPIFFEID, action, decision, reason, tokenJTI)
}

func idsToSet(ids []string) map[string]struct{} {
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func readScopesOnly(scopes []string) bool {
	for _, scope := range scopes {
		if !strings.HasPrefix(strings.TrimSpace(scope), "secret:read:") {
			return false
		}
	}
	return true
}

func peerIDForString(value, trustDomain string) (string, error) {
	id, err := spiffeutil.ParseID(value)
	if err != nil {
		return "", err
	}
	if id.TrustDomain().Name() != trustDomain {
		return "", fmt.Errorf("unexpected trust domain for %s", value)
	}
	return id.String(), nil
}

func base64URLEncoded(value []byte) string {
	return base64.RawURLEncoding.EncodeToString(value)
}

func bigIntBytes(value int) []byte {
	return big.NewInt(int64(value)).Bytes()
}
