# Operations Notes

## Day-0 Tasks

- Copy `bootstrap/cluster.env.example` to `bootstrap/cluster.env` and set the site values.
- Label at least five worker nodes with `platform.codex.io/vault-node=true` if you later add Vault node selectors.
- Label at least two worker nodes with `platform.codex.io/ingress-node=true` if you later add ingress node selectors.
- Replace `payments.internal.example.com` in the example workload before exposing it.

## Bootstrap Order

1. Install the first `k3s` server with `bootstrap/install-k3s-server.sh init`.
2. Render `kube-vip` to `/var/lib/rancher/k3s/server/manifests/kube-vip.yaml`.
3. Join the other server nodes and worker nodes.
4. Bootstrap Cilium.
5. Bootstrap Argo CD.
6. Initialize and configure Vault.

## Docker Profile

- Copy `bootstrap/k3d.env.example` to `bootstrap/k3d.env`.
- Run `bootstrap/k3d-up.sh` to create the `k3d` cluster, install Cilium, and bootstrap Argo CD.
- Use `bootstrap/k3d-down.sh` to remove the Docker cluster.

## Restore Guidance

- Restore Kubernetes first from the control-plane snapshot path used by your `k3s` backup workflow.
- Restore Vault from a Raft snapshot into an isolated cluster before attempting an in-place recovery.
- Reconcile Argo CD last so that the cluster state returns to the declared Git state.
