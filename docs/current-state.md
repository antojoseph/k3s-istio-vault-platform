# Current State

This document records what is implemented in the repository today, what was changed during the recent hardening and local `k3d` work, what has been validated, and what is still intentionally manual or incomplete.

Use this together with:

- [README.md](/Users/fork/live/README.md) for end-to-end bootstrap steps
- [architecture.md](/Users/fork/live/docs/architecture.md) for the runtime model
- [operations.md](/Users/fork/live/docs/operations.md) for day-0 and recovery guidance
- [k3d.md](/Users/fork/live/docs/k3d.md) for the Docker profile

## Platform Delivered

The repo now contains a working secret platform with these major parts:

- `k3s` host bootstrap scripts and a Docker-native `k3d` profile
- `Argo CD` app-of-apps bootstrap and reconciliation
- `Cilium` networking
- `Istio` for ingress and general mesh policy
- `SPIRE` for SPIFFE X.509 workload identity
- `Vault` with Raft storage, Transit, cert auth, and audit devices
- `secret-store-api` as the consumer-facing secret service
- `oauth-svid-as` as the management-token issuer
- `execution-broker` as the run-read token issuer
- `Postgres` as the durable ciphertext and metadata store
- `secret-store-rotator` for key rotation and secret re-encryption
- Vault database secrets engine roles for dynamic Postgres credentials
- an example `payments-api` workload that retrieves secrets without using Kubernetes `Secret` objects

## Security Model Implemented

The current runtime path is:

1. a trusted controller creates a per-run namespace and per-run service account
2. the workload gets a SPIFFE X.509 SVID from SPIRE that is unique to that run identity
3. the controller registers that exact run SPIFFE ID with `execution-broker`
4. the workload calls `execution-broker` over direct mTLS with a pinned expected SPIFFE ID
5. `execution-broker` issues a short-lived cert-bound run-read JWT
6. the workload calls `secret-store-api` over direct mTLS with that token
7. `secret-store-api` verifies the peer certificate, the token issuer and claims, the `cnf` certificate thumbprint, the `token_use`, the `run_id`, and the requested scope
8. `secret-store-api` loads ciphertext from Postgres
9. `secret-store-api` unwraps the DEK through Vault Transit
10. `secret-store-api` decrypts locally with AES-GCM and returns plaintext

Security controls implemented in code and manifests:

- workload identity uses SPIFFE X.509 SVIDs, not long-lived shared API keys
- reads are bound to per-run SPIFFE IDs by creating a namespace and service account per run
- `execution-broker` issues short-lived run-read JWTs with `iss`, `sub`, `aud`, `exp`, `nbf`, `jti`, `scp`, `token_use`, `run_id`, and `cnf.x5t#S256`
- `oauth-svid-as` issues short-lived management JWTs and rejects `secret:read:` scopes
- `secret-store-api` validates JWTs against issuer JWKS fetched over pinned SPIFFE mTLS
- token verification refreshes JWKS by `kid` and retries once on stale-key conditions
- Secret Store authorization is deny-by-default, exact-scope, issuer-aware, and `token_use`-aware
- `DELETE` now requires `secret:delete:` and is no longer authorized by `secret:rotate:`
- Secret Store to Vault runtime auth uses Vault cert auth, not Kubernetes JWT auth
- Secret Store API, execution broker, and rotator use Vault-issued dynamic Postgres credentials instead of pod-mounted static DB passwords
- Secret Store to Postgres uses a local Unix socket plus a separate SPIFFE-mTLS proxy hop between pods during runtime
- plaintext secret material is delivered to workloads on a memory-backed `emptyDir`
- Vault audit devices are enabled, and Secret Store plus execution-broker access decisions are written to Postgres audit tables

## Storage and Encryption Model Implemented

Vault is not the consumer-facing secret store in this design. The durable store is Postgres.

Per secret version, the platform stores:

- ciphertext
- wrapped DEK
- nonce
- canonical AAD JSON
- Transit key name
- Transit key version
- version metadata and ownership metadata

The write path uses:

- one fresh DEK per write
- local AES-256-GCM encryption
- a fresh random nonce
- canonical AAD built from tenant, environment, app, secret name, and version
- Vault Transit for DEK generation and unwrap

The rotation path uses:

- Transit key rotation
- read-old / write-new semantics
- insertion of a new secret version rather than in-place mutation
- persisted rotation metadata such as previous version and rotation reason

## Major Implementation Work Completed

### Base Platform and GitOps

- built the `k3d` profile so the platform can run fully inside Docker
- kept the host `k3s` bootstrap path for a production-style cluster
- wired Argo CD to a root application that manages the platform stack
- documented the full bootstrap process in the repo

### Secret Runtime Architecture

- replaced direct workload-to-Vault secret reads with a dedicated `secret-store-api`
- split token issuance into `oauth-svid-as` for management and `execution-broker` for run reads
- moved durable secret storage to Postgres
- kept Vault in the runtime path only for Transit and cert auth

### Hardening Work

- moved workload identity to SPIRE-backed X.509 SVIDs
- implemented per-run workload isolation with unique run namespaces and service accounts
- implemented pinned mTLS for `payments-api -> execution-broker`
- implemented pinned mTLS for `payments-api -> secret-store-api`
- implemented cert-bound bearer tokens for both run-read and management paths
- added exact-scope authorization based on SPIFFE ID, issuer, `token_use`, and `scp`
- split `delete` from `rotate`
- added Vault cert auth for `secret-store-api`, `secret-store-rotator`, `execution-broker`, and `secret-store-db-bootstrap`
- added Vault database secrets engine roles for dynamic Postgres credentials
- added Secret Store JWKS refresh and stale-key retry logic
- added structured audit logging for management token issuance, run registration, run-token issuance, and secret access decisions
- added rotation support with new-version writes

### Local `k3d` and Image Workflow

- removed the mutable `:dev` image-tag workflow from the active local path
- added generated immutable local tags for OAuth, Secret Store, and Vault images
- wrote exact image refs to `bootstrap/.k3d/<cluster>/local-images.env`
- updated the sample renderer so the example workload uses the same immutable tag as the cluster
- rolled the live `k3d` cluster off `:dev` onto one immutable local tag set

### `k3d` Networking and Observability Fixes

- fixed Cilium and Istio CNI chaining for the Docker profile
- excluded `secret-store` from Istio CNI to keep the direct SPIFFE-mTLS path intact
- patched `hubble-relay` to use host networking on `k3d` so Hubble UI stops reconnecting
- documented the Hubble and CNI behavior in bootstrap code instead of leaving it as live-cluster drift

## Current `k3d` Behavior

The Docker profile now does all of the following in one flow:

- builds local OAuth, Secret Store, and Vault images
- generates one immutable local tag for the run unless you override it
- imports those images into the `k3d` cluster
- bootstraps Cilium and Argo CD
- applies the root Argo application with the exact same image refs

Important local-state files created during this flow:

- `bootstrap/.k3d/<cluster>/local-images.env`
- `bootstrap/.k3d/<cluster>/vault-init.json`
- `bootstrap/.k3d/<cluster>/vault-softhsm/*`

These files are generated state and must not be committed.

## What Has Been Validated

The implementation work has been validated with:

- `go test ./...` for the Secret Store Go services
- `helm lint` for the local charts
- chart rendering for the root chart and Secret Store chart
- `kubectl kustomize` for the sample workload
- live `k3d` cluster convergence through Argo CD
- direct one-shot secret retrieval from the `run-payments-demo` workload identity
- auth tests covering delete-vs-rotate, `sub` mismatch, `cnf` mismatch, `token_use`, and read-token requirements
- ingress verification returning:

```text
service=payments-api
username=payments-api
```

- a final cluster sweep confirming no live `:dev` image tags remained after the immutable-tag rollout

## Manual Steps That Still Exist

The platform is not fully hands-off yet. These steps are still manual:

- filling in `bootstrap/k3d.env` or `bootstrap/cluster.env`
- adding Argo repository credentials for a private Git repository
- initializing Vault
- unsealing Vault
- running [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh)
- publishing custom images for the host `k3s` profile

Manual Vault init and unseal are acceptable for day-0 bootstrap in this repo. They are not the recommended long-term production operating model.

## Deliberate Gaps and Tradeoffs

These are still true by design:

- Vault uses the software seal by default in this repo.
- `vault.sealConfig` exists, but it is not populated by default.
- the Docker profile uses a SoftHSM-capable Vault image only to preserve the seam for a future PKCS#11 configuration
- Vault OSS still cannot satisfy the full "KEKs rooted in an external KMS/HSM" requirement on its own in this repo
- Argo repository credentials are not bootstrapped automatically
- the `secret-store-seed` job can fail if Vault is sealed or not yet configured and may need a re-sync after Vault bootstrap
- the `postgres-auth` secret still exists for the Postgres server and the DB bootstrap path, but application pods no longer mount those static credentials

## Current Recommendation

If you need the repo to recreate the current local environment from scratch, treat this as the supported path:

1. use the `k3d` profile
2. let `bootstrap/k3d-up.sh` generate immutable local tags
3. initialize and unseal Vault manually
4. run `configure-vault.sh`
5. let Argo run the `secret-store-db-bootstrap` and `secret-store-seed` hooks
6. apply the sample workload with `sh examples/secret-consumer/render.sh --apply`
7. verify secret retrieval with `secret-runtime read-once`

The sample renderer now uses a controller start job to create the run namespace and service account before applying workload manifests, and the controller `end-run` path waits for namespace deletion to complete before `render.sh --cleanup` returns.

If you need a higher-assurance production posture after that, the next major follow-up is external KMS/HSM-backed Vault sealing and key-root management.
