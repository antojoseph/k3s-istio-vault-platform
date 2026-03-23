package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
)

func TestHandleRegisterRunAcceptsAuthorizedController(t *testing.T) {
	t.Parallel()

	store := &fakeExecutionBrokerStore{}
	broker := newTestExecutionBroker(t, store)
	body, err := json.Marshal(runRegistrationRequest{
		RunID:          "payments-demo",
		Namespace:      "run-payments-demo",
		ServiceAccount: "run-payments-demo",
		SPIFFEID:       "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo",
		ReadScopes:     []string{"secret:read:payments/prod/api/*"},
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "https://broker.example/v1/runs/register", bytes.NewReader(body))
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{testCertificate(t, "spiffe://cluster.local/ns/secret-store/sa/secret-workflow-controller", "controller-cert")}}

	recorder := httptest.NewRecorder()
	broker.handleRegisterRun(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	if len(store.inserted) != 1 {
		t.Fatalf("expected one inserted registration, got %d", len(store.inserted))
	}
	if store.inserted[0].RunID != "payments-demo" {
		t.Fatalf("unexpected run id %q", store.inserted[0].RunID)
	}
}

func TestHandleRegisterRunRejectsUnauthorizedController(t *testing.T) {
	t.Parallel()

	broker := newTestExecutionBroker(t, &fakeExecutionBrokerStore{})
	body, err := json.Marshal(runRegistrationRequest{
		RunID:          "payments-demo",
		Namespace:      "run-payments-demo",
		ServiceAccount: "run-payments-demo",
		SPIFFEID:       "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo",
		ReadScopes:     []string{"secret:read:payments/prod/api/*"},
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "https://broker.example/v1/runs/register", bytes.NewReader(body))
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{testCertificate(t, "spiffe://cluster.local/ns/secret-store/sa/not-controller", "bad-controller-cert")}}

	recorder := httptest.NewRecorder()
	broker.handleRegisterRun(recorder, request)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", recorder.Code)
	}
}

func TestHandleRegisterRunRejectsInvalidSPIFFEID(t *testing.T) {
	t.Parallel()

	broker := newTestExecutionBroker(t, &fakeExecutionBrokerStore{})
	body, err := json.Marshal(runRegistrationRequest{
		RunID:          "payments-demo",
		Namespace:      "run-payments-demo",
		ServiceAccount: "run-payments-demo",
		SPIFFEID:       "spiffe://cluster.local/ns/run-payments-demo/sa/other",
		ReadScopes:     []string{"secret:read:payments/prod/api/*"},
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "https://broker.example/v1/runs/register", bytes.NewReader(body))
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{testCertificate(t, "spiffe://cluster.local/ns/secret-store/sa/secret-workflow-controller", "controller-cert")}}

	recorder := httptest.NewRecorder()
	broker.handleRegisterRun(recorder, request)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", recorder.Code)
	}
}

func TestHandleRegisterRunRejectsDuplicateRun(t *testing.T) {
	t.Parallel()

	store := &fakeExecutionBrokerStore{insertErr: errDuplicateRun}
	broker := newTestExecutionBroker(t, store)
	body, err := json.Marshal(runRegistrationRequest{
		RunID:          "payments-demo",
		Namespace:      "run-payments-demo",
		ServiceAccount: "run-payments-demo",
		SPIFFEID:       "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo",
		ReadScopes:     []string{"secret:read:payments/prod/api/*"},
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "https://broker.example/v1/runs/register", bytes.NewReader(body))
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{testCertificate(t, "spiffe://cluster.local/ns/secret-store/sa/secret-workflow-controller", "controller-cert")}}

	recorder := httptest.NewRecorder()
	broker.handleRegisterRun(recorder, request)

	if recorder.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d", recorder.Code)
	}
}

func TestHandleRunTokenRejectsMissingRegistration(t *testing.T) {
	t.Parallel()

	store := &fakeExecutionBrokerStore{loadErr: pgx.ErrNoRows}
	broker := newTestExecutionBroker(t, store)
	request := httptest.NewRequest(http.MethodPost, "https://broker.example/oauth2/run-token", strings.NewReader("run_id=payments-demo"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{testCertificate(t, "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo", "run-cert")}}

	recorder := httptest.NewRecorder()
	broker.handleRunToken(recorder, request)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", recorder.Code)
	}
}

func TestHandleRunTokenRejectsExpiredRegistration(t *testing.T) {
	t.Parallel()

	store := &fakeExecutionBrokerStore{
		loadRecord: runRegistrationRecord{
			RunID:      "payments-demo",
			SPIFFEID:   "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo",
			ReadScopes: []string{"secret:read:payments/prod/api/*"},
			ExpiresAt:  time.Now().UTC().Add(-time.Minute),
		},
	}
	broker := newTestExecutionBroker(t, store)
	request := httptest.NewRequest(http.MethodPost, "https://broker.example/oauth2/run-token", strings.NewReader("run_id=payments-demo"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{testCertificate(t, "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo", "run-cert")}}

	recorder := httptest.NewRecorder()
	broker.handleRunToken(recorder, request)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", recorder.Code)
	}
}

func TestHandleRunTokenIssuesBoundToken(t *testing.T) {
	t.Parallel()

	runSPIFFEID := "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo"
	runCert := testCertificate(t, runSPIFFEID, "run-cert")
	store := &fakeExecutionBrokerStore{
		loadRecord: runRegistrationRecord{
			RunID:      "payments-demo",
			SPIFFEID:   runSPIFFEID,
			ReadScopes: []string{"secret:read:payments/prod/api/*"},
			ExpiresAt:  time.Now().UTC().Add(time.Hour),
		},
	}
	broker := newTestExecutionBroker(t, store)
	request := httptest.NewRequest(http.MethodPost, "https://broker.example/oauth2/run-token", strings.NewReader("run_id=payments-demo"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{runCert}}

	recorder := httptest.NewRecorder()
	broker.handleRunToken(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	parsed, err := jwt.ParseWithClaims(payload.AccessToken, &tokenClaims{}, func(token *jwt.Token) (any, error) {
		return broker.publicKey, nil
	})
	if err != nil {
		t.Fatalf("parse token: %v", err)
	}
	claims, ok := parsed.Claims.(*tokenClaims)
	if !ok || !parsed.Valid {
		t.Fatalf("expected valid token claims, got %#v", parsed.Claims)
	}
	if claims.Subject != runSPIFFEID {
		t.Fatalf("unexpected subject %q", claims.Subject)
	}
	if claims.TokenUse != "run_read" {
		t.Fatalf("unexpected token use %q", claims.TokenUse)
	}
	if claims.RunID != "payments-demo" {
		t.Fatalf("unexpected run id %q", claims.RunID)
	}
	if claims.CNF.X5TS256 != certThumbprint(runCert) {
		t.Fatalf("unexpected certificate binding %q", claims.CNF.X5TS256)
	}
}

func TestHandleRevokeRunIsIdempotent(t *testing.T) {
	t.Parallel()

	store := &fakeExecutionBrokerStore{}
	broker := newTestExecutionBroker(t, store)
	controllerCert := testCertificate(t, "spiffe://cluster.local/ns/secret-store/sa/secret-workflow-controller", "controller-cert")

	for i := 0; i < 2; i++ {
		request := httptest.NewRequest(http.MethodDelete, "https://broker.example/v1/runs/payments-demo", nil)
		request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{controllerCert}}

		recorder := httptest.NewRecorder()
		broker.handleRevokeRun(recorder, request)
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("expected 204 on attempt %d, got %d", i+1, recorder.Code)
		}
	}
	if len(store.revoked) != 2 {
		t.Fatalf("expected two revoke calls, got %d", len(store.revoked))
	}
}

type fakeExecutionBrokerStore struct {
	inserted   []runRegistrationRequest
	insertErr  error
	loadRecord runRegistrationRecord
	loadErr    error
	revoked    []string
	revokeErr  error
}

func (s *fakeExecutionBrokerStore) insertRegistration(_ context.Context, request runRegistrationRequest, _ string) error {
	s.inserted = append(s.inserted, request)
	return s.insertErr
}

func (s *fakeExecutionBrokerStore) loadRegistration(_ context.Context, _, _ string) (runRegistrationRecord, error) {
	if s.loadErr != nil {
		return runRegistrationRecord{}, s.loadErr
	}
	return s.loadRecord, nil
}

func (s *fakeExecutionBrokerStore) revokeRegistration(_ context.Context, runID string) error {
	s.revoked = append(s.revoked, runID)
	return s.revokeErr
}

func (s *fakeExecutionBrokerStore) writeAudit(context.Context, string, string, string, string, string, string) {
}

func newTestExecutionBroker(t *testing.T, store executionBrokerStore) *executionBroker {
	t.Helper()

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return &executionBroker{
		cfg: executionBrokerConfig{
			TrustDomain:           "cluster.local",
			Issuer:                "https://broker.example",
			Audience:              "secret-store-api",
			TokenTTL:              5 * time.Minute,
			MaxRunRegistrationTTL: 2 * time.Hour,
		},
		store:         store,
		privateKey:    privateKey,
		publicKey:     &privateKey.PublicKey,
		kid:           publicKeyID(&privateKey.PublicKey),
		controllerIDs: map[string]struct{}{"spiffe://cluster.local/ns/secret-store/sa/secret-workflow-controller": {}},
	}
}

func testCertificate(t *testing.T, spiffeID, raw string) *x509.Certificate {
	t.Helper()

	uri, err := url.Parse(spiffeID)
	if err != nil {
		t.Fatalf("parse spiffe id: %v", err)
	}
	return &x509.Certificate{
		URIs: []*url.URL{uri},
		Raw:  []byte(raw),
	}
}
