package main

import (
	"crypto/x509"
	"testing"
)

func TestAuthorizeTokenClaimsRejectsDeleteWithRotateOnlyScope(t *testing.T) {
	t.Parallel()

	peerCert := &x509.Certificate{Raw: []byte("peer-cert")}
	spiffeID := "spiffe://cluster.local/ns/secret-store/sa/secret-admin"
	claims := &tokenClaims{
		Scope:    "secret:rotate:payments/prod/api/*",
		SCP:      []string{"secret:rotate:payments/prod/api/*"},
		TokenUse: "management",
	}
	claims.Subject = spiffeID
	claims.CNF.X5TS256 = certThumbprint(peerCert)

	authErr := authorizeTokenClaims(peerCert, spiffeID, claims, "kid", "management", "delete", "payments", "prod", "api", "env")
	if authErr == nil || authErr.Code != "token_scope_mismatch" {
		t.Fatalf("expected token_scope_mismatch, got %#v", authErr)
	}
}

func TestAuthorizeTokenClaimsRejectsTokenUseMismatch(t *testing.T) {
	t.Parallel()

	peerCert := &x509.Certificate{Raw: []byte("peer-cert")}
	spiffeID := "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo"
	claims := &tokenClaims{
		Scope:    "secret:read:payments/prod/api/*",
		SCP:      []string{"secret:read:payments/prod/api/*"},
		TokenUse: "management",
		RunID:    "payments-demo",
	}
	claims.Subject = spiffeID
	claims.CNF.X5TS256 = certThumbprint(peerCert)

	authErr := authorizeTokenClaims(peerCert, spiffeID, claims, "kid", "run_read", "read", "payments", "prod", "api", "env")
	if authErr == nil || authErr.Code != "token_use_mismatch" {
		t.Fatalf("expected token_use_mismatch, got %#v", authErr)
	}
}

func TestAuthorizeTokenClaimsRejectsSubjectMismatch(t *testing.T) {
	t.Parallel()

	peerCert := &x509.Certificate{Raw: []byte("peer-cert")}
	claims := &tokenClaims{
		Scope:    "secret:read:payments/prod/api/*",
		SCP:      []string{"secret:read:payments/prod/api/*"},
		TokenUse: "run_read",
		RunID:    "payments-demo",
	}
	claims.Subject = "spiffe://cluster.local/ns/run-payments-demo/sa/other"
	claims.CNF.X5TS256 = certThumbprint(peerCert)

	authErr := authorizeTokenClaims(peerCert, "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo", claims, "kid", "run_read", "read", "payments", "prod", "api", "env")
	if authErr == nil || authErr.Code != "token_subject_mismatch" {
		t.Fatalf("expected token_subject_mismatch, got %#v", authErr)
	}
}

func TestAuthorizeTokenClaimsRejectsCertificateBindingMismatch(t *testing.T) {
	t.Parallel()

	peerCert := &x509.Certificate{Raw: []byte("peer-cert")}
	spiffeID := "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo"
	claims := &tokenClaims{
		Scope:    "secret:read:payments/prod/api/*",
		SCP:      []string{"secret:read:payments/prod/api/*"},
		TokenUse: "run_read",
		RunID:    "payments-demo",
	}
	claims.Subject = spiffeID
	claims.CNF.X5TS256 = "wrong-thumbprint"

	authErr := authorizeTokenClaims(peerCert, spiffeID, claims, "kid", "run_read", "read", "payments", "prod", "api", "env")
	if authErr == nil || authErr.Code != "token_certificate_binding_mismatch" {
		t.Fatalf("expected token_certificate_binding_mismatch, got %#v", authErr)
	}
}

func TestAuthorizeTokenClaimsRejectsReadWithoutRunID(t *testing.T) {
	t.Parallel()

	peerCert := &x509.Certificate{Raw: []byte("peer-cert")}
	spiffeID := "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo"
	claims := &tokenClaims{
		Scope:    "secret:read:payments/prod/api/*",
		SCP:      []string{"secret:read:payments/prod/api/*"},
		TokenUse: "run_read",
	}
	claims.Subject = spiffeID
	claims.CNF.X5TS256 = certThumbprint(peerCert)

	authErr := authorizeTokenClaims(peerCert, spiffeID, claims, "kid", "run_read", "read", "payments", "prod", "api", "env")
	if authErr == nil || authErr.Code != "token_missing_run_id" {
		t.Fatalf("expected token_missing_run_id, got %#v", authErr)
	}
}
