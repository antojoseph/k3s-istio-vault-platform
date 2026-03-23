package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDeleteNamespaceTreatsNotFoundAsSuccess(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Fatalf("unexpected method %s", r.Method)
		}
		if r.URL.Path != "/api/v1/namespaces/run-payments-demo" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := &kubernetesAPIClient{
		baseURL: server.URL,
		token:   "token",
		client:  server.Client(),
	}
	if err := client.deleteNamespace(context.Background(), "run-payments-demo"); err != nil {
		t.Fatalf("deleteNamespace returned error: %v", err)
	}
}

func TestWaitForNamespaceDeletionReturnsWhenNamespaceDisappears(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		requests int
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Fatalf("unexpected method %s", r.Method)
		}
		if r.URL.Path != "/api/v1/namespaces/run-payments-demo" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		mu.Lock()
		requests++
		current := requests
		mu.Unlock()

		if current < 3 {
			writeNamespaceJSON(t, w, "run-payments-demo")
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := &kubernetesAPIClient{
		baseURL: server.URL,
		token:   "token",
		client:  server.Client(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := client.waitForNamespaceDeletion(ctx, "run-payments-demo"); err != nil {
		t.Fatalf("waitForNamespaceDeletion returned error: %v", err)
	}
}

func TestWaitForNamespaceDeletionTimesOut(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Fatalf("unexpected method %s", r.Method)
		}
		if r.URL.Path != "/api/v1/namespaces/run-payments-demo" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		writeNamespaceJSON(t, w, "run-payments-demo")
	}))
	defer server.Close()

	client := &kubernetesAPIClient{
		baseURL: server.URL,
		token:   "token",
		client:  server.Client(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	err := client.waitForNamespaceDeletion(ctx, "run-payments-demo")
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "wait for namespace deletion run-payments-demo") {
		t.Fatalf("expected namespace timeout error, got %v", err)
	}
}

func writeNamespaceJSON(t *testing.T, w http.ResponseWriter, name string) {
	t.Helper()

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(kubeNamespace{
		APIVersion: "v1",
		Kind:       "Namespace",
		Metadata: kubeObjectMeta{
			Name:   name,
			Labels: expectedRunNamespaceLabels(),
		},
	}); err != nil {
		t.Fatalf("encode namespace: %v", err)
	}
}
