# k3d Profile

This profile runs the platform stack inside Docker using `k3d`.

## What Changes

- `k3d` creates a single `k3s` server container and multiple agent containers.
- `kube-vip` and `MetalLB` are not used.
- Istio ingress is exposed through the `k3d` load balancer on host ports `8080` and `8443`.
- Vault is reduced to `3` replicas and uses the default `local-path` storage class.
- `bootstrap/k3d-up.sh` builds and imports the local `codex/oauth-svid-as:dev`, `codex/secret-runtime:dev`, and `codex/vault-softhsm:dev` images.

## Bootstrap

1. Copy `bootstrap/k3d.env.example` to `bootstrap/k3d.env`.
2. Set `GITOPS_REPO_URL` and `GITOPS_TARGET_REVISION`.
3. Run `bootstrap/k3d-up.sh`.
4. Wait for `spire`, `vault`, and `secret-store` to become healthy.
5. Initialize and unseal Vault.
6. Run `platform/vault/bootstrap/configure-vault.sh`.
7. Apply the example workload and smoke-test ingress.

## Smoke Test

After the example workload is applied, you can hit the ingress from the Docker host:

```sh
curl -H 'Host: payments.internal.example.com' http://127.0.0.1:8080/
```

## Limits

- This profile is for local or CI use, not for control-plane HA.
- Data stored in the cluster is only as durable as the Docker host and local `k3d` node volumes.
- The Secret Store chart generates the Postgres password and OAuth signing key on first install if those secrets do not already exist.
- Vault OSS in the Docker profile still uses the software seal. The `k3d` profile runs a SoftHSM-capable Vault image so the PKCS#11 seam is present, but `pkcs11` sealing still requires the Vault Enterprise HSM binary.
