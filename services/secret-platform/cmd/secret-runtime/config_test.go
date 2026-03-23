package main

import "testing"

func TestLoadClientConfigAllowsControllerModesWithoutSecretStoreURL(t *testing.T) {
	t.Setenv("RUN_ID", "payments-demo")
	t.Setenv("RUN_NAMESPACE", "run-payments-demo")
	t.Setenv("RUN_SERVICE_ACCOUNT", "run-payments-demo")
	t.Setenv("SECRET_TENANT", "payments")
	t.Setenv("SECRET_ENVIRONMENT", "prod")
	t.Setenv("SECRET_APP", "api")
	t.Setenv("EXECUTION_BROKER_URL", "https://execution-broker.secret-store.svc.cluster.local:8443")
	t.Setenv("SECRET_STORE_URL", "")

	cfg, err := loadClientConfig()
	if err != nil {
		t.Fatalf("loadClientConfig returned error: %v", err)
	}
	if cfg.SecretStoreURL != "" {
		t.Fatalf("expected empty SecretStoreURL, got %q", cfg.SecretStoreURL)
	}
	if cfg.RunSPIFFEID != "spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo" {
		t.Fatalf("unexpected run spiffe id: %q", cfg.RunSPIFFEID)
	}
	if _, err := defaultReadScope(cfg); err != nil {
		t.Fatalf("defaultReadScope returned error: %v", err)
	}
}

func TestRequireSecretPathStillRejectsMissingSecretStoreURL(t *testing.T) {
	cfg := clientConfig{
		SecretTenant: "payments",
		SecretEnv:    "prod",
		SecretApp:    "api",
		SecretName:   "username",
	}
	if err := requireSecretPath(cfg); err == nil {
		t.Fatal("expected missing SECRET_STORE_URL to be rejected")
	}
}
