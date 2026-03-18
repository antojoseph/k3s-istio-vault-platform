# Architecture

## Overview

This repository deploys a platform that separates three concerns:

- workload identity and transport security
- authorization for secret access
- durable storage of encrypted secret material

The runtime secret path is:

1. a workload gets an X.509 SVID from SPIRE
2. the workload uses that SVID to call `oauth-svid-as` over mTLS
3. `oauth-svid-as` returns a short-lived cert-bound JWT
4. the workload calls `secret-store-api` over mTLS with that JWT
5. `secret-store-api` loads ciphertext from Postgres
6. `secret-store-api` unwraps the DEK through Vault Transit
7. `secret-store-api` decrypts locally with AES-GCM and returns plaintext to the caller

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

- `oauth-svid-as` authenticates workloads from their client certificates and issues cert-bound JWTs
- `secret-store-api` validates both the mTLS client certificate and the bearer token
- `secret-store-postgres` stores encrypted secret versions and audit records
- `secret-store-rotator` rotates Transit keys and re-encrypts active secrets on a schedule

### Workload Plane

- application namespaces such as `prod-payments` are mesh-enabled and labeled as secret consumers
- workloads do not mount Kubernetes `Secret` objects for application secrets
- a `secret-sync` sidecar fetches and refreshes secrets into a memory-backed volume
- the `secret-store` namespace itself is not mesh-enabled; workloads reach it through direct SPIFFE mTLS on `8443`

## Namespaces and Identities

| Namespace | Main components | Identity model |
| --- | --- | --- |
| `argocd` | Argo CD | Kubernetes service accounts |
| `spire-server` / `spire-system` | SPIRE server, agents, CSI, OIDC provider | SPIFFE trust root |
| `vault` | Vault Raft cluster | Kubernetes SA plus Vault cert auth for clients |
| `secret-store` | `oauth-svid-as`, `secret-store-api`, Postgres, rotator | SPIFFE X.509 SVIDs |
| `prod-*` / `stage-*` | workloads | SPIFFE X.509 SVIDs, Istio sidecars |

Primary SPIFFE IDs in the current design:

- `spiffe://cluster.local/ns/secret-store/sa/oauth-svid-as`
- `spiffe://cluster.local/ns/secret-store/sa/secret-store-api`
- `spiffe://cluster.local/ns/secret-store/sa/secret-store-rotator`
- `spiffe://cluster.local/ns/secret-store/sa/secret-store-postgres`
- `spiffe://cluster.local/ns/prod-payments/sa/payments-api`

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
      Store["secret-store-api"]:::app
      Rotator["secret-store-rotator"]:::app
      PGProxy["Postgres mTLS proxy"]:::edge
      PG["Postgres"]:::data
    end

    subgraph Workload["prod-payments namespace"]
      Sync["secret-sync sidecar"]:::app
      App["payments-api"]:::app
    end
  end

  SPIRE --> OAuth
  SPIRE --> Store
  SPIRE --> Rotator
  SPIRE --> Sync

  Sync -->|mTLS + client_credentials| OAuth
  OAuth -->|cert-bound JWT| Sync
  Sync -->|mTLS + bearer token| Store

  Store -->|cert auth + Transit| Vault
  Rotator -->|cert auth + Transit rotate| Vault
  Store -->|unix socket| PGProxy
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

1. `payments-api` starts in a mesh-enabled namespace with `automountServiceAccountToken=false`.
2. The `secret-sync` sidecar reads its SVID and trust bundle from the SPIFFE CSI mount.
3. `secret-sync` calls `oauth-svid-as` on `8443` with direct mTLS. This path is explicitly excluded from Istio interception so app-level SPIFFE mTLS is end to end.
4. `oauth-svid-as` authorizes the client SPIFFE ID against the configured scope policy and returns a short-lived JWT with:
   - `iss`
   - `sub = caller SPIFFE ID`
   - `aud = secret-store-api`
   - `exp`, `nbf`, `iat`, `jti`
   - `scp`
   - `cnf.x5t#S256` bound to the client certificate
5. `secret-sync` calls `secret-store-api` over direct mTLS on `8443` and presents the bearer token.
6. `secret-store-api` validates:
   - the peer certificate has a valid SPIFFE ID in the expected trust domain
   - the JWT signature from the issuer JWKS fetched over pinned SPIFFE mTLS
   - `iss` and `aud`
   - `sub == peer SPIFFE ID`
   - `cnf` thumbprint == presented certificate
   - requested secret path is allowed by `scp`
7. `secret-store-api` loads the latest or requested version from Postgres.
8. `secret-store-api` calls Vault Transit to decrypt the wrapped DEK.
9. `secret-store-api` decrypts the ciphertext locally with AES-GCM and canonical AAD.
10. `secret-sync` writes the resulting secret material to `/run/secrets/app.env` on a memory-backed `emptyDir`.

### Secret Write Path

1. A trusted writer calls `PUT /v1/secrets/{tenant}/{environment}/{app}/{name}`.
2. `secret-store-api` authenticates and authorizes the writer exactly as in the read path.
3. The API creates or updates the logical `secret_entries` row.
4. The API computes the next version number for that logical secret.
5. The API builds canonical AAD from:
   - `tenant`
   - `environment`
   - `app`
   - `name`
   - `version`
6. The API requests a fresh plaintext DEK and wrapped DEK from `transit/datakey/plaintext/<key>`.
7. The API encrypts the secret locally with AES-256-GCM and a fresh random nonce.
8. The API stores only:
   - ciphertext
   - wrapped DEK
   - nonce
   - AAD JSON
   - Transit key name
   - Transit key version
   - version metadata
9. The plaintext DEK is zeroed in memory after use.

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
  participant Sync as secret-sync
  participant SPIRE as SPIRE Workload API
  participant OAuth as oauth-svid-as
  participant Store as secret-store-api
  participant PG as Postgres
  participant Vault as Vault Transit
  participant App as payments-api

  Sync->>SPIRE: Fetch X.509 SVID + trust bundle
  Sync->>OAuth: mTLS POST /oauth2/token
  OAuth-->>Sync: cert-bound JWT
  Sync->>Store: mTLS GET /v1/secrets/payments/prod/api/env
  Store->>Store: Validate peer SPIFFE ID + JWT + cnf + scope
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
  participant Writer as Authorized workload
  participant OAuth as oauth-svid-as
  participant Store as secret-store-api
  participant PG as Postgres
  participant Vault as Vault Transit
  participant Rotator as secret-store-rotator

  Writer->>OAuth: mTLS client_credentials
  OAuth-->>Writer: cert-bound JWT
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
- the current scope families are `read`, `write`, and `rotate`; `rotate` covers scheduled rotation and the current delete-style management path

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
- token JTI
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

The Secret Store service and rotator do not connect directly to Postgres over raw TCP. Each uses a local Unix socket to a colocated client proxy. That client proxy connects to the Postgres server proxy over SPIFFE mTLS. The Postgres process itself only listens on `127.0.0.1` inside its pod.

This gives:

- no cleartext cross-pod Postgres traffic
- explicit service identity on the service-to-service hop
- no direct network exposure of the database listener

## Trust Boundaries and Security Controls

### Identity

- SPIRE is the root of workload identity
- workloads use X.509 SVIDs, not static API keys
- direct secret-service traffic on `8443` uses application-level SPIFFE mTLS

### Token Issuance

- `oauth-svid-as` only serves clients whose SPIFFE IDs appear in policy
- issued tokens are RS256 JWTs
- tokens are short-lived by default
- tokens are certificate-bound to the client certificate used during issuance

### Secret Authorization

- authorization is deny by default
- scope checks happen inside `secret-store-api`
- Vault is not exposed directly to application workloads
- Vault cert auth only trusts the SPIFFE IDs of `secret-store-api` and `secret-store-rotator`

### Network Boundaries

- application namespaces are mesh-enabled and run with restricted Pod Security
- the direct secret path bypasses Istio sidecar interception on `8443`
- Vault runs with sidecars, but Raft traffic on `8201` is excluded from interception
- Cilium provides the underlying pod networking

### Audit

Audit data is written in four places:

- `secret_access_log` in Postgres for allow and deny decisions
- `oauth-svid-as` structured log events for token issuance and denial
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
- Vault cert auth for Secret Store clients
- Transit policy for the sample path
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
- explicit caller-to-secret-path authorization
- ciphertext durability outside Vault
- envelope encryption with per-write DEKs
- rotation without rewriting the whole platform model
- a local `k3d` profile that stays structurally close to the host `k3s` profile
