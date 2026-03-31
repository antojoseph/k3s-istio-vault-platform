# Architecture Visualization

> All diagrams are derived from reading the actual source code, Helm templates, Go services, and shell scripts — not from README or documentation files.

---

## 1. Cluster & Namespace Topology

*Sources: `platform/root-chart/values.yaml`, `platform/manifests-chart/templates/default-serviceaccounts.yaml`, `platform/secret-store-chart/values.yaml`*

```mermaid
graph TD
    subgraph CTRL["Control Plane (kube-system)"]
        K3S[k3s / etcd embedded]
        KUBEVIP[kube-vip\nAPI VIP host only]
    end

    subgraph GITOPS["argocd"]
        ARGOCD[Argo CD\nApp-of-Apps GitOps]
    end

    subgraph CNI["kube-system / cilium"]
        CILIUM[Cilium CNI\neBPF networking + network policies]
        HUBBLE[Hubble\nflow observability]
    end

    subgraph LB["metallb-system"]
        METALLB[MetalLB\nL2 LoadBalancer VIPs\n192.168.10.20-26]
    end

    subgraph PKI["cert-manager"]
        CM[cert-manager\nSelfSigned → Root CA → Platform CA]
    end

    subgraph MESH["istio-system / istio-ingress"]
        ISTIOD[istiod\ncontrol plane]
        INGRESS[istio-ingressgateway\n:80 :443]
        ISTIOSEC[istio-security\nmesh-wide STRICT mTLS]
    end

    subgraph IDENTITY["spire-server / spire-system"]
        SPIRE_SERVER[SPIRE Server\ntrust domain: cluster.local]
        SPIRE_AGENT[SPIRE Agent\nCSI driver: csi.spiffe.io]
    end

    subgraph VAULT_NS["vault"]
        VAULT[Vault\n5 replicas HA Raft\nTransit + cert-auth\nport 8200/8201]
    end

    subgraph SECRET_NS["secret-store"]
        OAUTH[oauth-svid-as\n:8443 JWT issuer]
        SAPI[secret-store-api\n:8443 REST CRUD]
        PG[postgres\n127.0.0.1:5432\nproxy :15432]
        ROTATOR[secret-store-rotator\nCronJob: 0 3 1 * *]
        SEED[secret-store-seed\nPostSync Job]
    end

    subgraph MON["monitoring"]
        PROM[Prometheus]
        ALERT[Alertmanager]
        GRAFANA[Grafana]
    end

    subgraph WORKLOADS["Workload Namespaces\nprod-payments · prod-core · stage-platform · dev-sandbox"]
        PAYMENTSAPI[payments-api\n+ secret-sync sidecar\n+ Istio envoy proxy]
    end

    ARGOCD --> CILIUM
    ARGOCD --> METALLB
    ARGOCD --> CM
    ARGOCD --> ISTIOD
    ARGOCD --> INGRESS
    ARGOCD --> ISTIOSEC
    ARGOCD --> SPIRE_SERVER
    ARGOCD --> SPIRE_AGENT
    ARGOCD --> VAULT
    ARGOCD --> OAUTH
    ARGOCD --> SAPI
    ARGOCD --> PROM

    SPIRE_AGENT --> SPIRE_SERVER
    SAPI --> VAULT
    SAPI --> PG
    SAPI --> OAUTH
    ROTATOR --> VAULT
    INGRESS --> PAYMENTSAPI
    PAYMENTSAPI --> OAUTH
    PAYMENTSAPI --> SAPI
    CM --> VAULT
```

---

## 2. GitOps App-of-Apps Structure

*Sources: `platform/root-chart/templates/application-*.yaml` (13 files), `platform/root-chart/Chart.yaml`, `bootstrap/manifests/root-application.yaml.tpl`*

```mermaid
graph TD
    GIT[(Git Repo\nGITOPS_REPO_URL)] --> ROOT

    ROOT["root-application\n(bootstrap applied manually)"]

    ROOT --> APP1[application-metallb\nchart: metallb 0.15.2]
    ROOT --> APP2[application-cert-manager\nchart: cert-manager v1.20.0]
    ROOT --> APP3[application-istio-base\nchart: base 1.28.5]
    ROOT --> APP4[application-istio-cni\nchart: cni 1.28.5]
    ROOT --> APP5[application-istiod\nchart: istiod 1.28.5]
    ROOT --> APP6[application-istio-ingress\nchart: gateway 1.28.5]
    ROOT --> APP7[application-istio-security\nlocal chart]
    ROOT --> APP8[application-metallb-resources\nlocal chart]
    ROOT --> APP9[application-spire-crds\nchart: spire-crds 0.27.0]
    ROOT --> APP10[application-spire\nchart: spire 0.27.0]
    ROOT --> APP11[application-vault\nchart: vault 0.32.0]
    ROOT --> APP12[application-secret-store\nlocal chart]
    ROOT --> APP13[application-platform-manifests\nlocal chart]
    ROOT --> APP14[application-monitoring\nchart: kube-prometheus-stack 80.13.3]

    APP12 --> OAUTH[oauth-svid-as Deployment]
    APP12 --> SAPI[secret-store-api Deployment]
    APP12 --> PG[postgres StatefulSet]
    APP12 --> ROTATOR[rotation CronJob]
    APP12 --> SEED[seed PostSync Job]
    APP12 --> NETPOL[Cilium NetworkPolicies]

    APP13 --> PKI[Internal PKI\nSelfSigned→RootCA→PlatformCA]
    APP13 --> VAULTCERT[Vault TLS Certificate]
    APP13 --> VAULTAP[Vault AuthorizationPolicy]
    APP13 --> VAULTPA[Vault PeerAuthentication]
    APP13 --> SPIFFEID[SPIRE RegistrationEntry\nsecret-store services]
```

---

## 3. Secret Request Flow — End to End

*Sources: `services/secret-platform/cmd/secret-runtime/client.go:runSyncEnv`, `cmd/secret-runtime/server.go:authenticateRequest`, `cmd/secret-runtime/vault.go:transitDecrypt`, `cmd/oauth-svid-as/main.go:handleToken`, `examples/secret-consumer/deployment.yaml`*

```mermaid
sequenceDiagram
    participant APP as payments-api<br/>(prod-payments)
    participant SS as secret-sync sidecar<br/>(excludes port 8443<br/>from Istio interception)
    participant SPIFFE as SPIFFE CSI<br/>csi.spiffe.io socket
    participant OAUTH as oauth-svid-as<br/>secret-store:8443
    participant API as secret-store-api<br/>secret-store:8443
    participant PG as postgres<br/>127.0.0.1:5432<br/>(via mTLS proxy)
    participant VAULT as vault<br/>vault:8200

    Note over APP: waits until /run/secrets/app.env is non-empty

    loop every RefreshInterval
        SS->>SPIFFE: fetch X.509 SVID<br/>unix:///spiffe-workload-api/socket
        SPIFFE-->>SS: SVID cert + private key<br/>spiffe://cluster.local/ns/prod-payments/sa/payments-api

        SS->>OAUTH: POST /oauth2/token<br/>grant_type=client_credentials<br/>scope=secret:read:payments/prod/api/*<br/>[mTLS: SVID cert, direct TCP bypass Istio]
        Note over OAUTH: 1. Validates peer SPIFFE ID<br/>2. Checks policy.json for allowed scopes<br/>3. Issues RS256 JWT<br/>   sub=SPIFFE ID<br/>   aud=secret-store-api<br/>   cnf.x5t#S256=SHA256(cert)<br/>   TTL=5min
        OAUTH-->>SS: {access_token, expires_in: 300}

        SS->>API: GET /v1/secrets/payments/prod/api/env<br/>Authorization: Bearer {token}<br/>[mTLS: SVID cert via Istio envoy]
        Note over API: authenticateRequest()<br/>1. Extract peer cert from TLS<br/>2. Validate SPIFFE URI SAN<br/>3. Parse & verify JWT (RS256)<br/>4. Check sub == SPIFFE ID<br/>5. Check cnf.x5t#S256 == cert thumbprint<br/>6. Check scope allows action/path
        API->>PG: SELECT sv.ciphertext, sv.wrapped_dek,<br/>sv.nonce, sv.transit_key_name<br/>FROM secret_versions JOIN secret_entries<br/>WHERE tenant/env/app/name + status=active
        PG-->>API: {ciphertext, wrapped_dek, nonce, aad_json}

        API->>VAULT: POST /v1/auth/cert/login<br/>{name: cert-role}<br/>[mTLS: SVID cert, TLS 1.3]
        VAULT-->>API: {client_token, lease_duration}
        API->>VAULT: POST /v1/transit/decrypt/{key}<br/>{ciphertext: wrapped_dek}<br/>X-Vault-Token: {token}
        VAULT-->>API: {plaintext: base64(DEK)}

        Note over API: AES-256-GCM decrypt<br/>aead.Open(ciphertext, nonce, aadJSON)<br/>AAD = {tenant,env,app,name,version}
        API-->>SS: {version, value_b64, labels}

        SS->>SS: writeAtomically(/run/secrets/app.env.tmp)<br/>os.Rename → /run/secrets/app.env<br/>(tmpfs emptyDir medium:Memory)
        APP->>APP: source /run/secrets/app.env<br/>reads APP_USERNAME etc.
    end
```

---

## 4. Security & Trust Chain

*Sources: `platform/manifests-chart/templates/internal-pki.yaml`, `platform/istio-security-chart/templates/peer-authentication.yaml`, `platform/manifests-chart/templates/vault-authorization-policy.yaml`, `platform/manifests-chart/templates/vault-peer-authentication.yaml`, `platform/secret-store-chart/templates/network-policy.yaml`, `platform/vault/policies/secret-store-transit.hcl`, `services/.../cmd/oauth-svid-as/main.go`, `services/.../cmd/secret-runtime/server.go`*

```mermaid
graph TD
    subgraph L1["Layer 1: PKI / Certificate Chain"]
        SELFSIGNED[cert-manager\nSelfSigned ClusterIssuer]
        ROOTCA[platform-root-ca\nSecret in cert-manager\nduration: 8760h]
        PLATFORMCA[platform-ca ClusterIssuer\nbacked by platform-root-ca]
        VAULTCERT[Vault TLS Certificate\nissued by platform-ca]

        SELFSIGNED --> ROOTCA --> PLATFORMCA --> VAULTCERT
    end

    subgraph L2["Layer 2: Workload Identity (SPIRE)"]
        SPIRE_ROOT[SPIRE Server\ntrust domain: cluster.local]
        SVID_OAUTH[SVID: spiffe://cluster.local\n/ns/secret-store/sa/oauth-svid-as]
        SVID_API[SVID: spiffe://cluster.local\n/ns/secret-store/sa/secret-store-api]
        SVID_PAYMENTS[SVID: spiffe://cluster.local\n/ns/prod-payments/sa/payments-api]
        SVID_ROTATOR[SVID: spiffe://cluster.local\n/ns/secret-store/sa/secret-store-rotator]

        SPIRE_ROOT --> SVID_OAUTH
        SPIRE_ROOT --> SVID_API
        SPIRE_ROOT --> SVID_PAYMENTS
        SPIRE_ROOT --> SVID_ROTATOR
    end

    subgraph L3["Layer 3: Service Mesh mTLS (Istio)"]
        MESHPEER[PeerAuthentication\nmode: STRICT\nnamespace: istio-system\napplies mesh-wide]
        VAULTPEER[PeerAuthentication\nmode: STRICT\nnamespace: vault]
        VAULTAP[AuthorizationPolicy\nvault namespace\naction: ALLOW\nport: 8200\nallows: secret-store-api, rotator, vault SA]

        MESHPEER --> VAULTPEER --> VAULTAP
    end

    subgraph L4["Layer 4: OAuth / Token Binding"]
        POLICY[oauth-policy ConfigMap\npolicy.json\nmaps SPIFFE IDs → scopes]
        TOKENISSUE[oauth-svid-as\nRS256 JWT\nTTL: 5min\ncnf.x5t#S256 = SHA256 of client cert]
        TOKENVALIDATE[secret-store-api\nvalidates: sig, iss, aud, sub==SPIFFE ID\ncert thumbprint binding, scope]

        POLICY --> TOKENISSUE --> TOKENVALIDATE
    end

    subgraph L5["Layer 5: Vault Authorization"]
        CERTAUTH[Vault cert auth\n/auth/cert/login\ncert role: secret-store]
        TRANSITPOLICY[Vault policy\ntransit/datakey/plaintext\ntransit/decrypt\ntransit/keys read+rotate]

        CERTAUTH --> TRANSITPOLICY
    end

    subgraph L6["Layer 6: Network Policies (Cilium)"]
        NP1[secret-store-api\ningress: port 8443\nfrom: workload namespaces]
        NP2[oauth-svid-as\ningress: port 8443\nfrom: workload namespaces + api]
        NP3[postgres\ningress: Unix socket proxy only\nno external access]

        NP1 --- NP2 --- NP3
    end

    L1 --> L2
    L2 --> L3
    L3 --> L4
    L4 --> L5
    L5 --> L6
```

---

## 5. Envelope Encryption Architecture

*Sources: `services/secret-platform/cmd/secret-runtime/server.go:encryptSecret`, `server.go:decryptSecret`, `server.go:migrateDatabase` (schema), `vault.go:transitDataKey`, `vault.go:transitDecrypt`, `platform/vault/policies/secret-store-transit.hcl`*

```mermaid
graph LR
    subgraph WRITE["Secret Write Path"]
        PT[plaintext bytes]
        DEKGEN["Vault Transit\nPOST /v1/transit/datakey/plaintext/{key}\nbits: 256\n→ {plaintext_dek, ciphertext_dek, key_version}"]
        AES["AES-256-GCM\naes.NewCipher(dek)\ncipher.NewGCM(block)\nnonce = rand 12 bytes\nAAD = JSON{tenant,env,app,name,version}"]
        STORE["postgres: secret_versions\nciphertext BYTEA\nwrapped_dek TEXT  ← Vault ciphertext\nnonce BYTEA\naad_json JSONB\ntransit_key_name TEXT\ntransit_key_version INT"]
        ZERODEK["zeroBytes(plaintext_dek)\ndek wiped from memory"]

        PT --> DEKGEN
        DEKGEN -->|plaintext DEK in memory only| AES
        DEKGEN -->|wrapped DEK persisted| STORE
        AES -->|ciphertext + nonce| STORE
        AES --> ZERODEK
    end

    subgraph READ["Secret Read Path"]
        FETCH["SELECT ciphertext, wrapped_dek,\nnonce, aad_json, transit_key_name\nFROM secret_versions\nORDER BY version DESC LIMIT 1"]
        UNWRAP["Vault Transit\nPOST /v1/transit/decrypt/{key}\n{ciphertext: wrapped_dek}\n→ base64(plaintext_dek)"]
        DECRYPT["AES-256-GCM\naead.Open(ciphertext, nonce, aadJSON)\nAAD verified — tampering detected"]
        PLAINTEXT[plaintext returned\nto caller as value_b64]
        ZERODEK2["zeroBytes(plaintext_dek)\ndek wiped from memory"]

        FETCH --> UNWRAP --> DECRYPT --> PLAINTEXT
        UNWRAP --> ZERODEK2
    end

    subgraph ROTATION["Key Rotation (CronJob: 0 3 1 * *)"]
        ROTKEY["Vault Transit\nPOST /v1/transit/keys/{key}/rotate\n→ new key version"]
        REWRAP["For each active secret version:\n1. decrypt with old DEK version\n2. generate new DEK (new key version)\n3. re-encrypt\n4. insert new secret_version row\n   rotation_reason, rewrapped_by, rotated_at"]

        ROTKEY --> REWRAP
    end
```

---

## 6. Bootstrap Sequence

*Sources: `bootstrap/k3d-up.sh`, `bootstrap/bootstrap-argocd.sh`, `bootstrap/bootstrap-cilium.sh`, `bootstrap/install-k3s-server.sh`, `platform/vault/bootstrap/configure-vault.sh`, `platform/secret-store-chart/templates/seed-job.yaml`*

```mermaid
graph TD
    START([Operator runs bootstrap])

    subgraph CLUSTER["Step 1: Cluster"]
        K3D["k3d cluster create\nOR install-k3s-server.sh\n+ install-k3s-agent.sh\n+ install-kube-vip-manifest.sh"]
    end

    subgraph CILIUM_BOOT["Step 2: CNI"]
        CIL["bootstrap-cilium.sh\nhelm install cilium\nwith hubble + kubeProxy replacement"]
    end

    subgraph ARGOCD_BOOT["Step 3: GitOps"]
        ARGO["bootstrap-argocd.sh\nhelm install argo-cd\napply root-application.yaml\n(envsubst from .env template)"]
    end

    subgraph GITOPS_WAVE["Step 4: Argo CD Installs Platform (GitOps)"]
        W1["wave: metallb + metallb-resources\n→ LoadBalancer IPs available"]
        W2["wave: cert-manager\n→ ClusterIssuers ready"]
        W3["wave: istio-base + istio-cni + istiod + istio-ingress\n→ service mesh active"]
        W4["wave: istio-security\n→ STRICT mTLS mesh-wide"]
        W5["wave: spire-crds + spire\n→ SPIFFE SVIDs available"]
        W6["wave: vault\n→ pods running, not yet initialized"]
        W7["wave: platform-manifests\n→ PKI chain, Vault cert, AuthorizationPolicies"]
        W8["wave: secret-store\n→ oauth + api + postgres deployed\n(seed job pending Vault)"]
        W9["wave: monitoring\n→ Prometheus + Alertmanager + Grafana"]

        W1 --> W2 --> W3 --> W4 --> W5 --> W6 --> W7 --> W8 --> W9
    end

    subgraph VAULT_MANUAL["Step 5: Manual Vault Init (one-time)"]
        VINIT["kubectl exec vault-0 -- vault operator init\nvault operator unseal × 3"]
        VSCRIPT["configure-vault.sh\n1. Enable audit device\n2. Enable transit secrets engine\n3. Upload SPIRE bundle → cert auth\n4. vault auth enable cert\n5. vault write auth/cert/certs/secret-store\n6. Apply transit policy\n7. Distribute CA ConfigMap"]
    end

    subgraph SEED_JOB["Step 6: Argo CD PostSync Hook"]
        SJOB["secret-store-seed Job\nruns secret-runtime seed mode\nwrites initial secrets to Postgres\nvia OAuth + secret-store-api"]
    end

    START --> CLUSTER --> CILIUM_BOOT --> ARGOCD_BOOT --> GITOPS_WAVE --> VAULT_MANUAL --> SEED_JOB
```

---

## 7. Network Traffic Map

*Sources: `platform/manifests-chart/templates/vault-network-policy.yaml`, `platform/secret-store-chart/templates/network-policy.yaml`, `platform/root-chart/templates/application-istio-ingress.yaml`, `examples/secret-consumer/deployment.yaml`, `services/.../cmd/secret-runtime/vault.go:newVaultClient`, `services/.../cmd/oauth-svid-as/main.go:loadConfig`*

```mermaid
graph LR
    INTERNET([External Client])
    METALVIP["MetalLB VIP\n192.168.10.20\n:80 :443"]
    IGRESS["istio-ingressgateway\nGateway + VirtualService"]
    PAYMENTSAPI["payments-api\nprod-payments:8080\nIstio envoy sidecar"]
    SECRETSYNC["secret-sync sidecar\n[Istio port 8443 EXCLUDED]"]
    SPIFFECSI["SPIFFE CSI socket\nunix:///spiffe-workload-api/socket"]
    OAUTH["oauth-svid-as\nsecret-store:8443\ngo-spiffe mTLS"]
    API["secret-store-api\nsecret-store:8443\ngo-spiffe mTLS + JWT"]
    PGPROXY["postgres mTLS proxy\nsecret-store:15432\nmTLS → Unix socket"]
    PGDB["postgres\n127.0.0.1:5432\nno external access"]
    VAULT["vault\nvault:8200\nTLS 1.3 + cert-auth"]
    PROM["prometheus\nmonitoring:9090"]

    INTERNET -->|HTTPS 443| METALVIP
    METALVIP --> IGRESS
    IGRESS -->|Istio mTLS via envoy| PAYMENTSAPI

    PAYMENTSAPI -->|reads env after sidecar fills it| PAYMENTSAPI

    SECRETSYNC -->|fetch SVID| SPIFFECSI

    SECRETSYNC -->|"direct mTLS TCP :8443\nno Istio interception\ngrant_type=client_credentials"| OAUTH

    SECRETSYNC -->|"Istio mTLS envoy\nGET /v1/secrets/{path}\nBearer JWT"| API

    API -->|"mTLS proxy\nUnix socket"| PGPROXY
    PGPROXY --> PGDB

    API -->|"TLS 1.3 mTLS\nSPIFFE SVID\nPOST /v1/auth/cert/login\nPOST /v1/transit/decrypt"| VAULT

    OAUTH -->|"Vault cert-auth\nmTLS (SPIFFE SVID)"| VAULT

    PROM -.->|scrape metrics| PAYMENTSAPI
    PROM -.->|scrape metrics| VAULT
    PROM -.->|scrape metrics| API

    style SECRETSYNC fill:#f9a,stroke:#c00
    style OAUTH fill:#adf,stroke:#06c
    style API fill:#adf,stroke:#06c
    style VAULT fill:#fda,stroke:#c60
    style PGDB fill:#dfd,stroke:#060
```

---

## 8. PostgreSQL Schema (from live migration code)

*Source: `services/secret-platform/cmd/secret-runtime/server.go:migrateDatabase`*

```mermaid
erDiagram
    secret_entries {
        BIGSERIAL id PK
        TEXT tenant
        TEXT environment
        TEXT app
        TEXT name
        TEXT status "active | deleted"
        TEXT owner_principal "SPIFFE ID of writer"
        JSONB labels
        TIMESTAMPTZ created_at
        TIMESTAMPTZ updated_at
        TIMESTAMPTZ deleted_at "nullable"
    }

    secret_versions {
        BIGSERIAL id PK
        BIGINT secret_entry_id FK
        INTEGER version
        BYTEA ciphertext "AES-256-GCM encrypted"
        TEXT wrapped_dek "Vault transit ciphertext"
        BYTEA nonce "12-byte random"
        JSONB aad_json "tenant+env+app+name+version"
        TEXT transit_key_name
        INTEGER transit_key_version
        TEXT created_by "SPIFFE ID"
        BIGINT previous_version_id FK "nullable, for rotation chain"
        TEXT rotation_reason
        TEXT rewrapped_by "SPIFFE ID of rotator"
        TIMESTAMPTZ rotated_at "nullable"
        TIMESTAMPTZ created_at
    }

    secret_access_log {
        BIGSERIAL id PK
        BIGINT secret_version_id FK "nullable"
        TEXT caller_spiffe_id
        TEXT token_jti "JWT ID for correlation"
        TEXT action "read | write | rotate"
        TEXT decision "allow | deny"
        TEXT reason "denial reason code"
        TIMESTAMPTZ created_at
    }

    secret_entries ||--o{ secret_versions : "has versions"
    secret_versions ||--o{ secret_access_log : "access logged"
    secret_versions }o--o| secret_versions : "rotation chain"
```
