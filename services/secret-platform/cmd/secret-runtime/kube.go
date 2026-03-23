package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type kubernetesAPIClient struct {
	baseURL string
	token   string
	client  *http.Client
}

type kubeObjectMeta struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels,omitempty"`
}

type kubeNamespace struct {
	APIVersion string         `json:"apiVersion"`
	Kind       string         `json:"kind"`
	Metadata   kubeObjectMeta `json:"metadata"`
}

type kubeServiceAccount struct {
	APIVersion                   string         `json:"apiVersion"`
	Kind                         string         `json:"kind"`
	Metadata                     kubeObjectMeta `json:"metadata"`
	AutomountServiceAccountToken *bool          `json:"automountServiceAccountToken,omitempty"`
}

func newKubernetesAPIClient() (*kubernetesAPIClient, error) {
	baseURL := strings.TrimSpace(os.Getenv("KUBERNETES_API_URL"))
	if baseURL == "" {
		host := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST"))
		if host == "" {
			return nil, fmt.Errorf("missing KUBERNETES_SERVICE_HOST or KUBERNETES_API_URL")
		}
		port := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS"))
		if port == "" {
			port = strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_PORT"))
		}
		if port == "" {
			port = "443"
		}
		baseURL = "https://" + host + ":" + port
	}

	tokenPath := getEnv("KUBERNETES_TOKEN_FILE", "/var/run/secrets/kubernetes.io/serviceaccount/token")
	tokenBytes, err := os.ReadFile(tokenPath)
	if err != nil {
		return nil, fmt.Errorf("read kubernetes token: %w", err)
	}
	token := strings.TrimSpace(string(tokenBytes))
	if token == "" {
		return nil, fmt.Errorf("kubernetes token is empty")
	}

	caPath := getEnv("KUBERNETES_CA_FILE", "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
	caBytes, err := os.ReadFile(caPath)
	if err != nil {
		return nil, fmt.Errorf("read kubernetes ca: %w", err)
	}
	certPool := x509.NewCertPool()
	if !certPool.AppendCertsFromPEM(caBytes) {
		return nil, fmt.Errorf("append kubernetes ca cert")
	}

	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    certPool,
		},
	}
	return &kubernetesAPIClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		client: &http.Client{
			Timeout:   15 * time.Second,
			Transport: transport,
		},
	}, nil
}

func (c *kubernetesAPIClient) ensureRunNamespace(ctx context.Context, name string) error {
	namespace, status, err := c.getNamespace(ctx, name)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		for key, value := range expectedRunNamespaceLabels() {
			if namespace.Metadata.Labels[key] != value {
				return fmt.Errorf("namespace %s missing expected label %s=%s", name, key, value)
			}
		}
		return nil
	case http.StatusNotFound:
		payload := kubeNamespace{
			APIVersion: "v1",
			Kind:       "Namespace",
			Metadata: kubeObjectMeta{
				Name:   name,
				Labels: expectedRunNamespaceLabels(),
			},
		}
		response, err := c.doJSON(ctx, http.MethodPost, "/api/v1/namespaces", payload)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusCreated || response.StatusCode == http.StatusConflict {
			return nil
		}
		return unexpectedKubernetesStatus(response, "create namespace")
	default:
		return fmt.Errorf("get namespace %s returned %d", name, status)
	}
}

func (c *kubernetesAPIClient) ensureRunServiceAccount(ctx context.Context, namespace, name string) error {
	status, err := c.getServiceAccount(ctx, namespace, name)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		automount := false
		payload := kubeServiceAccount{
			APIVersion: "v1",
			Kind:       "ServiceAccount",
			Metadata: kubeObjectMeta{
				Name: name,
			},
			AutomountServiceAccountToken: &automount,
		}
		response, err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/namespaces/%s/serviceaccounts", namespace), payload)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusCreated || response.StatusCode == http.StatusConflict {
			return nil
		}
		return unexpectedKubernetesStatus(response, "create service account")
	default:
		return fmt.Errorf("get service account %s/%s returned %d", namespace, name, status)
	}
}

func (c *kubernetesAPIClient) deleteNamespace(ctx context.Context, name string) error {
	response, err := c.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/namespaces/%s", name), nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK, http.StatusAccepted, http.StatusNotFound:
		return nil
	default:
		return unexpectedKubernetesStatus(response, "delete namespace")
	}
}

func (c *kubernetesAPIClient) waitForNamespaceDeletion(ctx context.Context, name string) error {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		_, status, err := c.getNamespace(ctx, name)
		if err != nil {
			return err
		}
		if status == http.StatusNotFound {
			return nil
		}
		if status != http.StatusOK {
			return fmt.Errorf("get namespace %s returned %d", name, status)
		}

		select {
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				return fmt.Errorf("wait for namespace deletion %s: %w", name, ctx.Err())
			}
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *kubernetesAPIClient) getNamespace(ctx context.Context, name string) (kubeNamespace, int, error) {
	response, err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/namespaces/%s", name), nil)
	if err != nil {
		return kubeNamespace{}, 0, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return kubeNamespace{}, response.StatusCode, nil
	}
	if response.StatusCode != http.StatusOK {
		return kubeNamespace{}, response.StatusCode, unexpectedKubernetesStatus(response, "get namespace")
	}
	var payload kubeNamespace
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return kubeNamespace{}, 0, fmt.Errorf("decode namespace: %w", err)
	}
	return payload, response.StatusCode, nil
}

func (c *kubernetesAPIClient) getServiceAccount(ctx context.Context, namespace, name string) (int, error) {
	response, err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/namespaces/%s/serviceaccounts/%s", namespace, name), nil)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK, http.StatusNotFound:
		return response.StatusCode, nil
	default:
		return response.StatusCode, unexpectedKubernetesStatus(response, "get service account")
	}
}

func (c *kubernetesAPIClient) doJSON(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal kubernetes request: %w", err)
		}
		payload = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return nil, fmt.Errorf("build kubernetes request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("do kubernetes request: %w", err)
	}
	return response, nil
}

func expectedRunNamespaceLabels() map[string]string {
	return map[string]string{
		"istio-injection":                    "enabled",
		"platform.codex.io/secret-consumers": "true",
	}
}

func unexpectedKubernetesStatus(response *http.Response, action string) error {
	body, _ := io.ReadAll(response.Body)
	message := strings.TrimSpace(string(body))
	if message == "" {
		message = response.Status
	}
	return fmt.Errorf("%s: %s", action, message)
}
