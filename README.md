# k3s + Istio + Vault Platform

This repository bootstraps either a self-hosted production-style `k3s` cluster or a Docker-native `k3d` cluster with:

- `k3s` HA control plane with embedded etcd
- `k3d` for running the same platform stack inside Docker
- `kube-vip` for the Kubernetes API VIP
- `Argo CD` for GitOps
- `Cilium` as the CNI
- `MetalLB` for service `LoadBalancer` VIPs
- `cert-manager` for internal PKI automation
- `Istio` in sidecar mode
- `Vault` with HA Raft storage and the Agent Injector

The layout is opinionated toward a single-site cluster with three control-plane nodes and at least five workers.

## Layout

- `bootstrap/` holds the scripts and templates used before Argo CD takes over.
- `platform/root-chart/` is the app-of-apps chart rendered by the bootstrap root application.
- `platform/manifests-chart/` contains local platform resources such as default service accounts and internal PKI.
- `platform/metallb-resources-chart/` contains the `IPAddressPool` and `L2Advertisement`.
- `platform/istio-security-chart/` contains the mesh-wide mTLS policy.
- `platform/vault/` contains Vault bootstrap scripts and example policies.
- `examples/` contains a sample workload that consumes a secret through the Vault Agent Injector.
- `docs/` contains architecture and operations notes.

## Quick Start

Prerequisites on the admin workstation: `kubectl`, `helm`, and `envsubst`.

### Host `k3s`

1. Copy [bootstrap/cluster.env.example](/Users/fork/live/bootstrap/cluster.env.example) to `bootstrap/cluster.env` and fill in the site-specific values.
2. Run [bootstrap/install-k3s-server.sh](/Users/fork/live/bootstrap/install-k3s-server.sh) on the first server with `init`.
3. Run [bootstrap/install-kube-vip-manifest.sh](/Users/fork/live/bootstrap/install-kube-vip-manifest.sh) on that first server.
4. Join the remaining control-plane and worker nodes with [bootstrap/install-k3s-server.sh](/Users/fork/live/bootstrap/install-k3s-server.sh) and [bootstrap/install-k3s-agent.sh](/Users/fork/live/bootstrap/install-k3s-agent.sh).
5. From an admin workstation, run [bootstrap/bootstrap-cilium.sh](/Users/fork/live/bootstrap/bootstrap-cilium.sh).
6. From an admin workstation, run [bootstrap/bootstrap-argocd.sh](/Users/fork/live/bootstrap/bootstrap-argocd.sh).
7. After Vault is healthy, initialize and configure it with the assets in [platform/vault](/Users/fork/live/platform/vault).

### Docker `k3d`

1. Copy [bootstrap/k3d.env.example](/Users/fork/live/bootstrap/k3d.env.example) to `bootstrap/k3d.env` and fill in the repo URL and token.
2. Install `docker` and `k3d`.
3. Run [bootstrap/k3d-up.sh](/Users/fork/live/bootstrap/k3d-up.sh).
4. After Vault is healthy, initialize and configure it with the assets in [platform/vault](/Users/fork/live/platform/vault).
5. Delete the Docker cluster with [bootstrap/k3d-down.sh](/Users/fork/live/bootstrap/k3d-down.sh) when you are done.

## Notes

- The default Kubernetes version is pinned to `v1.33.7+k3s1` to stay inside the documented support windows for the main control-plane add-ons in this stack.
- Cilium is bootstrapped outside Argo CD because `k3s` is installed with Flannel disabled and Argo CD itself needs a functioning CNI before GitOps can start.
- The `k3d` profile is intentionally lighter than the host profile: it disables MetalLB, scales Argo CD and cert-manager down, and uses three Vault replicas by default.
- The repo bootstraps an internal CA for Vault TLS. Replace it with your organization PKI before internet-facing or regulated production use.
- The sample Vault consumer under [examples/secret-consumer](/Users/fork/live/examples/secret-consumer) is intentionally narrow and should be cloned per workload namespace.
