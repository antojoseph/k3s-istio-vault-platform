# Architecture

## Cluster Shape

- `3` control-plane nodes run `k3s` server with embedded etcd.
- `5` worker nodes host Vault, Istio ingress, SPIRE, and application workloads.
- `kube-vip` advertises the Kubernetes API VIP.
- `MetalLB` advertises ingress VIPs on the host profile.

## Control Plane

- `Cilium` provides pod networking and policy enforcement.
- `Argo CD` owns the platform applications after bootstrap.
- `SPIRE` issues SPIFFE X.509 SVIDs to workloads through the `csi.spiffe.io` volume.
- `Istio` still handles ingress and general service-to-service policy for meshed namespaces.
- `Vault` provides Transit and cert auth for the Secret Store API.
- `Secret Store API` is the runtime secret service. It stores ciphertext and metadata in Postgres.
- `oauth-svid-as` issues short-lived certificate-bound bearer tokens after authenticating workloads with mTLS.

## Secret Flow

1. A workload in `prod-payments` starts with a dedicated service account and a SPIFFE CSI volume.
2. The `secret-sync` sidecar gets its X.509 SVID from SPIRE through the Workload API socket.
3. The sidecar connects to `oauth-svid-as` with mTLS and requests a client-credentials token for its allowed secret scope.
4. The OAuth service authenticates the caller from its client certificate and returns a short-lived JWT bound to that same certificate.
5. The sidecar connects to `secret-store-api` with the same client certificate, presents the cert-bound token, and requests the allowed secret path.
6. `secret-store-api` validates the client certificate, validates the JWT, loads ciphertext from Postgres, unwraps the DEK through Vault Transit, decrypts locally with AES-GCM, and returns the plaintext.
7. The sidecar writes `/run/secrets/app.env` on tmpfs, and the application starts.

## Platform Map

```mermaid
flowchart TB
  classDef control fill:#ecfeff,stroke:#0891b2,color:#164e63,stroke-width:1.5px;
  classDef identity fill:#eef2ff,stroke:#4f46e5,color:#312e81,stroke-width:1.5px;
  classDef data fill:#fff7ed,stroke:#ea580c,color:#7c2d12,stroke-width:1.5px;
  classDef app fill:#f8fafc,stroke:#334155,color:#0f172a,stroke-width:1.5px;

  subgraph Cluster["k3s cluster"]
    direction TB
    API["Kubernetes API"]:::control
    Cilium["Cilium"]:::control
    Argo["Argo CD"]:::control
    Istio["Istio ingress + control plane"]:::control
    SPIRE["SPIRE server + agent + CSI driver"]:::identity

    subgraph SecretStore["secret-store namespace"]
      OAuth["oauth-svid-as"]:::identity
      Store["secret-store-api"]:::app
      PG["Postgres"]:::data
    end

    subgraph VaultNS["vault namespace"]
      Vault["Vault Transit + cert auth"]:::data
    end

    subgraph Workload["prod-payments namespace"]
      Sync["secret-sync sidecar"]:::app
      App["payments-api"]:::app
    end
  end

  SPIRE --> OAuth
  SPIRE --> Store
  SPIRE --> Sync
  Sync --> OAuth
  OAuth --> Sync
  Sync --> Store
  Store --> PG
  Store --> Vault
  Sync --> App
  Istio --> App
```

## Secret Read Sequence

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
  Sync->>OAuth: mTLS client_credentials request
  OAuth-->>Sync: cert-bound JWT
  Sync->>Store: mTLS GET /v1/secrets/payments/prod/api/env + bearer token
  Store->>PG: Load ciphertext + wrapped DEK + metadata
  Store->>Vault: transit/decrypt/payments-prod-api
  Vault-->>Store: plaintext DEK
  Store-->>Sync: plaintext secret bytes
  Sync->>App: Write /run/secrets/app.env
```
