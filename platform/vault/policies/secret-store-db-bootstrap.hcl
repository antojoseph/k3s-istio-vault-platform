path "auth/token/lookup-self" {
  capabilities = ["read"]
}

path "sys/mounts/database" {
  capabilities = ["create", "read", "update"]
}

path "database/config/secret-store-postgres" {
  capabilities = ["create", "read", "update"]
}

path "database/roles/secret-store-api-db" {
  capabilities = ["create", "read", "update"]
}

path "database/roles/execution-broker-db" {
  capabilities = ["create", "read", "update"]
}

path "database/roles/secret-store-rotator-db" {
  capabilities = ["create", "read", "update"]
}
