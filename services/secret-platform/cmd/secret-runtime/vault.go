package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/antojoseph/k3s-istio-vault-platform/services/secret-platform/internal/dblease"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

type vaultClient struct {
	address    string
	serverName string
	certRole   string
	httpClient *http.Client

	mu         sync.Mutex
	token      string
	tokenValid time.Time
}

func newVaultClient(address, serverName, certRole, caPath string, source *workloadapi.X509Source) (*vaultClient, error) {
	caBytes, err := os.ReadFile(caPath)
	if err != nil {
		return nil, fmt.Errorf("read vault ca: %w", err)
	}
	rootCAs := x509.NewCertPool()
	if !rootCAs.AppendCertsFromPEM(caBytes) {
		return nil, fmt.Errorf("append vault ca from %s", caPath)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsconfig.MTLSWebClientConfig(source, rootCAs)
	transport.TLSClientConfig.MinVersion = tls.VersionTLS13
	transport.TLSClientConfig.ServerName = serverName
	client := &vaultClient{
		address:    strings.TrimRight(address, "/"),
		serverName: serverName,
		certRole:   certRole,
		httpClient: &http.Client{Transport: transport},
	}

	return client, nil
}

func (v *vaultClient) Close() {}

func (v *vaultClient) transitDataKey(ctx context.Context, keyName string) ([]byte, string, int, error) {
	body := map[string]any{"bits": 256}
	var response struct {
		Data struct {
			Plaintext  string `json:"plaintext"`
			Ciphertext string `json:"ciphertext"`
			KeyVersion int    `json:"key_version"`
		} `json:"data"`
	}
	if err := v.doTokenRequest(ctx, http.MethodPost, "/v1/transit/datakey/plaintext/"+keyName, body, &response); err != nil {
		return nil, "", 0, err
	}
	plaintext, err := base64.StdEncoding.DecodeString(response.Data.Plaintext)
	if err != nil {
		return nil, "", 0, fmt.Errorf("decode plaintext datakey: %w", err)
	}
	return plaintext, response.Data.Ciphertext, response.Data.KeyVersion, nil
}

func (v *vaultClient) transitDecrypt(ctx context.Context, keyName, wrappedDEK string) ([]byte, error) {
	body := map[string]any{"ciphertext": wrappedDEK}
	var response struct {
		Data struct {
			Plaintext string `json:"plaintext"`
		} `json:"data"`
	}
	if err := v.doTokenRequest(ctx, http.MethodPost, "/v1/transit/decrypt/"+keyName, body, &response); err != nil {
		return nil, err
	}
	plaintext, err := base64.StdEncoding.DecodeString(response.Data.Plaintext)
	if err != nil {
		return nil, fmt.Errorf("decode decrypted datakey: %w", err)
	}
	return plaintext, nil
}

func (v *vaultClient) transitKeyVersion(ctx context.Context, keyName string) (int, error) {
	var response struct {
		Data struct {
			LatestVersion int `json:"latest_version"`
		} `json:"data"`
	}
	if err := v.doTokenRequest(ctx, http.MethodGet, "/v1/transit/keys/"+keyName, nil, &response); err != nil {
		return 0, err
	}
	return response.Data.LatestVersion, nil
}

func (v *vaultClient) transitRotateKey(ctx context.Context, keyName string) error {
	return v.doTokenRequest(ctx, http.MethodPost, "/v1/transit/keys/"+keyName+"/rotate", nil, nil)
}

func (v *vaultClient) databaseCredentials(ctx context.Context, role string) (dblease.Credentials, error) {
	var response struct {
		LeaseDuration int `json:"lease_duration"`
		Data          struct {
			Username string `json:"username"`
			Password string `json:"password"`
		} `json:"data"`
	}
	if err := v.doTokenRequest(ctx, http.MethodGet, "/v1/database/creds/"+role, nil, &response); err != nil {
		return dblease.Credentials{}, err
	}
	return dblease.Credentials{
		Username:   response.Data.Username,
		Password:   response.Data.Password,
		ValidUntil: time.Now().UTC().Add(time.Duration(response.LeaseDuration) * time.Second),
	}, nil
}

func (v *vaultClient) ensureDatabaseSecretsEngine(ctx context.Context) error {
	body := map[string]any{"type": "database"}
	err := v.doTokenRequest(ctx, http.MethodPost, "/v1/sys/mounts/database", body, nil)
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), "path is already in use") {
		return nil
	}
	return err
}

func (v *vaultClient) databaseWriteConfig(ctx context.Context, name string, body map[string]any) error {
	return v.doTokenRequest(ctx, http.MethodPost, "/v1/database/config/"+name, body, nil)
}

func (v *vaultClient) databaseWriteRole(ctx context.Context, name string, body map[string]any) error {
	return v.doTokenRequest(ctx, http.MethodPost, "/v1/database/roles/"+name, body, nil)
}

func (v *vaultClient) doTokenRequest(ctx context.Context, method, path string, body, out any) error {
	token, err := v.login(ctx)
	if err != nil {
		return err
	}
	return v.doRequest(ctx, method, path, body, token, out)
}

func (v *vaultClient) login(ctx context.Context) (string, error) {
	v.mu.Lock()
	if v.token != "" && time.Now().Before(v.tokenValid.Add(-30*time.Second)) {
		token := v.token
		v.mu.Unlock()
		return token, nil
	}
	v.mu.Unlock()

	var response struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	if err := v.doRequest(ctx, http.MethodPost, "/v1/auth/cert/login", map[string]any{"name": v.certRole}, "", &response); err != nil {
		return "", fmt.Errorf("vault cert login: %w", err)
	}

	v.mu.Lock()
	v.token = response.Auth.ClientToken
	v.tokenValid = time.Now().Add(time.Duration(response.Auth.LeaseDuration) * time.Second)
	token := v.token
	v.mu.Unlock()
	return token, nil
}

func (v *vaultClient) doRequest(ctx context.Context, method, path string, body any, token string, out any) error {
	request, err := mustJSONRequest(method, v.address+path, body, token)
	if err != nil {
		return err
	}
	request = request.WithContext(ctx)
	response, err := v.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("do vault request: %w", err)
	}
	defer response.Body.Close()

	if response.StatusCode >= 300 {
		var payload struct {
			Errors []string `json:"errors"`
		}
		_ = json.NewDecoder(response.Body).Decode(&payload)
		return fmt.Errorf("vault request failed: %s", strings.Join(payload.Errors, "; "))
	}

	if out == nil {
		return nil
	}
	if err := json.NewDecoder(response.Body).Decode(out); err != nil {
		return fmt.Errorf("decode vault response: %w", err)
	}
	return nil
}
