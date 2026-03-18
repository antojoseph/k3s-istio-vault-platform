# k3s + Istio + Vault + SPIRE Secret Platform

This repository bootstraps either a self-hosted production-style `k3s` cluster or a Docker-native `k3d` cluster with:

- `k3s` HA control plane with embedded etcd
- `k3d` for running the same platform stack inside Docker
- `kube-vip` for the Kubernetes API VIP
- `Argo CD` for GitOps
- `Cilium` as the CNI
- `MetalLB` for service `LoadBalancer` VIPs
- `cert-manager` for internal PKI automation
- `Istio` in sidecar mode
- `SPIRE` for SPIFFE workload identity
- `Vault` with HA Raft storage and Transit
- a local `Secret Store API` backed by `Postgres`
- a local OAuth token service that issues cert-bound tokens to SPIFFE-authenticated workloads

The layout is opinionated toward a single-site cluster with three control-plane nodes and at least five workers.

## Layout

- `bootstrap/` holds the scripts and templates used before Argo CD takes over.
- `platform/root-chart/` is the app-of-apps chart rendered by the bootstrap root application.
- `platform/manifests-chart/` contains local platform resources such as default service accounts and internal PKI.
- `platform/secret-store-chart/` deploys Postgres, the OAuth SVID AS, the Secret Store API, and the seed job.
- `platform/vault/` contains Vault bootstrap scripts and Transit policies.
- `services/secret-platform/` contains the Go services and local Dockerfiles for the OAuth and Secret Store runtimes.
- `examples/` contains a sample workload that consumes a secret through the Secret Store API.
- `docs/` contains architecture and operations notes.

## Quick Start

Prerequisites on the admin workstation: `kubectl`, `helm`, `envsubst`, and for `k3d`, `docker`.

### Host `k3s`

1. Copy [bootstrap/cluster.env.example](/Users/fork/live/bootstrap/cluster.env.example) to `bootstrap/cluster.env` and fill in the site-specific values.
2. Run [bootstrap/install-k3s-server.sh](/Users/fork/live/bootstrap/install-k3s-server.sh) on the first server with `init`.
3. Run [bootstrap/install-kube-vip-manifest.sh](/Users/fork/live/bootstrap/install-kube-vip-manifest.sh) on that first server.
4. Join the remaining control-plane and worker nodes with [bootstrap/install-k3s-server.sh](/Users/fork/live/bootstrap/install-k3s-server.sh) and [bootstrap/install-k3s-agent.sh](/Users/fork/live/bootstrap/install-k3s-agent.sh).
5. From an admin workstation, run [bootstrap/bootstrap-cilium.sh](/Users/fork/live/bootstrap/bootstrap-cilium.sh).
6. From an admin workstation, run [bootstrap/bootstrap-argocd.sh](/Users/fork/live/bootstrap/bootstrap-argocd.sh).
7. Wait for `spire`, `vault`, and `secret-store` to become healthy in Argo CD.
8. Initialize and unseal Vault, then run [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh).

### Docker `k3d`

1. Copy [bootstrap/k3d.env.example](/Users/fork/live/bootstrap/k3d.env.example) to `bootstrap/k3d.env` and fill in the repo URL and revision.
2. Run [bootstrap/k3d-up.sh](/Users/fork/live/bootstrap/k3d-up.sh).
3. Wait for `spire`, `vault`, and `secret-store` to become healthy in Argo CD.
4. Initialize and unseal Vault, then run [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh).
5. Delete the Docker cluster with [bootstrap/k3d-down.sh](/Users/fork/live/bootstrap/k3d-down.sh) when you are done.

## Notes

- The `k3d` bootstrap builds the local `codex/oauth-svid-as:dev`, `codex/secret-runtime:dev`, and `codex/vault-softhsm:dev` images and imports them into the cluster automatically.
- Vault is no longer the consumer-facing secret store. Runtime secret reads go through the `Secret Store API`, which stores ciphertext in Postgres and uses Vault Transit only for DEK wrap and unwrap operations.
- The Secret Store runtime now fetches the OAuth issuer JWKS over pinned SPIFFE mTLS instead of mounting a static verifier key, and the chart generates the Postgres password and OAuth signing key on first install if they do not already exist.
- The sample workload under [examples/secret-consumer](/Users/fork/live/examples/secret-consumer) uses a SPIFFE CSI volume, mTLS to the OAuth and Secret Store services, and a tmpfs secret volume.
- The Docker profile uses a SoftHSM-capable Vault image, but Vault still runs with the software seal in this repo because PKCS#11 sealing is not available in Vault OSS. External KMS or HSM integration remains a production follow-up if you need literal KEKs rooted outside the cluster.
