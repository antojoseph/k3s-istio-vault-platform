path "auth/token/lookup-self" {
  capabilities = ["read"]
}

path "transit/datakey/plaintext/__TRANSIT_KEY_NAME__" {
  capabilities = ["update"]
}

path "transit/decrypt/__TRANSIT_KEY_NAME__" {
  capabilities = ["update"]
}

path "transit/keys/__TRANSIT_KEY_NAME__" {
  capabilities = ["read"]
}

path "transit/keys/__TRANSIT_KEY_NAME__/rotate" {
  capabilities = ["update"]
}

path "database/creds/secret-store-rotator-db" {
  capabilities = ["read"]
}
