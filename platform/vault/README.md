# Vault Bootstrap

This directory contains the day-0 assets needed after the Vault StatefulSet is healthy.

Manual initialization and unseal are acceptable for day-0 bootstrap. They are not the preferred long-term production operating model. For steady-state production, move to auto-unseal with an external KMS or HSM through `vault.sealConfig`.

## Bootstrap Order

1. Wait for the `vault` application in Argo CD to become healthy.
2. Initialize the cluster manually and store the recovery material outside Kubernetes.
3. Unseal the Vault pods manually.
4. Wait for `spire` to become healthy.
5. Run [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh) from an admin workstation with a root or bootstrap token in `VAULT_TOKEN`.

## Manual Initialization

The StatefulSet is deployed with Raft and TLS. Initialize only once against `vault-0`.

This is a bootstrap procedure. Keep the output outside the cluster and outside the repository.

```sh
kubectl -n vault exec vault-0 -- sh -lc '
  export VAULT_ADDR=https://vault-0.vault-internal.vault.svc.cluster.local:8200
  export VAULT_CACERT=/vault/userconfig/tls/ca.crt
  vault operator init
'
```

Unseal each pod with the threshold number of keys. Enter the unseal key interactively when prompted instead of passing it on the command line.

```sh
kubectl -n vault exec -it vault-0 -- sh -lc '
  export VAULT_ADDR=https://vault-0.vault-internal.vault.svc.cluster.local:8200
  export VAULT_CACERT=/vault/userconfig/tls/ca.crt
  vault operator unseal
'
```

Repeat the `vault operator unseal` command until the threshold is met for each pod.

## What The Bootstrap Script Configures

- Exports the SPIRE trust bundle from the `spire-server` pod.
- Enables `transit`.
- Enables `cert` auth and binds the `secret-store-api` and `secret-store-rotator` SPIFFE identities to the `secret-store-transit` policy.
- Creates the sample `payments-prod-api` transit key if it does not already exist.
- Enables two audit devices:
  - `stdout` for cluster log shipping
  - `/vault/audit/audit.log` on the mounted audit volume
- Syncs the Vault server CA certificate into `secret-store` and any namespace labeled `platform.codex.io/secret-consumers=true` as a `vault-ca` `ConfigMap`.

## Transit Pattern

Use `transit` for application-layer envelope encryption when ciphertext lives outside Vault.

1. The Secret Store API requests a fresh datakey from `transit/datakey/plaintext/<key>`.
2. The API encrypts the payload locally with AES-GCM and stores ciphertext, wrapped DEK, nonce, AAD, and key-version metadata in Postgres.
3. The API decrypts by sending the wrapped DEK through `transit/decrypt/<key>`.

## Production Follow-Up

- Replace the bootstrap self-signed CA in [platform/manifests-chart/templates/internal-pki.yaml](/Users/fork/live/platform/manifests-chart/templates/internal-pki.yaml) with your organization PKI before go-live.
- Add a KMS- or HSM-backed `seal` stanza through the `vault.sealConfig` value if you need KEKs rooted outside the cluster and want to replace manual unseal with auto-unseal. The local `k3d` profile now uses a SoftHSM-capable Vault image, but it still leaves `vault.sealConfig` unset because `pkcs11` sealing requires the Vault Enterprise HSM binary.
- Create snapshots of the Raft storage on a schedule and test restores into an isolated cluster.
