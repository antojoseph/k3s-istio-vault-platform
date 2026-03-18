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

	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/svid/jwtsvid"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
)

type vaultClient struct {
	address     string
	certRole    string
	jwtRole     string
	jwtAudience string
	httpClient  *http.Client
	jwtSource   *workloadapi.JWTSource

	mu         sync.Mutex
	token      string
	tokenValid time.Time
}

func newVaultClient(ctx context.Context, address, certRole, jwtRole, jwtAudience, caPath string, source *workloadapi.X509Source) (*vaultClient, error) {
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
	client := &vaultClient{
		address:     strings.TrimRight(address, "/"),
		certRole:    certRole,
		jwtRole:     jwtRole,
		jwtAudience: jwtAudience,
		httpClient:  &http.Client{Transport: transport},
	}

	if strings.TrimSpace(jwtRole) != "" {
		jwtSource, err := workloadapi.NewJWTSource(ctx)
		if err != nil {
			return nil, fmt.Errorf("create jwt source: %w", err)
		}
		client.jwtSource = jwtSource
	}

	return client, nil
}

func (v *vaultClient) Close() {
	if v.jwtSource != nil {
		v.jwtSource.Close()
	}
}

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

	if v.jwtSource != nil {
		token, err := v.loginWithJWT(ctx)
		if err != nil {
			return "", err
		}
		return token, nil
	}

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

func (v *vaultClient) loginWithJWT(ctx context.Context) (string, error) {
	jwtSVID, err := v.jwtSource.FetchJWTSVID(ctx, jwtsvid.Params{Audience: v.jwtAudience})
	if err != nil {
		return "", fmt.Errorf("fetch vault jwt svid: %w", err)
	}

	var response struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	if err := v.doRequest(ctx, http.MethodPost, "/v1/auth/jwt/login", map[string]any{
		"role": v.jwtRole,
		"jwt":  jwtSVID.Marshal(),
	}, "", &response); err != nil {
		return "", fmt.Errorf("vault jwt login: %w", err)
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
