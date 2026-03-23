package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/schema"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

type bootstrapDBConfig struct {
	PostgresDatabase     string
	PostgresDirectHost   string
	PostgresDirectPort   int
	PostgresSSLMode      string
	PostgresAdminUser    string
	PostgresAdminPass    string
	VaultAddress         string
	VaultCACertPath      string
	VaultServerName      string
	VaultCertRole        string
	VaultDatabaseName    string
	VaultDatabasePlugin  string
	SecretStoreAPIDBRole string
	ExecutionBrokerDBRole string
	RotatorDBRole        string
}

func runBootstrapDB(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadBootstrapDBConfig()
	if err != nil {
		return err
	}

	db, err := createBootstrapDBPool(ctx, cfg.PostgresDatabase, cfg.PostgresDirectHost, cfg.PostgresDirectPort, cfg.PostgresSSLMode, cfg.PostgresAdminUser, cfg.PostgresAdminPass)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := schema.Apply(ctx, db); err != nil {
		return err
	}

	vaultClient, err := newVaultClient(cfg.VaultAddress, cfg.VaultServerName, cfg.VaultCertRole, cfg.VaultCACertPath, source)
	if err != nil {
		return err
	}
	defer vaultClient.Close()

	if err := vaultClient.ensureDatabaseSecretsEngine(ctx); err != nil {
		return fmt.Errorf("ensure database secrets engine: %w", err)
	}
	if err := vaultClient.databaseWriteConfig(ctx, cfg.VaultDatabaseName, map[string]any{
		"plugin_name":      cfg.VaultDatabasePlugin,
		"allowed_roles":    strings.Join([]string{cfg.SecretStoreAPIDBRole, cfg.ExecutionBrokerDBRole, cfg.RotatorDBRole}, ","),
		"connection_url":   fmt.Sprintf("postgresql://{{username}}:{{password}}@%s:%d/%s?sslmode=%s", cfg.PostgresDirectHost, cfg.PostgresDirectPort, cfg.PostgresDatabase, cfg.PostgresSSLMode),
		"username":         cfg.PostgresAdminUser,
		"password":         cfg.PostgresAdminPass,
		"verify_connection": true,
	}); err != nil {
		return fmt.Errorf("configure vault database connection: %w", err)
	}
	if err := writeVaultDBRole(ctx, vaultClient, cfg.SecretStoreAPIDBRole, cfg.VaultDatabaseName, secretStoreAPICreationStatements(cfg.PostgresDatabase)); err != nil {
		return err
	}
	if err := writeVaultDBRole(ctx, vaultClient, cfg.ExecutionBrokerDBRole, cfg.VaultDatabaseName, executionBrokerCreationStatements(cfg.PostgresDatabase)); err != nil {
		return err
	}
	if err := writeVaultDBRole(ctx, vaultClient, cfg.RotatorDBRole, cfg.VaultDatabaseName, rotatorCreationStatements(cfg.PostgresDatabase)); err != nil {
		return err
	}
	return nil
}

func loadBootstrapDBConfig() (bootstrapDBConfig, error) {
	port, err := strconv.Atoi(getEnv("POSTGRES_DIRECT_PORT", "5432"))
	if err != nil {
		return bootstrapDBConfig{}, fmt.Errorf("parse postgres direct port: %w", err)
	}
	return bootstrapDBConfig{
		PostgresDatabase:      mustEnv("POSTGRES_DATABASE"),
		PostgresDirectHost:    mustEnv("POSTGRES_DIRECT_HOST"),
		PostgresDirectPort:    port,
		PostgresSSLMode:       getEnv("POSTGRES_SSLMODE", "disable"),
		PostgresAdminUser:     mustEnv("POSTGRES_ADMIN_USERNAME"),
		PostgresAdminPass:     mustEnv("POSTGRES_ADMIN_PASSWORD"),
		VaultAddress:          mustEnv("VAULT_ADDR"),
		VaultCACertPath:       getEnv("VAULT_CACERT", "/etc/vault/tls/ca.crt"),
		VaultServerName:       getEnv("VAULT_SERVER_NAME", "vault.vault.svc.cluster.local"),
		VaultCertRole:         getEnv("VAULT_CERT_ROLE", "secret-store-db-bootstrap"),
		VaultDatabaseName:     getEnv("VAULT_DATABASE_NAME", "secret-store-postgres"),
		VaultDatabasePlugin:   getEnv("VAULT_DATABASE_PLUGIN_NAME", "postgresql-database-plugin"),
		SecretStoreAPIDBRole:  getEnv("SECRET_STORE_API_DB_ROLE", "secret-store-api-db"),
		ExecutionBrokerDBRole: getEnv("EXECUTION_BROKER_DB_ROLE", "execution-broker-db"),
		RotatorDBRole:         getEnv("SECRET_STORE_ROTATOR_DB_ROLE", "secret-store-rotator-db"),
	}, nil
}

func writeVaultDBRole(ctx context.Context, vault *vaultClient, roleName, dbName string, creationStatements []string) error {
	return vault.databaseWriteRole(ctx, roleName, map[string]any{
		"db_name":               dbName,
		"creation_statements":   creationStatements,
		"revocation_statements": []string{`REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA public FROM "{{name}}"`, `REVOKE ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA public FROM "{{name}}"`, `DROP ROLE IF EXISTS "{{name}}"`},
		"default_ttl":           "15m",
		"max_ttl":               "1h",
	})
}

func secretStoreAPICreationStatements(database string) []string {
	return []string{
		fmt.Sprintf(`CREATE ROLE "{{name}}" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}'`),
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO "{{name}}"`, database),
		`GRANT USAGE ON SCHEMA public TO "{{name}}"`,
		`GRANT SELECT, INSERT, UPDATE ON TABLE secret_entries TO "{{name}}"`,
		`GRANT SELECT, INSERT, UPDATE ON TABLE secret_versions TO "{{name}}"`,
		`GRANT INSERT ON TABLE secret_access_log TO "{{name}}"`,
		`GRANT USAGE, SELECT ON SEQUENCE secret_entries_id_seq, secret_versions_id_seq, secret_access_log_id_seq TO "{{name}}"`,
	}
}

func executionBrokerCreationStatements(database string) []string {
	return []string{
		fmt.Sprintf(`CREATE ROLE "{{name}}" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}'`),
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO "{{name}}"`, database),
		`GRANT USAGE ON SCHEMA public TO "{{name}}"`,
		`GRANT SELECT, INSERT, UPDATE ON TABLE run_registrations TO "{{name}}"`,
		`GRANT INSERT ON TABLE execution_broker_audit TO "{{name}}"`,
		`GRANT USAGE, SELECT ON SEQUENCE run_registrations_id_seq, execution_broker_audit_id_seq TO "{{name}}"`,
	}
}

func rotatorCreationStatements(database string) []string {
	return []string{
		fmt.Sprintf(`CREATE ROLE "{{name}}" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}'`),
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO "{{name}}"`, database),
		`GRANT USAGE ON SCHEMA public TO "{{name}}"`,
		`GRANT SELECT, UPDATE ON TABLE secret_entries TO "{{name}}"`,
		`GRANT SELECT, INSERT ON TABLE secret_versions TO "{{name}}"`,
		`GRANT INSERT ON TABLE secret_access_log TO "{{name}}"`,
		`GRANT USAGE, SELECT ON SEQUENCE secret_versions_id_seq, secret_access_log_id_seq TO "{{name}}"`,
	}
}
