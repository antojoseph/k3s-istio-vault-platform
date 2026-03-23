package schema

import (
	"context"

	"github.com/jackc/pgx/v5/pgconn"
)

type execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

func Statements() []string {
	return []string{
		`
			CREATE TABLE IF NOT EXISTS secret_entries (
				id BIGSERIAL PRIMARY KEY,
				tenant TEXT NOT NULL,
				environment TEXT NOT NULL,
				app TEXT NOT NULL,
				name TEXT NOT NULL,
				status TEXT NOT NULL DEFAULT 'active',
				owner_principal TEXT NOT NULL,
				labels JSONB NOT NULL DEFAULT '{}'::jsonb,
				created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
				updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
				deleted_at TIMESTAMPTZ NULL,
				UNIQUE (tenant, environment, app, name)
			)
		`,
		`
			CREATE TABLE IF NOT EXISTS secret_versions (
				id BIGSERIAL PRIMARY KEY,
				secret_entry_id BIGINT NOT NULL REFERENCES secret_entries(id) ON DELETE CASCADE,
				version INTEGER NOT NULL,
				ciphertext BYTEA NOT NULL,
				wrapped_dek TEXT NOT NULL,
				nonce BYTEA NOT NULL,
				aad_json JSONB NOT NULL,
				transit_key_name TEXT NOT NULL,
				transit_key_version INTEGER NOT NULL,
				created_by TEXT NOT NULL,
				previous_version_id BIGINT NULL REFERENCES secret_versions(id) ON DELETE SET NULL,
				rotation_reason TEXT NOT NULL DEFAULT '',
				rewrapped_by TEXT NOT NULL DEFAULT '',
				rotated_at TIMESTAMPTZ NULL,
				created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
				UNIQUE (secret_entry_id, version)
			)
		`,
		`
			CREATE TABLE IF NOT EXISTS secret_access_log (
				id BIGSERIAL PRIMARY KEY,
				secret_version_id BIGINT NULL REFERENCES secret_versions(id) ON DELETE SET NULL,
				caller_spiffe_id TEXT NOT NULL DEFAULT '',
				token_jti TEXT NOT NULL DEFAULT '',
				action TEXT NOT NULL,
				decision TEXT NOT NULL,
				reason TEXT NOT NULL DEFAULT '',
				issuer TEXT NOT NULL DEFAULT '',
				token_use TEXT NOT NULL DEFAULT '',
				run_id TEXT NOT NULL DEFAULT '',
				created_at TIMESTAMPTZ NOT NULL DEFAULT now()
			)
		`,
		`
			CREATE TABLE IF NOT EXISTS run_registrations (
				id BIGSERIAL PRIMARY KEY,
				run_id TEXT NOT NULL,
				namespace TEXT NOT NULL,
				service_account TEXT NOT NULL,
				spiffe_id TEXT NOT NULL,
				read_scopes JSONB NOT NULL DEFAULT '[]'::jsonb,
				status TEXT NOT NULL DEFAULT 'active',
				expires_at TIMESTAMPTZ NOT NULL,
				created_by TEXT NOT NULL,
				created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
				revoked_at TIMESTAMPTZ NULL
			)
		`,
		`
			CREATE UNIQUE INDEX IF NOT EXISTS run_registrations_active_run_id_idx
			ON run_registrations (run_id)
			WHERE status = 'active'
		`,
		`
			CREATE UNIQUE INDEX IF NOT EXISTS run_registrations_active_spiffe_id_idx
			ON run_registrations (spiffe_id)
			WHERE status = 'active'
		`,
		`
			CREATE INDEX IF NOT EXISTS run_registrations_spiffe_id_idx
			ON run_registrations (spiffe_id)
		`,
		`
			CREATE INDEX IF NOT EXISTS run_registrations_expires_at_idx
			ON run_registrations (expires_at)
		`,
		`
			CREATE TABLE IF NOT EXISTS execution_broker_audit (
				id BIGSERIAL PRIMARY KEY,
				run_id TEXT NOT NULL DEFAULT '',
				caller_spiffe_id TEXT NOT NULL DEFAULT '',
				action TEXT NOT NULL,
				decision TEXT NOT NULL,
				reason TEXT NOT NULL DEFAULT '',
				token_jti TEXT NOT NULL DEFAULT '',
				created_at TIMESTAMPTZ NOT NULL DEFAULT now()
			)
		`,
		`ALTER TABLE secret_versions ADD COLUMN IF NOT EXISTS previous_version_id BIGINT NULL`,
		`ALTER TABLE secret_versions ADD COLUMN IF NOT EXISTS rotation_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE secret_versions ADD COLUMN IF NOT EXISTS rewrapped_by TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE secret_versions ADD COLUMN IF NOT EXISTS rotated_at TIMESTAMPTZ NULL`,
		`ALTER TABLE secret_access_log ADD COLUMN IF NOT EXISTS issuer TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE secret_access_log ADD COLUMN IF NOT EXISTS token_use TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE secret_access_log ADD COLUMN IF NOT EXISTS run_id TEXT NOT NULL DEFAULT ''`,
	}
}

func Apply(ctx context.Context, db execer) error {
	for _, statement := range Statements() {
		if _, err := db.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
