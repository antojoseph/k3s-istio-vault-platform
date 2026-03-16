# Architecture

## Cluster Shape

- `3` control-plane nodes running `k3s` server with embedded etcd.
- `5` worker nodes for Vault, Istio ingress, and application workloads.
- `kube-vip` advertises a stable virtual IP for the Kubernetes API.
- `MetalLB` advertises service VIPs on the LAN.

## Control Plane

- `k3s` runs with `traefik`, `servicelb`, Flannel, and the built-in network-policy controller disabled.
- `Cilium` supplies pod networking and service routing.
- `Argo CD` manages the platform applications after day-0 bootstrap.

## Security Layers

- `Istio` enforces mesh mTLS through a root-namespace `PeerAuthentication` set to `STRICT`.
- `Vault` stays out of the mesh and keeps its own TLS boundary.
- Default service accounts in application namespaces have token automount disabled.
- Application workloads use dedicated service accounts and Vault Kubernetes auth roles.

## Secret Flow

1. A workload in a mesh-enabled namespace starts with a dedicated service account.
2. The Vault Agent Injector authenticates that pod with Kubernetes auth.
3. Vault checks the mapped role and policy, then returns only the permitted KV path.
4. The agent renders the secret into `/vault/secrets` before the application starts.

