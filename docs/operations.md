# Operations Notes

## Day-0 Tasks

- Copy `bootstrap/cluster.env.example` to `bootstrap/cluster.env` for host installs, or `bootstrap/k3d.env.example` to `bootstrap/k3d.env` for Docker installs.
- Label worker nodes for ingress and Vault placement if you use the host profile.
- Replace `payments.internal.example.com` in the sample workload before exposing it.
- Treat manual Vault init and unseal as a bootstrap procedure, not the final production operating model.

## Bootstrap Order

1. Install the base `k3s` cluster.
2. Bootstrap `Cilium`.
3. Bootstrap `Argo CD`.
4. Wait for `spire-crds`, `spire`, `vault`, and `secret-store` to become healthy.
5. Initialize and unseal Vault.
6. Run [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh) with `VAULT_TOKEN` set.
7. Confirm that the `secret-store-db-bootstrap` and `secret-store-seed` jobs have completed successfully.
8. Apply the example workload and verify ingress.

## Vault Bootstrap Guidance

- Manual `init` and `unseal` are acceptable for day-0 bootstrap in this repo.
- Keep the init output and unseal shares outside Kubernetes and outside Git.
- Do not pass unseal keys on the shell command line when operating on shared systems; use interactive `vault operator unseal`.
- For steady-state production operations, prefer external KMS/HSM-backed auto-unseal over repeated manual unseal handling.

## What Vault Bootstrap Does

The Vault bootstrap script now configures:

- `transit`
- `cert` auth for the `secret-store-api`, `secret-store-rotator`, `execution-broker`, and `secret-store-db-bootstrap` SPIFFE identities
- the `payments-prod-api` transit key used by the sample secret path
- the Vault policies used by the API, rotator, execution broker, and DB bootstrap job
- dual Vault audit devices
- a `vault-ca` `ConfigMap` in `secret-store` and any namespace labeled `platform.codex.io/secret-consumers=true`

## Docker Profile

- `bootstrap/k3d-up.sh` generates one immutable local image tag per run before creating the cluster.
- After the images are built and imported, the script records the exact refs in `bootstrap/.k3d/<cluster>/local-images.env`.
- Re-run `bootstrap/build-local-images.sh` if you change the Go services and want to refresh the local images. If you do, use a new immutable tag or let the script generate one.
- The Docker profile does not enable a PKCS#11 seal because Vault OSS cannot use the Enterprise HSM binary path required for `pkcs11`.

## Secret Store Runtime

- `oauth-svid-as` and `execution-broker` mount separate signing keys.
- `secret-store-api` fetches the issuer JWKS over pinned SPIFFE mTLS at startup instead of mounting a public verifier key.
- `secret-store-api`, `execution-broker`, and `secret-store-rotator` fetch dynamic Postgres credentials from Vault instead of mounting static `PGUSER` and `PGPASSWORD` values.
- `secret-store-db-bootstrap` is the only non-Postgres workload that mounts `postgres-auth`, and it uses that secret only to configure the schema and Vault database roles.
- The Secret Store signing keys and bootstrap DB credential are generated on first install if the target secrets do not already exist.

## Restore Guidance

- Restore Kubernetes first from the control-plane snapshot path used by your `k3s` backup workflow.
- Restore Vault from a Raft snapshot into an isolated cluster before attempting an in-place recovery.
- Restore Postgres from a database backup or volume snapshot before reconciling the Secret Store API.
- Re-run the `secret-store-db-bootstrap` hook or re-sync Argo CD if the database schema or Vault DB roles need to be recreated after restore.
- Reconcile Argo CD last so that the cluster state returns to the declared Git state.
