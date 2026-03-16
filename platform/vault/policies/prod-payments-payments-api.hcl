path "kv-prod/data/payments/api/app" {
  capabilities = ["read"]
}

path "kv-prod/metadata/payments/api/*" {
  capabilities = ["list", "read"]
}

path "auth/token/lookup-self" {
  capabilities = ["read"]
}

