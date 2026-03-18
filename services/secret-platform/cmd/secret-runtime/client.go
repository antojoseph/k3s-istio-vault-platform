package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

func runSeed(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadClientConfig()
	if err != nil {
		return err
	}
	if cfg.SecretScope == "" {
		cfg.SecretScope = fmt.Sprintf("secret:write:%s/%s/%s/*", cfg.SecretTenant, cfg.SecretEnv, cfg.SecretApp)
	}
	if cfg.SecretValue == "" {
		return fmt.Errorf("SECRET_VALUE is required for seed mode")
	}

	oauthClient, err := newSPIFFEHTTPClient(source, cfg.OAuthServerID)
	if err != nil {
		return fmt.Errorf("create oauth client: %w", err)
	}
	secretStoreClient, err := newSPIFFEHTTPClient(source, cfg.StoreServerID)
	if err != nil {
		return fmt.Errorf("create secret store client: %w", err)
	}
	token, err := requestAccessToken(ctx, oauthClient, cfg.TokenURL, cfg.SecretScope)
	if err != nil {
		return err
	}

	body := secretWriteRequest{
		ValueB64: base64.StdEncoding.EncodeToString([]byte(cfg.SecretValue)),
		Labels: map[string]string{
			"mode": "seed",
		},
	}
	request, err := mustJSONRequest(http.MethodPut, secretEndpoint(cfg), body, token)
	if err != nil {
		return err
	}
	request = request.WithContext(ctx)
	response, err := secretStoreClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return fmt.Errorf("seed request failed with %s", response.Status)
	}
	log.Printf("seeded %s/%s/%s/%s", cfg.SecretTenant, cfg.SecretEnv, cfg.SecretApp, cfg.SecretName)
	return nil
}

func runSyncEnv(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadClientConfig()
	if err != nil {
		return err
	}
	if cfg.OutputPath == "" {
		return fmt.Errorf("OUTPUT_PATH is required for sync-env mode")
	}
	if cfg.SecretScope == "" {
		cfg.SecretScope = fmt.Sprintf("secret:read:%s/%s/%s/*", cfg.SecretTenant, cfg.SecretEnv, cfg.SecretApp)
	}

	oauthClient, err := newSPIFFEHTTPClient(source, cfg.OAuthServerID)
	if err != nil {
		return fmt.Errorf("create oauth client: %w", err)
	}
	secretStoreClient, err := newSPIFFEHTTPClient(source, cfg.StoreServerID)
	if err != nil {
		return fmt.Errorf("create secret store client: %w", err)
	}
	for {
		if err := syncSecretToFile(ctx, oauthClient, secretStoreClient, cfg); err != nil {
			log.Printf("sync secret: %v", err)
		}
		time.Sleep(cfg.RefreshInterval)
	}
}

func runReadOnce(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadClientConfig()
	if err != nil {
		return err
	}
	if cfg.SecretScope == "" {
		cfg.SecretScope = fmt.Sprintf("secret:read:%s/%s/%s/*", cfg.SecretTenant, cfg.SecretEnv, cfg.SecretApp)
	}

	oauthClient, err := newSPIFFEHTTPClient(source, cfg.OAuthServerID)
	if err != nil {
		return fmt.Errorf("create oauth client: %w", err)
	}
	secretStoreClient, err := newSPIFFEHTTPClient(source, cfg.StoreServerID)
	if err != nil {
		return fmt.Errorf("create secret store client: %w", err)
	}

	plaintext, err := readSecretPlaintext(ctx, oauthClient, secretStoreClient, cfg)
	if err != nil {
		return err
	}
	if cfg.OutputPath != "" {
		if err := writeAtomically(cfg.OutputPath, plaintext); err != nil {
			return err
		}
	}
	if _, err := os.Stdout.Write(plaintext); err != nil {
		return err
	}
	if len(plaintext) == 0 || plaintext[len(plaintext)-1] != '\n' {
		if _, err := os.Stdout.Write([]byte("\n")); err != nil {
			return err
		}
	}
	return nil
}

func syncSecretToFile(ctx context.Context, oauthClient, secretStoreClient *http.Client, cfg clientConfig) error {
	plaintext, err := readSecretPlaintext(ctx, oauthClient, secretStoreClient, cfg)
	if err != nil {
		return err
	}
	return writeAtomically(cfg.OutputPath, plaintext)
}

func readSecretPlaintext(ctx context.Context, oauthClient, secretStoreClient *http.Client, cfg clientConfig) ([]byte, error) {
	token, err := requestAccessToken(ctx, oauthClient, cfg.TokenURL, cfg.SecretScope)
	if err != nil {
		return nil, err
	}

	request, err := mustJSONRequest(http.MethodGet, secretEndpoint(cfg), nil, token)
	if err != nil {
		return nil, err
	}
	request = request.WithContext(ctx)

	response, err := secretStoreClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return nil, fmt.Errorf("secret read failed with %s", response.Status)
	}

	var payload secretValueResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode secret payload: %w", err)
	}
	plaintext, err := base64.StdEncoding.DecodeString(payload.ValueB64)
	if err != nil {
		return nil, fmt.Errorf("decode value_b64: %w", err)
	}
	return plaintext, nil
}

func secretEndpoint(cfg clientConfig) string {
	return fmt.Sprintf(
		"%s/v1/secrets/%s/%s/%s/%s",
		strings.TrimRight(cfg.SecretStoreURL, "/"),
		cfg.SecretTenant,
		cfg.SecretEnv,
		cfg.SecretApp,
		cfg.SecretName,
	)
}

func writeAtomically(path string, contents []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tempPath := path + ".tmp"
	if err := os.WriteFile(tempPath, contents, 0o640); err != nil {
		return err
	}
	return os.Rename(tempPath, path)
}
