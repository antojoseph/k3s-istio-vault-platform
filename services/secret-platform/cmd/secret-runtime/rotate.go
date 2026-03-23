package main

import (
	"context"
	"fmt"
	"log"

	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

func runRotateOnce(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadRuntimeServerConfig()
	if err != nil {
		return err
	}

	vaultClient, err := newVaultClient(cfg.VaultAddress, cfg.VaultServerName, cfg.VaultCertRole, cfg.VaultCACertPath, source)
	if err != nil {
		return err
	}
	defer vaultClient.Close()

	svid, err := source.GetX509SVID()
	if err != nil {
		return fmt.Errorf("get x509 svid: %w", err)
	}

	server := &secretServer{
		cfg:   cfg,
		db:    newPostgresPoolManager(vaultClient, cfg.PostgresDatabase, cfg.PostgresHost, cfg.PostgresPort, cfg.PostgresSSLMode, cfg.PostgresDBRole, cfg.PostgresLeaseRefreshBefore),
		vault: vaultClient,
	}
	defer server.db.Close()
	rotated, err := server.rotateActiveSecrets(ctx, svid.ID.String(), getEnv("ROTATION_REASON", "scheduled"))
	if err != nil {
		return err
	}
	log.Printf("rotated %d active secret versions", rotated)
	return nil
}

type rotatableSecret struct {
	EntryID        int64
	Tenant         string
	Environment    string
	App            string
	Name           string
	CurrentVersion int
	VersionID      int64
	Ciphertext     []byte
	WrappedDEK     string
	Nonce          []byte
	AADJSON        []byte
	TransitKeyName string
}

func (s *secretServer) rotateActiveSecrets(ctx context.Context, actor, reason string) (int, error) {
	secrets, err := s.loadRotatableSecrets(ctx)
	if err != nil {
		return 0, err
	}
	if len(secrets) == 0 {
		return 0, nil
	}

	rotatedKeys := make(map[string]struct{}, len(secrets))
	for _, secret := range secrets {
		if _, ok := rotatedKeys[secret.TransitKeyName]; ok {
			continue
		}
		if err := s.vault.transitRotateKey(ctx, secret.TransitKeyName); err != nil {
			return 0, fmt.Errorf("rotate transit key %s: %w", secret.TransitKeyName, err)
		}
		rotatedKeys[secret.TransitKeyName] = struct{}{}
	}

	authCtx := &authContext{CallerSPIFFEID: actor}
	rotated := 0
	for _, secret := range secrets {
		newVersionID, err := s.rotateSecretVersion(ctx, secret, actor, reason)
		if err != nil {
			return rotated, err
		}
		s.logAccess(ctx, newVersionID, authCtx, "rotate", "allow", reason)
		rotated++
	}
	return rotated, nil
}

func (s *secretServer) loadRotatableSecrets(ctx context.Context) ([]rotatableSecret, error) {
	pool, err := s.db.Pool(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `
		SELECT
			se.id,
			se.tenant,
			se.environment,
			se.app,
			se.name,
			sv.id,
			sv.version,
			sv.ciphertext,
			sv.wrapped_dek,
			sv.nonce,
			sv.aad_json,
			sv.transit_key_name,
			se.labels
		FROM secret_entries se
		JOIN LATERAL (
			SELECT
				id,
				version,
				ciphertext,
				wrapped_dek,
				nonce,
				aad_json,
				transit_key_name
			FROM secret_versions
			WHERE secret_entry_id = se.id
			ORDER BY version DESC
			LIMIT 1
		) sv ON true
		WHERE se.status = 'active'
		ORDER BY se.id
	`)
	if err != nil {
		return nil, fmt.Errorf("query rotatable secrets: %w", err)
	}
	defer rows.Close()

	var secrets []rotatableSecret
	for rows.Next() {
		var secret rotatableSecret
		var labelsJSON []byte
		if err := rows.Scan(
			&secret.EntryID,
			&secret.Tenant,
			&secret.Environment,
			&secret.App,
			&secret.Name,
			&secret.VersionID,
			&secret.CurrentVersion,
			&secret.Ciphertext,
			&secret.WrappedDEK,
			&secret.Nonce,
			&secret.AADJSON,
			&secret.TransitKeyName,
			&labelsJSON,
		); err != nil {
			return nil, fmt.Errorf("scan rotatable secret: %w", err)
		}
		secrets = append(secrets, secret)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rotatable secrets: %w", err)
	}
	return secrets, nil
}

func (s *secretServer) rotateSecretVersion(ctx context.Context, secret rotatableSecret, actor, reason string) (int64, error) {
	plaintext, err := s.decryptSecret(ctx, secret.Ciphertext, secret.WrappedDEK, secret.Nonce, secret.AADJSON, secret.TransitKeyName)
	if err != nil {
		return 0, fmt.Errorf("decrypt secret %s/%s/%s/%s: %w", secret.Tenant, secret.Environment, secret.App, secret.Name, err)
	}
	defer zeroBytes(plaintext)

	nextVersion := secret.CurrentVersion + 1
	aadJSON, err := canonicalAAD(secret.Tenant, secret.Environment, secret.App, secret.Name, nextVersion)
	if err != nil {
		return 0, fmt.Errorf("build aad: %w", err)
	}
	sealed, err := s.encryptSecret(ctx, secret.Tenant, secret.Environment, secret.App, plaintext, aadJSON)
	if err != nil {
		return 0, err
	}

	pool, err := s.db.Pool(ctx)
	if err != nil {
		return 0, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin rotation tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var versionID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO secret_versions (
			secret_entry_id,
			version,
			ciphertext,
			wrapped_dek,
			nonce,
			aad_json,
			transit_key_name,
			transit_key_version,
			created_by,
			previous_version_id,
			rotation_reason,
			rewrapped_by,
			rotated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, now())
		RETURNING id
	`, secret.EntryID, nextVersion, sealed.Ciphertext, sealed.WrappedDEK, sealed.Nonce, sealed.AADJSON, sealed.TransitKeyName, sealed.TransitKeyVersion, actor, secret.VersionID, reason, actor).Scan(&versionID); err != nil {
		return 0, fmt.Errorf("insert rotated secret version: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE secret_entries
		SET updated_at = now()
		WHERE id = $1
	`, secret.EntryID); err != nil {
		return 0, fmt.Errorf("update secret entry: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit rotation tx: %w", err)
	}
	return versionID, nil
}
