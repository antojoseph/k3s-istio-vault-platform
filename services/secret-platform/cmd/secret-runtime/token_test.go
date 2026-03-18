package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type jwksState struct {
	mu   sync.RWMutex
	keys map[string]*rsa.PrivateKey
}

func (s *jwksState) handler(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	type jwk struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Use string `json:"use"`
		Alg string `json:"alg"`
		N   string `json:"n"`
		E   string `json:"e"`
	}
	payload := struct {
		Keys []jwk `json:"keys"`
	}{Keys: make([]jwk, 0, len(s.keys))}
	for kid, key := range s.keys {
		payload.Keys = append(payload.Keys, jwk{
			Kty: "RSA",
			Kid: kid,
			Use: "sig",
			Alg: "RS256",
			N:   base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
			E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes()),
		})
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *jwksState) set(keys map[string]*rsa.PrivateKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = keys
}

func TestOAuthVerifierRefreshesOnUnknownKID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	issuer := "https://issuer.example.test"
	audience := "secret-store-api"

	oldKey := mustRSAKey(t)
	oldKid := publicKeyID(&oldKey.PublicKey)
	state := &jwksState{keys: map[string]*rsa.PrivateKey{oldKid: oldKey}}
	server := httptest.NewServer(http.HandlerFunc(state.handler))
	defer server.Close()

	verifier, err := newOAuthVerifier(ctx, server.Client(), server.URL, issuer, audience, time.Hour)
	if err != nil {
		t.Fatalf("new verifier: %v", err)
	}

	newKey := mustRSAKey(t)
	newKid := publicKeyID(&newKey.PublicKey)
	state.set(map[string]*rsa.PrivateKey{newKid: newKey})

	token := mustSignedToken(t, newKey, newKid, issuer, audience)
	claims, preview, authErr := verifier.ValidateToken(ctx, token)
	if authErr != nil {
		t.Fatalf("validate token: %v", authErr)
	}
	if preview.KeyID != newKid {
		t.Fatalf("expected preview key id %q, got %q", newKid, preview.KeyID)
	}
	if claims.Subject != "spiffe://cluster.local/ns/prod-payments/sa/payments-api" {
		t.Fatalf("unexpected subject %q", claims.Subject)
	}
}

func TestOAuthVerifierReturnsStableCodeOnInvalidSignature(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	issuer := "https://issuer.example.test"
	audience := "secret-store-api"

	currentKey := mustRSAKey(t)
	currentKid := publicKeyID(&currentKey.PublicKey)
	state := &jwksState{keys: map[string]*rsa.PrivateKey{currentKid: currentKey}}
	server := httptest.NewServer(http.HandlerFunc(state.handler))
	defer server.Close()

	verifier, err := newOAuthVerifier(ctx, server.Client(), server.URL, issuer, audience, time.Hour)
	if err != nil {
		t.Fatalf("new verifier: %v", err)
	}

	forgedKey := mustRSAKey(t)
	token := mustSignedToken(t, forgedKey, currentKid, issuer, audience)
	_, preview, authErr := verifier.ValidateToken(ctx, token)
	if authErr == nil {
		t.Fatal("expected validation error")
	}
	if authErr.Code != "token_signature_invalid" {
		t.Fatalf("expected token_signature_invalid, got %q", authErr.Code)
	}
	if authErr.KeyID != currentKid {
		t.Fatalf("expected key id %q, got %q", currentKid, authErr.KeyID)
	}
	if preview.KeyID != currentKid {
		t.Fatalf("expected preview key id %q, got %q", currentKid, preview.KeyID)
	}
}

func mustRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	return key
}

func mustSignedToken(t *testing.T, key *rsa.PrivateKey, kid, issuer, audience string) string {
	t.Helper()

	now := time.Now().UTC()
	claims := tokenClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   "spiffe://cluster.local/ns/prod-payments/sa/payments-api",
			Audience:  jwt.ClaimStrings{audience},
			ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute)),
			NotBefore: jwt.NewNumericDate(now.Add(-30 * time.Second)),
			IssuedAt:  jwt.NewNumericDate(now),
			ID:        "token-id",
		},
		Scope: "secret:read:payments/prod/api/*",
		SCP:   []string{"secret:read:payments/prod/api/*"},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = kid
	token.Header["typ"] = "JWT"

	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return signed
}
