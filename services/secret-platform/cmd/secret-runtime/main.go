package main

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatalf("usage: %s <server|seed|sync-env|rotate-once|tcp-proxy>", os.Args[0])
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
	case "seed":
		if err := runSeed(ctx, source); err != nil {
			log.Fatalf("run seed: %v", err)
		}
	case "sync-env":
		if err := runSyncEnv(ctx, source); err != nil {
			log.Fatalf("run sync-env: %v", err)
		}
	case "rotate-once":
		if err := runRotateOnce(ctx, source); err != nil {
			log.Fatalf("run rotate-once: %v", err)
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
	ListenAddr         string
	PostgresDSN        string
	TrustDomain        string
	OAuthIssuer        string
	OAuthAudience      string
	OAuthPublicKeyPath string
	PolicyPath         string
	VaultAddress       string
	VaultCACertPath    string
	VaultCertRole      string
	TransitKeyPrefix   string
}

type clientConfig struct {
	TokenURL        string
	SecretStoreURL  string
	SecretStoreNS   string
	TrustDomain     string
	OAuthServerID   string
	StoreServerID   string
	SecretTenant    string
	SecretEnv       string
	SecretApp       string
	SecretName      string
	SecretScope     string
	SecretValue     string
	OutputPath      string
	RefreshInterval time.Duration
}

type tcpProxyConfig struct {
	Mode             string
	ListenAddr       string
	UpstreamAddr     string
	UpstreamSPIFFEID string
	AllowedSPIFFEIDs []string
}

func loadRuntimeServerConfig() runtimeServerConfig {
	return runtimeServerConfig{
		ListenAddr:         getEnv("LISTEN_ADDR", ":8443"),
		PostgresDSN:        mustEnv("POSTGRES_DSN"),
		TrustDomain:        getEnv("TRUST_DOMAIN", "cluster.local"),
		OAuthIssuer:        mustEnv("OAUTH_ISSUER"),
		OAuthAudience:      getEnv("OAUTH_AUDIENCE", "secret-store-api"),
		OAuthPublicKeyPath: getEnv("OAUTH_PUBLIC_KEY_PATH", "/etc/oauth/keys/public.pem"),
		PolicyPath:         getEnv("POLICY_PATH", "/etc/oauth/policy/policy.json"),
		VaultAddress:       mustEnv("VAULT_ADDR"),
		VaultCACertPath:    getEnv("VAULT_CACERT", "/etc/vault/tls/ca.crt"),
		VaultCertRole:      getEnv("VAULT_CERT_ROLE", "secret-store-api"),
		TransitKeyPrefix:   strings.TrimSpace(os.Getenv("TRANSIT_KEY_PREFIX")),
	}
}

func loadClientConfig() (clientConfig, error) {
	refreshInterval, err := time.ParseDuration(getEnv("REFRESH_INTERVAL", "5m"))
	if err != nil {
		return clientConfig{}, fmt.Errorf("parse refresh interval: %w", err)
	}
	trustDomain := getEnv("TRUST_DOMAIN", "cluster.local")
	secretStoreNS := getEnv("SECRET_STORE_NAMESPACE", "secret-store")
	return clientConfig{
		TokenURL:        mustEnv("OAUTH_TOKEN_URL"),
		SecretStoreURL:  mustEnv("SECRET_STORE_URL"),
		SecretStoreNS:   secretStoreNS,
		TrustDomain:     trustDomain,
		OAuthServerID:   getEnv("OAUTH_SERVER_SPIFFE_ID", fmt.Sprintf("spiffe://%s/ns/%s/sa/oauth-svid-as", trustDomain, secretStoreNS)),
		StoreServerID:   getEnv("SECRET_STORE_SERVER_SPIFFE_ID", fmt.Sprintf("spiffe://%s/ns/%s/sa/secret-store-api", trustDomain, secretStoreNS)),
		SecretTenant:    mustEnv("SECRET_TENANT"),
		SecretEnv:       mustEnv("SECRET_ENVIRONMENT"),
		SecretApp:       mustEnv("SECRET_APP"),
		SecretName:      mustEnv("SECRET_NAME"),
		SecretScope:     strings.TrimSpace(os.Getenv("SECRET_SCOPE")),
		SecretValue:     os.Getenv("SECRET_VALUE"),
		OutputPath:      strings.TrimSpace(os.Getenv("OUTPUT_PATH")),
		RefreshInterval: refreshInterval,
	}, nil
}

func loadTCPProxyConfig() tcpProxyConfig {
	mode := strings.ToLower(getEnv("PROXY_MODE", "client"))
	allowed := strings.Split(strings.TrimSpace(os.Getenv("PROXY_ALLOWED_SPIFFE_IDS")), ",")
	return tcpProxyConfig{
		Mode:             mode,
		ListenAddr:       mustEnv("PROXY_LISTEN_ADDR"),
		UpstreamAddr:     mustEnv("PROXY_UPSTREAM_ADDR"),
		UpstreamSPIFFEID: strings.TrimSpace(os.Getenv("PROXY_UPSTREAM_SPIFFE_ID")),
		AllowedSPIFFEIDs: allowed,
	}
}

func loadRSAPublicKey(path string) (*rsa.PublicKey, error) {
	keyBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read public key: %w", err)
	}
	block, _ := pem.Decode(keyBytes)
	if block == nil {
		return nil, errors.New("public key missing PEM block")
	}
	publicKeyAny, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse public key: %w", err)
	}
	publicKey, ok := publicKeyAny.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("public key is not RSA")
	}
	return publicKey, nil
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
