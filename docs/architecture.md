# Architecture

## Overview

This repository deploys a platform that separates three concerns:

- workload identity and transport security
- authorization for secret access
- durable storage of encrypted secret material

The runtime secret path is:

1. a trusted controller creates a per-run namespace and a per-run service account
2. the workload gets an X.509 SVID from SPIRE that is unique to that run identity
3. the controller registers that exact run SPIFFE ID with `execution-broker`
4. the workload uses its SVID to call `execution-broker` over mTLS
5. `execution-broker` returns a short-lived cert-bound run-read JWT
6. the workload calls `secret-store-api` over mTLS with that JWT
7. `secret-store-api` loads ciphertext from Postgres
8. `secret-store-api` unwraps the DEK through Vault Transit
9. `secret-store-api` decrypts locally with AES-GCM and returns plaintext to the caller

Management paths are separate:

- `oauth-svid-as` issues management tokens for `PUT`, `DELETE`, and operator-style workflows
- `execution-broker` issues run-read tokens for `GET` only
- the two issuers use different deployment units, signing keys, policies, and audit streams

Vault is not the consumer-facing secret store in this design. Vault is the Transit and cert-auth backend. Postgres is the durable store for ciphertext, wrapped DEKs, metadata, and access logs.

## Deployment Profiles

### Host `k3s`

- `k3s` with embedded etcd
- `kube-vip` for the Kubernetes API VIP
- `MetalLB` for ingress VIPs
- explicit node labels for Vault and ingress placement
- custom Secret Store images are expected to be published to a reachable registry

### Docker `k3d`

- single `k3s` server container with multiple agent containers
- `k3d` load balancer exposes host ports `8080` and `8443`
- no `kube-vip` and no `MetalLB`
- local images are built and imported automatically
- Vault runs with a SoftHSM-capable image, but still uses the software seal because Vault OSS does not support `pkcs11` sealing

## Platform Topology

### Control Plane

- `Argo CD` owns the platform applications after bootstrap
- `Cilium` provides pod networking
- `Istio` is used for ingress and general mesh policy in mesh-enabled namespaces
- `SPIRE` issues SPIFFE X.509 SVIDs through the CSI driver and Workload API
- `Vault` provides Transit and cert auth

### Runtime Secret Plane

- `oauth-svid-as` authenticates management workloads and issues cert-bound management JWTs
- `execution-broker` authenticates per-run workloads and issues cert-bound run-read JWTs
- `secret-store-api` validates both the mTLS client certificate and the issuer-specific bearer token
- `secret-store-postgres` stores encrypted secret versions, run registrations, and audit records
- `secret-store-rotator` rotates Transit keys and re-encrypts active secrets on a schedule

### Workload Plane

- application namespaces such as `run-payments-demo` are mesh-enabled, labeled as secret consumers, and created per run
- workloads do not mount Kubernetes `Secret` objects for application secrets
- a `secret-sync` sidecar fetches and refreshes secrets into a memory-backed volume
- the `secret-store` namespace itself is not mesh-enabled; workloads reach it through direct SPIFFE mTLS on `8443`

## Namespaces and Identities

| Namespace | Main components | Identity model |
| --- | --- | --- |
| `argocd` | Argo CD | Kubernetes service accounts |
| `spire-server` / `spire-system` | SPIRE server, agents, CSI, OIDC provider | SPIFFE trust root |
| `vault` | Vault Raft cluster | Kubernetes SA plus Vault cert auth for clients |
| `secret-store` | `oauth-svid-as`, `execution-broker`, `secret-store-api`, Postgres, rotator | SPIFFE X.509 SVIDs |
| `run-*` | per-run workloads | SPIFFE X.509 SVIDs, Istio sidecars |

Primary SPIFFE IDs in the current design:

- `spiffe://cluster.local/ns/secret-store/sa/oauth-svid-as`
- `spiffe://cluster.local/ns/secret-store/sa/execution-broker`
- `spiffe://cluster.local/ns/secret-store/sa/secret-store-api`
- `spiffe://cluster.local/ns/secret-store/sa/secret-store-rotator`
- `spiffe://cluster.local/ns/secret-store/sa/secret-workflow-controller`
- `spiffe://cluster.local/ns/secret-store/sa/secret-store-db-bootstrap`
- `spiffe://cluster.local/ns/secret-store/sa/secret-store-postgres`
- `spiffe://cluster.local/ns/run-payments-demo/sa/run-payments-demo`

## Topology Diagram

```mermaid
flowchart TB
  classDef control fill:#ecfeff,stroke:#0891b2,color:#164e63,stroke-width:1.5px;
  classDef identity fill:#eef2ff,stroke:#4f46e5,color:#312e81,stroke-width:1.5px;
  classDef data fill:#fff7ed,stroke:#ea580c,color:#7c2d12,stroke-width:1.5px;
  classDef app fill:#f8fafc,stroke:#334155,color:#0f172a,stroke-width:1.5px;
  classDef edge fill:#fef2f2,stroke:#dc2626,color:#7f1d1d,stroke-width:1.5px;

  subgraph Cluster["k3s / k3d cluster"]
    direction TB
    API["Kubernetes API"]:::control
    Argo["Argo CD"]:::control
    Cilium["Cilium"]:::control
    Istio["Istio ingress + mesh policy"]:::control
    SPIRE["SPIRE server + agents + CSI"]:::identity

    subgraph VaultNS["vault namespace"]
      Vault["Vault Raft cluster\nTransit + cert auth"]:::data
    end

    subgraph SecretStore["secret-store namespace"]
      OAuth["oauth-svid-as"]:::identity
      Broker["execution-broker"]:::identity
      Store["secret-store-api"]:::app
      Rotator["secret-store-rotator"]:::app
      Controller["secret-workflow-controller"]:::app
      PGProxy["Postgres mTLS proxy"]:::edge
      PG["Postgres"]:::data
    end

    subgraph Workload["run-payments-demo namespace"]
      Sync["secret-sync sidecar"]:::app
      App["payments-api"]:::app
    end
  end

  SPIRE --> OAuth
  SPIRE --> Broker
  SPIRE --> Store
  SPIRE --> Rotator
  SPIRE --> Sync

  Controller -->|mTLS + register run| Broker
  Sync -->|mTLS + run token request| Broker
  Broker -->|cert-bound run JWT| Sync
  Sync -->|mTLS + bearer token| Store
  OAuth -->|cert-bound management JWT| Store

  Store -->|cert auth + Transit| Vault
  Rotator -->|cert auth + Transit rotate| Vault
  Store -->|unix socket| PGProxy
  Broker -->|unix socket| PGProxy
  Rotator -->|unix socket| PGProxy
  PGProxy -->|SPIFFE mTLS| PG

  Sync -->|tmpfs secret file| App
  Istio --> App
  Argo --> Vault
  Argo --> OAuth
  Argo --> Store
  Argo --> Rotator
```

## Request Paths

### Secret Read Path

1. A trusted controller creates a per-run namespace and service account, for example `run-payments-demo/run-payments-demo`.
2. The controller registers the exact run SPIFFE ID with `execution-broker` on `POST /v1/runs/register`.
3. `payments-api` starts in that mesh-enabled namespace with `automountServiceAccountToken=false`.
4. The `secret-sync` sidecar reads its SVID and trust bundle from the SPIFFE CSI mount.
5. `secret-sync` calls `execution-broker` on `8443` with direct mTLS. This path is explicitly excluded from Istio interception so app-level SPIFFE mTLS is end to end.
6. `execution-broker` looks up the run registration for the exact caller SPIFFE ID and returns a short-lived JWT with:
   - `iss`
   - `sub = caller SPIFFE ID`
   - `aud = secret-store-api`
   - `exp`, `nbf`, `iat`, `jti`
   - `scp`
   - `token_use = run_read`
   - `run_id`
   - `cnf.x5t#S256` bound to the client certificate
7. `secret-sync` calls `secret-store-api` over direct mTLS on `8443` and presents the bearer token.
8. `secret-store-api` validates:
   - the peer certificate has a valid SPIFFE ID in the expected trust domain
   - the JWT signature from the execution-broker JWKS fetched over pinned SPIFFE mTLS
   - `iss` and `aud`
   - `token_use = run_read`
   - `sub == peer SPIFFE ID`
   - `cnf` thumbprint == presented certificate
   - requested secret path is allowed by `scp`
   - `run_id` is present
9. `secret-store-api` loads the latest or requested version from Postgres.
10. `secret-store-api` calls Vault Transit to decrypt the wrapped DEK.
11. `secret-store-api` decrypts the ciphertext locally with AES-GCM and canonical AAD.
12. `secret-sync` writes the resulting secret material to `/run/secrets/app.env` on a memory-backed `emptyDir`.

### Secret Write Path

1. A trusted writer or operator calls `oauth-svid-as` over mTLS and requests a management token.
2. `oauth-svid-as` authorizes the caller SPIFFE ID against the management policy and returns a short-lived JWT with:
   - `token_use = management`
   - management scopes such as `secret:write:...` or `secret:delete:...`
   - no `secret:read:` scopes
3. The caller sends `PUT /v1/secrets/{tenant}/{environment}/{app}/{name}` or `DELETE /v1/secrets/{tenant}/{environment}/{app}/{name}` to `secret-store-api`.
4. `secret-store-api` validates the management issuer JWKS, the client certificate, the `sub`, the `cnf`, and the requested path scope.
5. `DELETE` requires a `secret:delete:...` scope. `rotate` is reserved for the scheduled re-encryption path and does not authorize delete.
6. For `PUT`, the API creates or updates the logical `secret_entries` row.
7. The API computes the next version number for that logical secret.
8. The API builds canonical AAD from:
   - `tenant`
   - `environment`
   - `app`
   - `name`
   - `version`
9. The API requests a fresh plaintext DEK and wrapped DEK from `transit/datakey/plaintext/<key>`.
10. The API encrypts the secret locally with AES-256-GCM and a fresh random nonce.
11. The API stores only:
   - ciphertext
   - wrapped DEK
   - nonce
   - AAD JSON
   - Transit key name
   - Transit key version
   - version metadata
12. The plaintext DEK is zeroed in memory after use.

### Rotation Path

1. `secret-store-rotator` runs on the configured CronJob schedule.
2. It loads all active logical secrets and groups them by Transit key.
3. It rotates each Transit key once per run.
4. It decrypts the latest active version of each secret.
5. It re-encrypts the plaintext with a fresh DEK, fresh nonce, and a new version number.
6. It inserts a new `secret_versions` row with:
   - `previous_version_id`
   - `rotation_reason`
   - `rewrapped_by`
   - `rotated_at`
7. The old version remains available for read-old semantics until retention or deletion logic removes it.

## Sequence Diagrams

### Secret Read

```mermaid
sequenceDiagram
  autonumber
  participant Controller as workflow controller
  participant Sync as secret-sync
  participant SPIRE as SPIRE Workload API
  participant Broker as execution-broker
  participant Store as secret-store-api
  participant PG as Postgres
  participant Vault as Vault Transit
  participant App as payments-api

  Controller->>Broker: mTLS POST /v1/runs/register
  Sync->>SPIRE: Fetch X.509 SVID + trust bundle
  Sync->>Broker: mTLS POST /oauth2/run-token
  Broker-->>Sync: cert-bound run-read JWT
  Sync->>Store: mTLS GET /v1/secrets/payments/prod/api/env
  Store->>Store: Validate peer SPIFFE ID + run token + cnf + scope
  Store->>PG: Load ciphertext + wrapped DEK + metadata
  Store->>Vault: transit/decrypt/<key>
  Vault-->>Store: plaintext DEK
  Store->>Store: AES-GCM decrypt with canonical AAD
  Store-->>Sync: plaintext secret bytes
  Sync->>App: Write /run/secrets/app.env on tmpfs
```

### Secret Write and Rotation

```mermaid
sequenceDiagram
  autonumber
  participant Writer as Authorized management workload
  participant OAuth as oauth-svid-as
  participant Store as secret-store-api
  participant PG as Postgres
  participant Vault as Vault Transit
  participant Rotator as secret-store-rotator

  Writer->>OAuth: mTLS client_credentials
  OAuth-->>Writer: cert-bound management JWT
  Writer->>Store: mTLS PUT /v1/secrets/{tenant}/{env}/{app}/{name}
  Store->>Vault: transit/datakey/plaintext/<key>
  Vault-->>Store: plaintext DEK + wrapped DEK
  Store->>Store: AES-GCM encrypt with random nonce + canonical AAD
  Store->>PG: Insert secret_entries / secret_versions

  Rotator->>Vault: rotate Transit key
  Rotator->>PG: Load latest active versions
  Rotator->>Vault: transit/decrypt/<key>
  Vault-->>Rotator: plaintext DEK
  Rotator->>Vault: transit/datakey/plaintext/<key>
  Vault-->>Rotator: fresh plaintext DEK + wrapped DEK
  Rotator->>PG: Insert new rotated secret_versions row
```

## Secret Store API

Current public runtime interface:

- `GET /v1/secrets/{tenant}/{environment}/{app}/{name}`
- `GET /v1/secrets/{tenant}/{environment}/{app}/{name}/versions/{version}`
- `PUT /v1/secrets/{tenant}/{environment}/{app}/{name}`
- `DELETE /v1/secrets/{tenant}/{environment}/{app}/{name}`

Behavior:

- `GET` returns the latest active version unless a specific version is requested
- `PUT` creates a new secret version
- `DELETE` marks the logical secret entry as deleted
- all methods require mTLS and a cert-bound bearer token

Authorization model:

- scopes are path-based, for example `secret:read:payments/prod/api/*`
- the bearer token `sub` must match the caller SPIFFE ID
- the bearer token `cnf` thumbprint must match the presented client certificate
- `GET` accepts only `token_use=run_read` tokens issued by `execution-broker`
- `PUT` and `DELETE` accept only `token_use=management` tokens issued by `oauth-svid-as`
- the current scope families are `read`, `write`, `delete`, and `rotate`
- `delete` is distinct from `rotate`; `rotate` is reserved for scheduled cryptographic re-encryption

## Storage Model

### Postgres Tables

`secret_entries`

- logical secret identity
- ownership and labels
- lifecycle state such as `active` or `deleted`

`secret_versions`

- ciphertext
- wrapped DEK
- nonce
- AAD JSON
- Transit key name and version
- creator and rotation metadata

`secret_access_log`

- caller SPIFFE ID
- issuer
- token use
- run ID when present
- token JTI
- action
- allow or deny decision
- reason

`run_registrations`

- exact per-run SPIFFE ID
- run ID
- namespace and service account
- allowed read scopes
- lifecycle state such as `active`, `revoked`, or `expired`

`execution_broker_audit`

- caller SPIFFE ID
- run ID
- token JTI when issued
- action
- allow or deny decision
- reason

### Encryption Model

- DEKs are generated per write from Vault Transit
- the application performs local AES-256-GCM encryption
- AAD binds ciphertext to tenant, environment, app, name, and version
- wrapped DEKs are stored in Postgres
- plaintext DEKs are never persisted

### Postgres Transport

The Secret Store API, execution broker, and rotator do not connect directly to Postgres over raw TCP during normal runtime. Each uses a local Unix socket to a colocated client proxy. That client proxy connects to the Postgres server proxy over SPIFFE mTLS. The one exception is the `secret-store-db-bootstrap` job and Vault database role provisioning path, which connect to the direct Postgres listener on `5432` for one-time schema and database-secrets-engine setup.

This gives:

- no cleartext cross-pod Postgres traffic
- explicit service identity on the service-to-service hop
- no runtime application dependency on a static Postgres password in a pod

## Trust Boundaries and Security Controls

### Identity

- SPIRE is the root of workload identity
- workloads use X.509 SVIDs, not static API keys
- direct secret-service traffic on `8443` uses application-level SPIFFE mTLS

### Token Issuance

- `oauth-svid-as` only serves management clients whose SPIFFE IDs appear in the management policy
- `execution-broker` only serves registered run SPIFFE IDs and only for read tokens
- both issuers use RS256 JWTs, short default TTLs, and certificate binding
- the two issuers use separate deployments, signing keys, policy files, and audit streams

### Secret Authorization

- authorization is deny by default
- scope checks happen inside `secret-store-api`
- `secret-store-api` enforces both issuer and `token_use` by HTTP method
- Vault is not exposed directly to application workloads
- Vault cert auth only trusts the SPIFFE IDs of `secret-store-api`, `secret-store-rotator`, `execution-broker`, and `secret-store-db-bootstrap`

### Network Boundaries

- application namespaces are mesh-enabled and run with restricted Pod Security
- the direct secret path bypasses Istio sidecar interception on `8443`
- Vault runs with sidecars, but Raft traffic on `8201` is excluded from interception
- Cilium provides the underlying pod networking

### Audit

Audit data is written in four places:

- `secret_access_log` in Postgres for allow and deny decisions
- `execution_broker_audit` in Postgres for run registration and run-token issuance decisions
- `oauth-svid-as` structured log events for management token issuance and denial
- Vault audit devices:
  - `stdout`
  - `/vault/audit/audit.log`
- Kubernetes and Argo operational logs

## GitOps and Bootstrap Model

Bootstrap is intentionally split into two phases.

### Phase 1: Imperative Bootstrap

- create the cluster
- install Cilium
- install Argo CD
- apply the root application

### Phase 2: Declarative Reconciliation

Argo then manages:

- SPIRE
- Istio base, CNI, and ingress
- Vault
- Secret Store
- monitoring
- platform manifests

Vault remains partially manual on day 0:

- initialize Vault
- unseal Vault
- run `platform/vault/bootstrap/configure-vault.sh`

That script configures:

- Transit
- Vault cert auth for `secret-store-api`, `secret-store-rotator`, `execution-broker`, and `secret-store-db-bootstrap`
- Transit policies for the Secret Store runtime and rotation paths
- Vault audit devices
- the `vault-ca` ConfigMap distribution to secret consumer namespaces

## Current Limitations and Deliberate Tradeoffs

- Vault still uses the software seal by default in this repo. `vault.sealConfig` is available, but not populated.
- The `k3d` profile includes a SoftHSM-capable Vault image only to preserve the seam for a future `pkcs11` configuration.
- Argo repository credentials for a private Git repository are not bootstrapped by this repo.
- Vault initialization and unseal are still manual.
- The `secret-store-seed` job is an Argo PostSync hook and can fail if Vault is sealed or not yet configured.
- Istio is part of the platform mainly for ingress and general mesh policy. The secret path itself relies on direct SPIFFE mTLS rather than mesh identity.

## What This Architecture Is Optimizing For

- strong workload identity without shipping static credentials
- per-run isolation by giving each run a unique namespace and service account SPIFFE ID
- explicit caller-to-secret-path authorization
- ciphertext durability outside Vault
- envelope encryption with per-write DEKs
- rotation without rewriting the whole platform model
- a local `k3d` profile that stays structurally close to the host `k3s` profile
