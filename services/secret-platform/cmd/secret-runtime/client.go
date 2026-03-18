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

	client := newSPIFFEHTTPClient(source)
	token, err := requestAccessToken(ctx, client, cfg.TokenURL, cfg.SecretScope)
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
	response, err := client.Do(request)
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

	client := newSPIFFEHTTPClient(source)
	for {
		if err := syncSecretToFile(ctx, client, cfg); err != nil {
			log.Printf("sync secret: %v", err)
		}
		time.Sleep(cfg.RefreshInterval)
	}
}

func syncSecretToFile(ctx context.Context, client *http.Client, cfg clientConfig) error {
	token, err := requestAccessToken(ctx, client, cfg.TokenURL, cfg.SecretScope)
	if err != nil {
		return err
	}

	request, err := mustJSONRequest(http.MethodGet, secretEndpoint(cfg), nil, token)
	if err != nil {
		return err
	}
	request = request.WithContext(ctx)

	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return fmt.Errorf("secret read failed with %s", response.Status)
	}

	var payload secretValueResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return fmt.Errorf("decode secret payload: %w", err)
	}
	plaintext, err := base64.StdEncoding.DecodeString(payload.ValueB64)
	if err != nil {
		return fmt.Errorf("decode value_b64: %w", err)
	}
	return writeAtomically(cfg.OutputPath, plaintext)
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
