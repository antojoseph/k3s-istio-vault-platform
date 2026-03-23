package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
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
	if err := requireSecretPath(cfg); err != nil {
		return err
	}
	if cfg.SecretScope == "" {
		cfg.SecretScope, err = defaultWriteScope(cfg)
		if err != nil {
			return err
		}
	}
	if cfg.SecretValue == "" {
		return fmt.Errorf("SECRET_VALUE is required for seed mode")
	}
	if cfg.ManagementTokenURL == "" {
		return fmt.Errorf("OAUTH_TOKEN_URL is required for seed mode")
	}

	managementClient, err := newSPIFFEHTTPClient(source, cfg.ManagementOAuthServerID)
	if err != nil {
		return fmt.Errorf("create oauth client: %w", err)
	}
	secretStoreClient, err := newSPIFFEHTTPClient(source, cfg.StoreServerID)
	if err != nil {
		return fmt.Errorf("create secret store client: %w", err)
	}
	token, err := requestAccessToken(ctx, managementClient, cfg.ManagementTokenURL, cfg.SecretScope)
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
	if err := requireSecretPath(cfg); err != nil {
		return err
	}
	if cfg.OutputPath == "" {
		return fmt.Errorf("OUTPUT_PATH is required for sync-env mode")
	}
	if cfg.ExecutionBrokerURL == "" {
		return fmt.Errorf("EXECUTION_BROKER_URL is required for sync-env mode")
	}
	if cfg.RunID == "" {
		return fmt.Errorf("RUN_ID is required for sync-env mode")
	}

	brokerClient, err := newSPIFFEHTTPClient(source, cfg.ExecutionBrokerServerID)
	if err != nil {
		return fmt.Errorf("create execution broker client: %w", err)
	}
	secretStoreClient, err := newSPIFFEHTTPClient(source, cfg.StoreServerID)
	if err != nil {
		return fmt.Errorf("create secret store client: %w", err)
	}
	for {
		if err := syncSecretToFile(ctx, brokerClient, secretStoreClient, cfg); err != nil {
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
	if err := requireSecretPath(cfg); err != nil {
		return err
	}
	if cfg.ExecutionBrokerURL == "" {
		return fmt.Errorf("EXECUTION_BROKER_URL is required for read-once mode")
	}
	if cfg.RunID == "" {
		return fmt.Errorf("RUN_ID is required for read-once mode")
	}

	brokerClient, err := newSPIFFEHTTPClient(source, cfg.ExecutionBrokerServerID)
	if err != nil {
		return fmt.Errorf("create execution broker client: %w", err)
	}
	secretStoreClient, err := newSPIFFEHTTPClient(source, cfg.StoreServerID)
	if err != nil {
		return fmt.Errorf("create secret store client: %w", err)
	}

	plaintext, err := readSecretPlaintext(ctx, brokerClient, secretStoreClient, cfg)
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

func runStartRun(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadClientConfig()
	if err != nil {
		return err
	}
	if err := requireRunIdentity(cfg); err != nil {
		return err
	}
	cfg.SecretScope, err = defaultReadScope(cfg)
	if err != nil {
		return err
	}
	if cfg.ExecutionBrokerURL == "" {
		return fmt.Errorf("EXECUTION_BROKER_URL is required for start-run mode")
	}

	kubeClient, err := newKubernetesAPIClient()
	if err != nil {
		return err
	}
	if err := kubeClient.ensureRunNamespace(ctx, cfg.RunNamespace); err != nil {
		return err
	}
	if err := kubeClient.ensureRunServiceAccount(ctx, cfg.RunNamespace, cfg.RunServiceAccount); err != nil {
		return err
	}
	return registerRun(ctx, source, cfg)
}

func runEndRun(ctx context.Context, source *workloadapi.X509Source) error {
	cfg, err := loadClientConfig()
	if err != nil {
		return err
	}
	if err := requireRunIdentity(cfg); err != nil {
		return err
	}
	if cfg.ExecutionBrokerURL == "" {
		return fmt.Errorf("EXECUTION_BROKER_URL is required for end-run mode")
	}

	brokerClient, err := newSPIFFEHTTPClient(source, cfg.ExecutionBrokerServerID)
	if err != nil {
		return fmt.Errorf("create execution broker client: %w", err)
	}
	if err := revokeRun(ctx, brokerClient, cfg.ExecutionBrokerURL, cfg.RunID); err != nil {
		return err
	}

	kubeClient, err := newKubernetesAPIClient()
	if err != nil {
		return err
	}
	if err := kubeClient.deleteNamespace(ctx, cfg.RunNamespace); err != nil {
		return err
	}
	cleanupCtx, cancel := context.WithTimeout(ctx, cfg.RunCleanupTimeout)
	defer cancel()
	if err := kubeClient.waitForNamespaceDeletion(cleanupCtx, cfg.RunNamespace); err != nil {
		return err
	}
	log.Printf("ended run %s and removed namespace %s", cfg.RunID, cfg.RunNamespace)
	return nil
}

func registerRun(ctx context.Context, source *workloadapi.X509Source, cfg clientConfig) error {
	brokerClient, err := newSPIFFEHTTPClient(source, cfg.ExecutionBrokerServerID)
	if err != nil {
		return fmt.Errorf("create execution broker client: %w", err)
	}
	body := runRegistrationRequest{
		RunID:          cfg.RunID,
		Namespace:      cfg.RunNamespace,
		ServiceAccount: cfg.RunServiceAccount,
		SPIFFEID:       cfg.RunSPIFFEID,
		ReadScopes:     []string{cfg.SecretScope},
		ExpiresAt:      time.Now().UTC().Add(cfg.RunLeaseTTL),
	}
	request, err := mustJSONRequest(http.MethodPost, strings.TrimRight(cfg.ExecutionBrokerURL, "/")+"/v1/runs/register", body, "")
	if err != nil {
		return err
	}
	request = request.WithContext(ctx)
	response, err := brokerClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		return fmt.Errorf("register run failed with %s", response.Status)
	}
	log.Printf("registered run %s for %s", cfg.RunID, cfg.RunSPIFFEID)
	return nil
}

func syncSecretToFile(ctx context.Context, brokerClient, secretStoreClient *http.Client, cfg clientConfig) error {
	plaintext, err := readSecretPlaintext(ctx, brokerClient, secretStoreClient, cfg)
	if err != nil {
		return err
	}
	return writeAtomically(cfg.OutputPath, plaintext)
}

func readSecretPlaintext(ctx context.Context, brokerClient, secretStoreClient *http.Client, cfg clientConfig) ([]byte, error) {
	token, err := requestRunToken(ctx, brokerClient, cfg.ExecutionBrokerURL, cfg.RunID)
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

func requestRunToken(ctx context.Context, client *http.Client, brokerURL, runID string) (string, error) {
	form := url.Values{}
	if runID != "" {
		form.Set("run_id", runID)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(brokerURL, "/")+"/oauth2/run-token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("build run token request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("do run token request: %w", err)
	}
	defer response.Body.Close()

	var payload struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode run token response: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		if payload.Error == "" {
			payload.Error = response.Status
		}
		return "", fmt.Errorf("run token request failed: %s", payload.Error)
	}
	if payload.AccessToken == "" {
		return "", fmt.Errorf("run token response missing access_token")
	}
	return payload.AccessToken, nil
}

func revokeRun(ctx context.Context, client *http.Client, brokerURL, runID string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, strings.TrimRight(brokerURL, "/")+"/v1/runs/"+url.PathEscape(runID), nil)
	if err != nil {
		return fmt.Errorf("build run revoke request: %w", err)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("do run revoke request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		var payload struct {
			Error string `json:"error"`
		}
		if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
			return fmt.Errorf("run revoke failed with %s", response.Status)
		}
		if payload.Error == "" {
			payload.Error = response.Status
		}
		return fmt.Errorf("run revoke failed: %s", payload.Error)
	}
	return nil
}

func requireSecretPath(cfg clientConfig) error {
	switch {
	case cfg.SecretStoreURL == "":
		return fmt.Errorf("SECRET_STORE_URL is required")
	case cfg.SecretTenant == "":
		return fmt.Errorf("SECRET_TENANT is required")
	case cfg.SecretEnv == "":
		return fmt.Errorf("SECRET_ENVIRONMENT is required")
	case cfg.SecretApp == "":
		return fmt.Errorf("SECRET_APP is required")
	case cfg.SecretName == "":
		return fmt.Errorf("SECRET_NAME is required")
	default:
		return nil
	}
}

func requireSecretScopeInputs(cfg clientConfig) error {
	switch {
	case cfg.SecretTenant == "":
		return fmt.Errorf("SECRET_TENANT is required when SECRET_SCOPE is not set")
	case cfg.SecretEnv == "":
		return fmt.Errorf("SECRET_ENVIRONMENT is required when SECRET_SCOPE is not set")
	case cfg.SecretApp == "":
		return fmt.Errorf("SECRET_APP is required when SECRET_SCOPE is not set")
	default:
		return nil
	}
}

func requireRunIdentity(cfg clientConfig) error {
	switch {
	case cfg.RunID == "":
		return fmt.Errorf("RUN_ID is required")
	case cfg.RunNamespace == "":
		return fmt.Errorf("RUN_NAMESPACE is required")
	case cfg.RunServiceAccount == "":
		return fmt.Errorf("RUN_SERVICE_ACCOUNT is required")
	case cfg.RunSPIFFEID == "":
		return fmt.Errorf("RUN_SPIFFE_ID is required")
	default:
		return nil
	}
}

func defaultReadScope(cfg clientConfig) (string, error) {
	if cfg.SecretScope != "" {
		return cfg.SecretScope, nil
	}
	if err := requireSecretScopeInputs(cfg); err != nil {
		return "", err
	}
	return fmt.Sprintf("secret:read:%s/%s/%s/*", cfg.SecretTenant, cfg.SecretEnv, cfg.SecretApp), nil
}

func defaultWriteScope(cfg clientConfig) (string, error) {
	if cfg.SecretScope != "" {
		return cfg.SecretScope, nil
	}
	if err := requireSecretScopeInputs(cfg); err != nil {
		return "", err
	}
	return fmt.Sprintf("secret:write:%s/%s/%s/*", cfg.SecretTenant, cfg.SecretEnv, cfg.SecretApp), nil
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
