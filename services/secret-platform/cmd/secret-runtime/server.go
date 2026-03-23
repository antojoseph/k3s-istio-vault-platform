package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/dblease"
	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/schema"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

type secretServer struct {
	cfg               runtimeServerConfig
	db                *dblease.PoolManager
	managementVerifier *oauthVerifier
	runVerifier       *oauthVerifier
	vault             *vaultClient
}

type secretWriteRequest struct {
	ValueB64 string            `json:"value_b64"`
	Labels   map[string]string `json:"labels"`
}

type authContext struct {
	CallerSPIFFEID string
	TokenID        string
	Scopes         []string
	Issuer         string
	TokenUse       string
	RunID          string
}

type secretValueResponse struct {
	Version  int               `json:"version"`
	ValueB64 string            `json:"value_b64"`
	Labels   map[string]string `json:"labels,omitempty"`
}

type encryptedSecret struct {
	Ciphertext        []byte
	WrappedDEK        string
	Nonce             []byte
	AADJSON           []byte
	TransitKeyName    string
	TransitKeyVersion int
}

func runServer(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadRuntimeServerConfig()
	if err != nil {
		return err
	}

	managementOAuthClient, err := newSPIFFEHTTPClient(source, cfg.ManagementOAuthServerID)
	if err != nil {
		return err
	}
	managementVerifier, err := newOAuthVerifier(
		ctx,
		managementOAuthClient,
		cfg.ManagementOAuthJWKSURL,
		cfg.ManagementOAuthIssuer,
		cfg.ManagementOAuthAudience,
		cfg.ManagementOAuthJWKSRefreshInterval,
	)
	if err != nil {
		return err
	}

	executionBrokerClient, err := newSPIFFEHTTPClient(source, cfg.ExecutionBrokerServerID)
	if err != nil {
		return err
	}
	runVerifier, err := newOAuthVerifier(
		ctx,
		executionBrokerClient,
		cfg.ExecutionBrokerJWKSURL,
		cfg.ExecutionBrokerIssuer,
		cfg.ExecutionBrokerAudience,
		cfg.ExecutionBrokerJWKSRefreshInterval,
	)
	if err != nil {
		return err
	}

	vaultClient, err := newVaultClient(cfg.VaultAddress, cfg.VaultServerName, cfg.VaultCertRole, cfg.VaultCACertPath, source)
	if err != nil {
		return err
	}
	defer vaultClient.Close()

	server := &secretServer{
		cfg:                cfg,
		db:                 newPostgresPoolManager(vaultClient, cfg.PostgresDatabase, cfg.PostgresHost, cfg.PostgresPort, cfg.PostgresSSLMode, cfg.PostgresDBRole, cfg.PostgresLeaseRefreshBefore),
		managementVerifier: managementVerifier,
		runVerifier:        runVerifier,
		vault:              vaultClient,
	}
	defer server.db.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", server.handleHealthz)
	mux.HandleFunc("/v1/secrets/", server.handleSecrets)

	httpServer := &http.Server{
		Addr:      cfg.ListenAddr,
		Handler:   mux,
		TLSConfig: tlsconfig.MTLSServerConfig(source, source, tlsconfig.AuthorizeAny()),
	}

	log.Printf("secret-runtime listening on %s", cfg.ListenAddr)
	if err := httpServer.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *secretServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *secretServer) handleSecrets(w http.ResponseWriter, r *http.Request) {
	tenant, environment, app, name, version, err := parseSecretPath(r.URL.Path)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}

	switch r.Method {
	case http.MethodGet:
		action := "read"
		authCtx, authErr := s.authenticateRequest(r, action, tenant, environment, app, name)
		if authErr != nil {
			s.logAuthenticationFailure(action, authCtx, authErr)
			s.logDenied(r.Context(), 0, authCtx, action, authErr.Code)
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		payload, versionID, err := s.readSecret(r.Context(), tenant, environment, app, name, version)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "not_found")
				return
			}
			log.Printf("read secret: %v", err)
			writeError(w, http.StatusInternalServerError, "read_failed")
			return
		}
		s.logAccess(r.Context(), versionID, authCtx, action, "allow", "")
		writeJSON(w, http.StatusOK, payload)
	case http.MethodPut:
		action := "write"
		authCtx, authErr := s.authenticateRequest(r, action, tenant, environment, app, name)
		if authErr != nil {
			s.logAuthenticationFailure(action, authCtx, authErr)
			s.logDenied(r.Context(), 0, authCtx, action, authErr.Code)
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		var request secretWriteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request")
			return
		}
		versionNumber, versionID, err := s.writeSecret(r.Context(), tenant, environment, app, name, request, authCtx.CallerSPIFFEID)
		if err != nil {
			log.Printf("write secret: %v", err)
			writeError(w, http.StatusInternalServerError, "write_failed")
			return
		}
		s.logAccess(r.Context(), versionID, authCtx, action, "allow", "")
		writeJSON(w, http.StatusOK, map[string]int{"version": versionNumber})
	case http.MethodDelete:
		action := "delete"
		authCtx, authErr := s.authenticateRequest(r, action, tenant, environment, app, name)
		if authErr != nil {
			s.logAuthenticationFailure(action, authCtx, authErr)
			s.logDenied(r.Context(), 0, authCtx, action, authErr.Code)
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		if err := s.deleteSecret(r.Context(), tenant, environment, app, name); err != nil {
			log.Printf("delete secret: %v", err)
			writeError(w, http.StatusInternalServerError, "delete_failed")
			return
		}
		s.logAccess(r.Context(), 0, authCtx, action, "allow", "")
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	}
}

func (s *secretServer) authenticateRequest(r *http.Request, action, tenant, environment, app, name string) (*authContext, *authError) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return nil, &authError{Code: "missing_peer_certificate"}
	}
	peerCert := r.TLS.PeerCertificates[0]
	spiffeID, err := peerSPIFFEID(peerCert, s.cfg.TrustDomain)
	if err != nil {
		return nil, &authError{Code: "invalid_peer_spiffe_id", Cause: err}
	}

	authCtx := &authContext{CallerSPIFFEID: spiffeID}
	tokenString := bearerToken(r.Header.Get("Authorization"))
	if tokenString == "" {
		return authCtx, &authError{Code: "missing_bearer_token"}
	}

	requiredTokenUse := "management"
	verifier := s.managementVerifier
	if action == "read" {
		requiredTokenUse = "run_read"
		verifier = s.runVerifier
	}

	claims, preview, authErr := verifier.ValidateToken(r.Context(), tokenString)
	if preview.Claims != nil {
		authCtx.TokenID = preview.Claims.ID
		authCtx.Scopes = preview.Claims.scopes()
		authCtx.Issuer = preview.Claims.Issuer
		authCtx.TokenUse = preview.Claims.TokenUse
		authCtx.RunID = preview.Claims.RunID
	}
	if authErr != nil {
		if authErr.KeyID == "" {
			authErr.KeyID = preview.KeyID
		}
		return authCtx, authErr
	}

	authCtx.TokenID = claims.ID
	authCtx.Scopes = claims.scopes()
	authCtx.Issuer = claims.Issuer
	authCtx.TokenUse = claims.TokenUse
	authCtx.RunID = claims.RunID
	if authzErr := authorizeTokenClaims(peerCert, spiffeID, claims, preview.KeyID, requiredTokenUse, action, tenant, environment, app, name); authzErr != nil {
		return authCtx, authzErr
	}

	return authCtx, nil
}

func authorizeTokenClaims(peerCert *x509.Certificate, spiffeID string, claims *tokenClaims, keyID, requiredTokenUse, action, tenant, environment, app, name string) *authError {
	if claims.Subject != spiffeID {
		return &authError{Code: "token_subject_mismatch", KeyID: keyID}
	}
	if claims.CNF.X5TS256 != certThumbprint(peerCert) {
		return &authError{Code: "token_certificate_binding_mismatch", KeyID: keyID}
	}
	if claims.TokenUse != requiredTokenUse {
		return &authError{Code: "token_use_mismatch", KeyID: keyID}
	}
	if action == "read" && strings.TrimSpace(claims.RunID) == "" {
		return &authError{Code: "token_missing_run_id", KeyID: keyID}
	}
	if !scopeAllows(claims.scopes(), action, tenant, environment, app, name) {
		return &authError{Code: "token_scope_mismatch", KeyID: keyID}
	}
	return nil
}

func (s *secretServer) writeSecret(ctx context.Context, tenant, environment, app, name string, request secretWriteRequest, createdBy string) (int, int64, error) {
	plaintext, err := base64.StdEncoding.DecodeString(request.ValueB64)
	if err != nil {
		return 0, 0, fmt.Errorf("decode value_b64: %w", err)
	}

	pool, err := s.db.Pool(ctx)
	if err != nil {
		return 0, 0, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	labelsJSON, err := json.Marshal(request.Labels)
	if err != nil {
		return 0, 0, fmt.Errorf("marshal labels: %w", err)
	}

	var entryID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO secret_entries (tenant, environment, app, name, status, owner_principal, labels)
		VALUES ($1, $2, $3, $4, 'active', $5, $6)
		ON CONFLICT (tenant, environment, app, name)
		DO UPDATE SET owner_principal = EXCLUDED.owner_principal, labels = EXCLUDED.labels, status = 'active', deleted_at = NULL, updated_at = now()
		RETURNING id
	`, tenant, environment, app, name, createdBy, labelsJSON).Scan(&entryID); err != nil {
		return 0, 0, fmt.Errorf("upsert secret entry: %w", err)
	}

	var nextVersion int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM secret_versions WHERE secret_entry_id = $1`, entryID).Scan(&nextVersion); err != nil {
		return 0, 0, fmt.Errorf("select next version: %w", err)
	}

	aadJSON, err := canonicalAAD(tenant, environment, app, name, nextVersion)
	if err != nil {
		return 0, 0, fmt.Errorf("build aad: %w", err)
	}

	sealed, err := s.encryptSecret(ctx, tenant, environment, app, plaintext, aadJSON)
	if err != nil {
		return 0, 0, err
	}

	var versionID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO secret_versions (
			secret_entry_id, version, ciphertext, wrapped_dek, nonce, aad_json,
			transit_key_name, transit_key_version, created_by
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id
	`, entryID, nextVersion, sealed.Ciphertext, sealed.WrappedDEK, sealed.Nonce, sealed.AADJSON, sealed.TransitKeyName, sealed.TransitKeyVersion, createdBy).Scan(&versionID); err != nil {
		return 0, 0, fmt.Errorf("insert secret version: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit tx: %w", err)
	}
	return nextVersion, versionID, nil
}

func (s *secretServer) readSecret(ctx context.Context, tenant, environment, app, name string, version *int) (secretValueResponse, int64, error) {
	query := `
		SELECT sv.id, sv.version, sv.ciphertext, sv.wrapped_dek, sv.nonce, sv.aad_json,
			sv.transit_key_name, sv.transit_key_version, se.labels
		FROM secret_entries se
		JOIN secret_versions sv ON sv.secret_entry_id = se.id
		WHERE se.tenant = $1 AND se.environment = $2 AND se.app = $3 AND se.name = $4 AND se.status = 'active'
	`
	args := []any{tenant, environment, app, name}
	if version != nil {
		query += ` AND sv.version = $5`
		args = append(args, *version)
	} else {
		query += ` ORDER BY sv.version DESC LIMIT 1`
	}

	var (
		versionID         int64
		versionNumber     int
		ciphertext        []byte
		wrappedDEK        string
		nonce             []byte
		storedAADJSON     []byte
		transitKeyName    string
		transitKeyVersion int
		labelsJSON        []byte
	)
	pool, err := s.db.Pool(ctx)
	if err != nil {
		return secretValueResponse{}, 0, err
	}
	if err := pool.QueryRow(ctx, query, args...).Scan(
		&versionID,
		&versionNumber,
		&ciphertext,
		&wrappedDEK,
		&nonce,
		&storedAADJSON,
		&transitKeyName,
		&transitKeyVersion,
		&labelsJSON,
	); err != nil {
		return secretValueResponse{}, 0, err
	}

	aadJSON, err := canonicalAAD(tenant, environment, app, name, versionNumber)
	if err != nil {
		return secretValueResponse{}, 0, fmt.Errorf("rebuild aad: %w", err)
	}

	plaintext, err := s.decryptSecret(ctx, ciphertext, wrappedDEK, nonce, aadJSON, transitKeyName)
	if err != nil {
		return secretValueResponse{}, 0, err
	}

	var labels map[string]string
	if len(labelsJSON) > 0 {
		if err := json.Unmarshal(labelsJSON, &labels); err != nil {
			return secretValueResponse{}, 0, fmt.Errorf("unmarshal labels: %w", err)
		}
	}

	return secretValueResponse{
		Version:  versionNumber,
		ValueB64: base64.StdEncoding.EncodeToString(plaintext),
		Labels:   labels,
	}, versionID, nil
}

func (s *secretServer) deleteSecret(ctx context.Context, tenant, environment, app, name string) error {
	pool, err := s.db.Pool(ctx)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `
		UPDATE secret_entries
		SET status = 'deleted', deleted_at = now(), updated_at = now()
		WHERE tenant = $1 AND environment = $2 AND app = $3 AND name = $4
	`, tenant, environment, app, name)
	return err
}

func (s *secretServer) encryptSecret(ctx context.Context, tenant, environment, app string, plaintext, aadJSON []byte) (encryptedSecret, error) {
	transitKeyName := transitKeyName(s.cfg.TransitKeyPrefix, tenant, environment, app)
	plaintextDEK, wrappedDEK, keyVersion, err := s.vault.transitDataKey(ctx, transitKeyName)
	if err != nil {
		return encryptedSecret{}, fmt.Errorf("transit datakey: %w", err)
	}
	defer zeroBytes(plaintextDEK)

	block, err := aes.NewCipher(plaintextDEK)
	if err != nil {
		return encryptedSecret{}, fmt.Errorf("new cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return encryptedSecret{}, fmt.Errorf("new gcm: %w", err)
	}

	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return encryptedSecret{}, fmt.Errorf("random nonce: %w", err)
	}

	return encryptedSecret{
		Ciphertext:        aead.Seal(nil, nonce, plaintext, aadJSON),
		WrappedDEK:        wrappedDEK,
		Nonce:             nonce,
		AADJSON:           aadJSON,
		TransitKeyName:    transitKeyName,
		TransitKeyVersion: keyVersion,
	}, nil
}

func (s *secretServer) decryptSecret(ctx context.Context, ciphertext []byte, wrappedDEK string, nonce, aadJSON []byte, transitKeyName string) ([]byte, error) {
	plaintextDEK, err := s.vault.transitDecrypt(ctx, transitKeyName, wrappedDEK)
	if err != nil {
		return nil, fmt.Errorf("transit decrypt: %w", err)
	}
	defer zeroBytes(plaintextDEK)

	block, err := aes.NewCipher(plaintextDEK)
	if err != nil {
		return nil, fmt.Errorf("new cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("new gcm: %w", err)
	}
	plaintext, err := aead.Open(nil, nonce, ciphertext, aadJSON)
	if err != nil {
		return nil, fmt.Errorf("decrypt ciphertext: %w", err)
	}
	return plaintext, nil
}

func (s *secretServer) logAccess(ctx context.Context, versionID int64, authCtx *authContext, action, decision, reason string) {
	if authCtx == nil {
		authCtx = &authContext{}
	}
	pool, err := s.db.Pool(ctx)
	if err != nil {
		return
	}
	_, _ = pool.Exec(ctx, `
		INSERT INTO secret_access_log (
			secret_version_id, caller_spiffe_id, token_jti, action, decision, reason, issuer, token_use, run_id
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, nullableID(versionID), authCtx.CallerSPIFFEID, authCtx.TokenID, action, decision, reason, authCtx.Issuer, authCtx.TokenUse, authCtx.RunID)
}

func (s *secretServer) logDenied(ctx context.Context, versionID int64, authCtx *authContext, action, reason string) {
	s.logAccess(ctx, versionID, authCtx, action, "deny", reason)
}

func (s *secretServer) logAuthenticationFailure(action string, authCtx *authContext, authErr *authError) {
	if authErr == nil {
		return
	}

	fields := map[string]any{
		"component":    "secret-store-api",
		"event":        "authz",
		"decision":     "deny",
		"action":       action,
		"reason":       authErr.Code,
	}
	if authCtx != nil {
		fields["issuer"] = authCtx.Issuer
	}
	if action == "read" {
		fields["expected_aud"] = s.cfg.ExecutionBrokerAudience
	} else {
		fields["expected_aud"] = s.cfg.ManagementOAuthAudience
	}
	if authCtx != nil {
		fields["caller_spiffe_id"] = authCtx.CallerSPIFFEID
		fields["token_jti"] = authCtx.TokenID
		fields["token_use"] = authCtx.TokenUse
		fields["run_id"] = authCtx.RunID
	}
	if authErr.KeyID != "" {
		fields["kid"] = authErr.KeyID
	}
	if authErr.Cause != nil {
		fields["error"] = authErr.Cause.Error()
	}
	logStructured(fields)
}

func migrateDatabase(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}) error {
	return schema.Apply(ctx, db)
}

func parseSecretPath(path string) (tenant, environment, app, name string, version *int, err error) {
	trimmed := strings.Trim(path, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 6 && len(parts) != 8 {
		return "", "", "", "", nil, errors.New("unexpected path shape")
	}
	if parts[0] != "v1" || parts[1] != "secrets" {
		return "", "", "", "", nil, errors.New("unexpected prefix")
	}
	tenant, environment, app, name = parts[2], parts[3], parts[4], parts[5]
	if len(parts) == 8 {
		if parts[6] != "versions" {
			return "", "", "", "", nil, errors.New("unexpected version segment")
		}
		versionNumber, parseErr := strconv.Atoi(parts[7])
		if parseErr != nil {
			return "", "", "", "", nil, parseErr
		}
		version = &versionNumber
	}
	return tenant, environment, app, name, version, nil
}

func canonicalAAD(tenant, environment, app, name string, version int) ([]byte, error) {
	type aad struct {
		Tenant      string `json:"tenant"`
		Environment string `json:"environment"`
		App         string `json:"app"`
		Name        string `json:"name"`
		Version     int    `json:"version"`
	}
	return json.Marshal(aad{
		Tenant:      tenant,
		Environment: environment,
		App:         app,
		Name:        name,
		Version:     version,
	})
}

func transitKeyName(prefix, tenant, environment, app string) string {
	if prefix != "" {
		return prefix + "-" + app
	}
	return fmt.Sprintf("%s-%s-%s", tenant, environment, app)
}

func zeroBytes(buf []byte) {
	for i := range buf {
		buf[i] = 0
	}
}

func nullableID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}
