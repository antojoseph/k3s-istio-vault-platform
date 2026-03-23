package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatalf("usage: %s <server|broker|seed|sync-env|read-once|start-run|end-run|rotate-once|bootstrap-db|tcp-proxy>", os.Args[0])
	}

	ctx := context.Background()
	source, err := workloadapi.NewX509Source(ctx)
	if err != nil {
		log.Fatalf("create x509 source: %v", err)
	}
	defer source.Close()

	switch os.Args[1] {
	case "server":
		if err := runServer(ctx, source); err != nil {
			log.Fatalf("run server: %v", err)
		}
	case "broker":
		if err := runExecutionBroker(ctx, source); err != nil {
			log.Fatalf("run broker: %v", err)
		}
	case "seed":
		if err := runSeed(ctx, source); err != nil {
			log.Fatalf("run seed: %v", err)
		}
	case "sync-env":
		if err := runSyncEnv(ctx, source); err != nil {
			log.Fatalf("run sync-env: %v", err)
		}
	case "read-once":
		if err := runReadOnce(ctx, source); err != nil {
			log.Fatalf("run read-once: %v", err)
		}
	case "start-run":
		if err := runStartRun(ctx, source); err != nil {
			log.Fatalf("run start-run: %v", err)
		}
	case "end-run":
		if err := runEndRun(ctx, source); err != nil {
			log.Fatalf("run end-run: %v", err)
		}
	case "rotate-once":
		if err := runRotateOnce(ctx, source); err != nil {
			log.Fatalf("run rotate-once: %v", err)
		}
	case "bootstrap-db":
		if err := runBootstrapDB(ctx, source); err != nil {
			log.Fatalf("run bootstrap-db: %v", err)
		}
	case "tcp-proxy":
		if err := runTCPProxy(ctx, source); err != nil {
			log.Fatalf("run tcp-proxy: %v", err)
		}
	default:
		log.Fatalf("unknown subcommand %q", os.Args[1])
	}
}

type runtimeServerConfig struct {
	ListenAddr                         string
	PostgresDatabase                   string
	PostgresHost                       string
	PostgresPort                       int
	PostgresSSLMode                    string
	PostgresDBRole                     string
	PostgresLeaseRefreshBefore         time.Duration
	TrustDomain                        string
	ManagementOAuthIssuer              string
	ManagementOAuthAudience            string
	ManagementOAuthJWKSURL             string
	ManagementOAuthJWKSRefreshInterval time.Duration
	ManagementOAuthServerID            string
	ExecutionBrokerIssuer              string
	ExecutionBrokerAudience            string
	ExecutionBrokerJWKSURL             string
	ExecutionBrokerJWKSRefreshInterval time.Duration
	ExecutionBrokerServerID            string
	PolicyPath                         string
	VaultAddress                       string
	VaultCACertPath                    string
	VaultServerName                    string
	VaultCertRole                      string
	TransitKeyPrefix                   string
}

type clientConfig struct {
	ManagementTokenURL      string
	ExecutionBrokerURL      string
	SecretStoreURL          string
	SecretStoreNS           string
	TrustDomain             string
	ManagementOAuthServerID string
	ExecutionBrokerServerID string
	StoreServerID           string
	SecretTenant            string
	SecretEnv               string
	SecretApp               string
	SecretName              string
	SecretScope             string
	SecretValue             string
	OutputPath              string
	RunID                   string
	RunNamespace            string
	RunServiceAccount       string
	RunSPIFFEID             string
	RunLeaseTTL             time.Duration
	RunCleanupTimeout       time.Duration
	RefreshInterval         time.Duration
}

type tcpProxyConfig struct {
	Mode             string
	ListenNetwork    string
	ListenAddr       string
	UpstreamAddr     string
	UpstreamSPIFFEID string
	AllowedSPIFFEIDs []string
}

func loadRuntimeServerConfig() (runtimeServerConfig, error) {
	trustDomain := getEnv("TRUST_DOMAIN", "cluster.local")
	managementOAuthIssuer := mustEnv("MANAGEMENT_OAUTH_ISSUER")
	managementJWKSRefreshInterval, err := time.ParseDuration(getEnv("MANAGEMENT_OAUTH_JWKS_REFRESH_INTERVAL", "1m"))
	if err != nil {
		return runtimeServerConfig{}, fmt.Errorf("parse management jwks refresh interval: %w", err)
	}
	executionBrokerJWKSRefreshInterval, err := time.ParseDuration(getEnv("EXECUTION_BROKER_JWKS_REFRESH_INTERVAL", "1m"))
	if err != nil {
		return runtimeServerConfig{}, fmt.Errorf("parse execution broker jwks refresh interval: %w", err)
	}
	postgresPort, err := strconv.Atoi(getEnv("POSTGRES_PORT", "6432"))
	if err != nil {
		return runtimeServerConfig{}, fmt.Errorf("parse postgres port: %w", err)
	}
	postgresLeaseRefreshBefore, err := time.ParseDuration(getEnv("POSTGRES_LEASE_REFRESH_BEFORE", "2m"))
	if err != nil {
		return runtimeServerConfig{}, fmt.Errorf("parse postgres lease refresh before: %w", err)
	}
	return runtimeServerConfig{
		ListenAddr:                         getEnv("LISTEN_ADDR", ":8443"),
		PostgresDatabase:                   mustEnv("POSTGRES_DATABASE"),
		PostgresHost:                       mustEnv("POSTGRES_HOST"),
		PostgresPort:                       postgresPort,
		PostgresSSLMode:                    getEnv("POSTGRES_SSLMODE", "disable"),
		PostgresDBRole:                     mustEnv("POSTGRES_DB_ROLE"),
		PostgresLeaseRefreshBefore:         postgresLeaseRefreshBefore,
		TrustDomain:                        trustDomain,
		ManagementOAuthIssuer:              managementOAuthIssuer,
		ManagementOAuthAudience:            getEnv("MANAGEMENT_OAUTH_AUDIENCE", "secret-store-api"),
		ManagementOAuthJWKSURL:             getEnv("MANAGEMENT_OAUTH_JWKS_URL", strings.TrimRight(managementOAuthIssuer, "/")+"/.well-known/jwks.json"),
		ManagementOAuthJWKSRefreshInterval: managementJWKSRefreshInterval,
		ManagementOAuthServerID:            getEnv("MANAGEMENT_OAUTH_SERVER_SPIFFE_ID", fmt.Sprintf("spiffe://%s/ns/secret-store/sa/oauth-svid-as", trustDomain)),
		ExecutionBrokerIssuer:              mustEnv("EXECUTION_BROKER_ISSUER"),
		ExecutionBrokerAudience:            getEnv("EXECUTION_BROKER_AUDIENCE", "secret-store-api"),
		ExecutionBrokerJWKSURL:             getEnv("EXECUTION_BROKER_JWKS_URL", strings.TrimRight(mustEnv("EXECUTION_BROKER_ISSUER"), "/")+"/.well-known/jwks.json"),
		ExecutionBrokerJWKSRefreshInterval: executionBrokerJWKSRefreshInterval,
		ExecutionBrokerServerID:            getEnv("EXECUTION_BROKER_SERVER_SPIFFE_ID", fmt.Sprintf("spiffe://%s/ns/secret-store/sa/execution-broker", trustDomain)),
		PolicyPath:                         getEnv("POLICY_PATH", "/etc/oauth/policy/policy.json"),
		VaultAddress:                       mustEnv("VAULT_ADDR"),
		VaultCACertPath:                    getEnv("VAULT_CACERT", "/etc/vault/tls/ca.crt"),
		VaultServerName:                    getEnv("VAULT_SERVER_NAME", "vault.vault.svc.cluster.local"),
		VaultCertRole:                      getEnv("VAULT_CERT_ROLE", "secret-store-api"),
		TransitKeyPrefix:                   strings.TrimSpace(os.Getenv("TRANSIT_KEY_PREFIX")),
	}, nil
}

func loadClientConfig() (clientConfig, error) {
	refreshInterval, err := time.ParseDuration(getEnv("REFRESH_INTERVAL", "5m"))
	if err != nil {
		return clientConfig{}, fmt.Errorf("parse refresh interval: %w", err)
	}
	trustDomain := getEnv("TRUST_DOMAIN", "cluster.local")
	secretStoreNS := getEnv("SECRET_STORE_NAMESPACE", "secret-store")
	runLeaseTTL, err := time.ParseDuration(getEnv("RUN_LEASE_TTL", "2h"))
	if err != nil {
		return clientConfig{}, fmt.Errorf("parse run lease ttl: %w", err)
	}
	runCleanupTimeout, err := time.ParseDuration(getEnv("RUN_CLEANUP_TIMEOUT", "5m"))
	if err != nil {
		return clientConfig{}, fmt.Errorf("parse run cleanup timeout: %w", err)
	}
	cfg := clientConfig{
		ManagementTokenURL:      strings.TrimSpace(os.Getenv("OAUTH_TOKEN_URL")),
		ExecutionBrokerURL:      strings.TrimSpace(os.Getenv("EXECUTION_BROKER_URL")),
		SecretStoreURL:          strings.TrimSpace(os.Getenv("SECRET_STORE_URL")),
		SecretStoreNS:           secretStoreNS,
		TrustDomain:             trustDomain,
		ManagementOAuthServerID: getEnv("OAUTH_SERVER_SPIFFE_ID", fmt.Sprintf("spiffe://%s/ns/%s/sa/oauth-svid-as", trustDomain, secretStoreNS)),
		ExecutionBrokerServerID: getEnv("EXECUTION_BROKER_SERVER_SPIFFE_ID", fmt.Sprintf("spiffe://%s/ns/%s/sa/execution-broker", trustDomain, secretStoreNS)),
		StoreServerID:           getEnv("SECRET_STORE_SERVER_SPIFFE_ID", fmt.Sprintf("spiffe://%s/ns/%s/sa/secret-store-api", trustDomain, secretStoreNS)),
		SecretTenant:            strings.TrimSpace(os.Getenv("SECRET_TENANT")),
		SecretEnv:               strings.TrimSpace(os.Getenv("SECRET_ENVIRONMENT")),
		SecretApp:               strings.TrimSpace(os.Getenv("SECRET_APP")),
		SecretName:              strings.TrimSpace(os.Getenv("SECRET_NAME")),
		SecretScope:             strings.TrimSpace(os.Getenv("SECRET_SCOPE")),
		SecretValue:             os.Getenv("SECRET_VALUE"),
		OutputPath:              strings.TrimSpace(os.Getenv("OUTPUT_PATH")),
		RunID:                   strings.TrimSpace(os.Getenv("RUN_ID")),
		RunNamespace:            strings.TrimSpace(os.Getenv("RUN_NAMESPACE")),
		RunServiceAccount:       strings.TrimSpace(os.Getenv("RUN_SERVICE_ACCOUNT")),
		RunSPIFFEID:             strings.TrimSpace(os.Getenv("RUN_SPIFFE_ID")),
		RunLeaseTTL:             runLeaseTTL,
		RunCleanupTimeout:       runCleanupTimeout,
		RefreshInterval:         refreshInterval,
	}
	if cfg.RunSPIFFEID == "" && cfg.RunNamespace != "" && cfg.RunServiceAccount != "" {
		cfg.RunSPIFFEID = fmt.Sprintf("spiffe://%s/ns/%s/sa/%s", trustDomain, cfg.RunNamespace, cfg.RunServiceAccount)
	}
	return cfg, nil
}

func loadTCPProxyConfig() tcpProxyConfig {
	mode := strings.ToLower(getEnv("PROXY_MODE", "client"))
	allowed := strings.Split(strings.TrimSpace(os.Getenv("PROXY_ALLOWED_SPIFFE_IDS")), ",")
	return tcpProxyConfig{
		Mode:             mode,
		ListenNetwork:    strings.ToLower(getEnv("PROXY_LISTEN_NETWORK", "tcp")),
		ListenAddr:       mustEnv("PROXY_LISTEN_ADDR"),
		UpstreamAddr:     mustEnv("PROXY_UPSTREAM_ADDR"),
		UpstreamSPIFFEID: strings.TrimSpace(os.Getenv("PROXY_UPSTREAM_SPIFFE_ID")),
		AllowedSPIFFEIDs: allowed,
	}
}

func mustEnv(key string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		log.Fatalf("missing required environment variable %s", key)
	}
	return value
}

func getEnv(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, errCode string) {
	writeJSON(w, status, map[string]string{"error": errCode})
}

func createDBPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}
	deadline := time.Now().Add(45 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return pool, nil
		}
		if time.Now().After(deadline) {
			pool.Close()
			return nil, fmt.Errorf("ping postgres: %w", err)
		}
		time.Sleep(1 * time.Second)
	}
}
