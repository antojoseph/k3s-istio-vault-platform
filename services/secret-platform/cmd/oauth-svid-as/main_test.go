package main

import "testing"

func TestManagementScopesOnlyRejectsReadScope(t *testing.T) {
	t.Parallel()

	if managementScopesOnly([]string{"secret:read:payments/prod/api/*"}) {
		t.Fatal("expected read scope to be rejected for management tokens")
	}
}

func TestFilterManagementScopesRemovesReadScopes(t *testing.T) {
	t.Parallel()

	filtered := filterManagementScopes([]string{
		"secret:read:payments/prod/api/*",
		"secret:write:payments/prod/api/*",
		"secret:delete:payments/prod/api/*",
	})
	if len(filtered) != 2 {
		t.Fatalf("expected 2 scopes after filtering, got %d", len(filtered))
	}
	for _, scope := range filtered {
		if scope == "secret:read:payments/prod/api/*" {
			t.Fatal("expected read scope to be removed")
		}
	}
}
