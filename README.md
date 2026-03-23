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

## Docs

- [docs/current-state.md](/Users/fork/live/docs/current-state.md): what is implemented today, what was changed, what was validated, and what remains manual
- [docs/architecture.md](/Users/fork/live/docs/architecture.md): runtime topology, secret flows, trust boundaries, and storage model
- [docs/operations.md](/Users/fork/live/docs/operations.md): bootstrap order, Vault day-0 guidance, and restore notes
- [docs/k3d.md](/Users/fork/live/docs/k3d.md): Docker-profile behavior and limits

## Prerequisites

Admin workstation:

- `kubectl`
- `helm`
- `envsubst`
- `jq` for the documented Vault init/unseal flow
- `docker` and `k3d` for the Docker profile

Host `k3s` profile:

- the repo, or at least `bootstrap/`, must be available on every node where you run the install scripts
- outbound access from each node to `https://get.k3s.io`
- a container registry reachable by the cluster for `oauth-svid-as` and `secret-runtime`

## Before You Start

1. Decide which profile you want:
   - `k3d` for local development or CI
   - host `k3s` for a real multi-node cluster
2. Decide where Argo CD will read GitOps state from. The bootstrap scripts point Argo at `GITOPS_REPO_URL`, but they do not create Argo repository credentials.
3. If `GITOPS_REPO_URL` is private, plan to add an Argo repository secret after Argo is installed. Argo will reconcile automatically once credentials exist.
4. Keep Vault init output outside Kubernetes. The repo does not automate Vault initialization, unseal, or recovery-key custody.

Manual Vault init and unseal are acceptable for initial bootstrap in this repo. They are not the recommended long-term operating mode for production. If you need faster recovery and less operator handling, plan to move to an external KMS/HSM-backed auto-unseal configuration through `vault.sealConfig`.

For a private HTTPS Git repository, add repo credentials after Argo is up:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: gitops-repo
  namespace: argocd
  labels:
    argocd.argoproj.io/secret-type: repository
stringData:
  type: git
  url: https://github.com/<owner>/<repo>.git
  username: <github-username>
  password: <github-token>
```

Apply it with:

```sh
kubectl -n argocd apply -f gitops-repo-secret.yaml
```

## End-to-End: Docker `k3d`

1. Copy the example environment file and edit it.

```sh
cp bootstrap/k3d.env.example bootstrap/k3d.env
```

Set at least:

- `CLUSTER_NAME`
- `K3S_TOKEN`
- `GITOPS_REPO_URL`
- `GITOPS_TARGET_REVISION`

Keep the local repositories as `codex/oauth-svid-as`, `codex/secret-runtime`, and `codex/vault-softhsm` unless you also change [build-local-images.sh](/Users/fork/live/bootstrap/build-local-images.sh). Leave the tag variables unset unless you want to force one explicit immutable tag for the build.

2. Create the cluster.

```sh
bootstrap/k3d-up.sh
```

The script:

- generates one immutable local image tag for this bootstrap run
- builds the OAuth, Secret Store runtime, and SoftHSM-capable Vault images with that tag
- creates the `k3d` cluster
- imports those images into the cluster
- bootstraps Cilium and Argo CD
- applies the root Argo application
- writes the exact image refs to `bootstrap/.k3d/<cluster>/local-images.env`

3. If `GITOPS_REPO_URL` is private, apply the Argo repository secret now.

4. Watch Argo converge.

```sh
kubectl -n argocd get applications
kubectl -n spire-server get pods
kubectl -n vault get pods
kubectl -n secret-store get pods
```

Wait for at least `spire`, `vault`, `secret-store`, and `platform-root` to become healthy.

5. Initialize Vault once and save the output outside the cluster.

This manual init step is normal for day-0 bootstrap.

```sh
kubectl -n vault exec vault-0 -- sh -lc '
  export VAULT_ADDR=https://vault-0.vault-internal.vault.svc.cluster.local:8200
  export VAULT_CACERT=/vault/userconfig/tls/ca.crt
  vault operator init -format=json
' > /tmp/vault-init.json
```

6. Unseal every Vault pod.

For bootstrap, manual unseal is acceptable. For steady-state production operations, prefer auto-unseal with an external KMS/HSM instead of repeating this process after restarts or disaster recovery.

Do not pass the unseal key as a shell command argument on shared systems. Enter it interactively when Vault prompts for it.

```sh
export VAULT_ROOT_TOKEN="$(jq -r '.root_token' /tmp/vault-init.json)"

for pod in $(kubectl -n vault get pods -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | grep '^vault-'); do
  kubectl -n vault exec -it "$pod" -- sh -lc "
    export VAULT_ADDR=https://${pod}.vault-internal.vault.svc.cluster.local:8200
    export VAULT_CACERT=/vault/userconfig/tls/ca.crt
    vault operator unseal
  "
done
```

Repeat the unseal command as many times as needed to satisfy the threshold.

7. Configure Vault for Transit, cert auth, audit devices, and the sample secret path.

```sh
VAULT_TOKEN="$VAULT_ROOT_TOKEN" platform/vault/bootstrap/configure-vault.sh
```

8. If the `secret-store-db-bootstrap` or `secret-store-seed` hook failed before Vault was configured, re-sync the `secret-store` Argo application after the command above. Otherwise continue.

9. Deploy the sample workload.

```sh
CLUSTER_NAME=<your-k3d-cluster> sh examples/secret-consumer/render.sh --apply
kubectl -n run-payments-demo rollout status deploy/payments-api --timeout=5m
```

10. Verify the secret flow through ingress.

```sh
curl -H 'Host: payments.internal.example.com' http://127.0.0.1:8080/
```

Expected output:

```text
service=payments-api
username=payments-api
```

Clean up the sample run when finished:

```sh
CLUSTER_NAME=<your-k3d-cluster> sh examples/secret-consumer/render.sh --cleanup
```

To validate the live `k3d` cluster end to end without recreating it, run:

```sh
CLUSTER_NAME=<your-k3d-cluster> bootstrap/k3d-e2e.sh
```

11. Tear the cluster down when finished.

```sh
bootstrap/k3d-down.sh
```

## End-to-End: Host `k3s`

1. Build and push the custom Secret Store images to a registry your cluster can pull from.

```sh
docker build -f services/secret-platform/Dockerfile.oauth \
  -t <registry>/oauth-svid-as:<tag> services/secret-platform
docker build -f services/secret-platform/Dockerfile.secret-runtime \
  -t <registry>/secret-runtime:<tag> services/secret-platform
docker push <registry>/oauth-svid-as:<tag>
docker push <registry>/secret-runtime:<tag>
```

2. Copy the example environment file and edit it.

```sh
cp bootstrap/cluster.env.example bootstrap/cluster.env
```

Set at least:

- `CLUSTER_NAME`
- `CLUSTER_DOMAIN`
- `K3S_VERSION`
- `K3S_TOKEN`
- `API_VIP`
- `API_INTERFACE`
- `GITOPS_REPO_URL`
- `GITOPS_TARGET_REVISION`
- `OAUTH_IMAGE_REPOSITORY`
- `OAUTH_IMAGE_TAG`
- `SECRET_RUNTIME_IMAGE_REPOSITORY`
- `SECRET_RUNTIME_IMAGE_TAG`
- `METALLB_POOL`
- `ISTIO_INGRESS_VIP`

3. On the first control-plane node, initialize `k3s`.

```sh
ENV_FILE=/path/to/bootstrap/cluster.env bootstrap/install-k3s-server.sh init
ENV_FILE=/path/to/bootstrap/cluster.env bootstrap/install-kube-vip-manifest.sh
```

4. On the remaining control-plane nodes, join them.

```sh
ENV_FILE=/path/to/bootstrap/cluster.env bootstrap/install-k3s-server.sh join
```

5. On every worker node, join them.

```sh
ENV_FILE=/path/to/bootstrap/cluster.env bootstrap/install-k3s-agent.sh
```

6. On your admin workstation, copy the kubeconfig from the first server and replace `127.0.0.1` with `API_VIP`.

Example source path on the server:

```text
/etc/rancher/k3s/k3s.yaml
```

Export the resulting kubeconfig before the remaining bootstrap steps.

7. Label nodes for ingress and Vault placement. The host profile expects explicit node labels, unlike the `k3d` profile.

```sh
kubectl label node <ingress-node> platform.codex.io/ingress-node=true
kubectl label node <vault-node-1> platform.codex.io/vault-node=true
kubectl label node <vault-node-2> platform.codex.io/vault-node=true
kubectl label node <vault-node-3> platform.codex.io/vault-node=true
kubectl label node <vault-node-4> platform.codex.io/vault-node=true
kubectl label node <vault-node-5> platform.codex.io/vault-node=true
```

Label at least as many distinct worker nodes as `vault.replicas`. The default host profile uses `5`.

8. From the admin workstation, bootstrap Cilium and Argo CD.

```sh
ENV_FILE=bootstrap/cluster.env bootstrap/bootstrap-cilium.sh
ENV_FILE=bootstrap/cluster.env bootstrap/bootstrap-argocd.sh
```

9. If `GITOPS_REPO_URL` is private, apply the Argo repository secret now.

10. Watch Argo converge.

```sh
kubectl -n argocd get applications
kubectl -n spire-server get pods
kubectl -n vault get pods
kubectl -n secret-store get pods
```

11. Initialize Vault, unseal every Vault pod, and configure Vault exactly as shown in the `k3d` flow above.

Use the same guidance as the Docker profile:

- manual init and unseal are acceptable for day-0 bootstrap
- keep the init output outside Kubernetes
- prefer KMS/HSM-backed auto-unseal for long-term production operations

12. If the `secret-store-db-bootstrap` or `secret-store-seed` hook failed before Vault was configured, re-sync the `secret-store` Argo application after `configure-vault.sh` finishes.

13. Deploy the sample workload.

```sh
SECRET_RUNTIME_IMAGE_REPOSITORY=<published-repo> \
SECRET_RUNTIME_IMAGE_TAG=<immutable-tag> \
sh examples/secret-consumer/render.sh --apply
kubectl -n run-payments-demo rollout status deploy/payments-api --timeout=5m
```

Clean up the sample run when finished:

```sh
SECRET_RUNTIME_IMAGE_REPOSITORY=<published-repo> \
SECRET_RUNTIME_IMAGE_TAG=<immutable-tag> \
sh examples/secret-consumer/render.sh --cleanup
```

14. Verify ingress through the Istio VIP.

```sh
curl -H 'Host: payments.internal.example.com' http://<ISTIO_INGRESS_VIP>/
```

## What Is Automated vs Manual

Automated:

- `k3d` image build and import for the local profile
- Cilium and Argo CD bootstrap
- Argo application reconciliation
- generation of the Postgres password and OAuth signing key on first install
- namespace creation, SPIRE, Secret Store, and sample-path policy wiring

Manual:

- editing `bootstrap/k3d.env` or `bootstrap/cluster.env`
- Argo repository credentials for a private GitOps repo
- Vault initialization and unseal
- running [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh)
- publishing custom images for the host `k3s` profile
- publishing those host-profile images under immutable tags
- adding an external KMS/HSM-backed Vault seal if you need KEKs rooted outside the cluster

## Notes

- The `k3d` bootstrap now generates a unique local tag for each run, builds the local images with that tag, imports them, and records the exact refs in `bootstrap/.k3d/<cluster>/local-images.env`.
- Vault is no longer the consumer-facing secret store. Runtime secret reads go through the `Secret Store API`, which stores ciphertext in Postgres and uses Vault Transit only for DEK wrap and unwrap operations.
- The Secret Store runtime now fetches the OAuth issuer JWKS over pinned SPIFFE mTLS instead of mounting a static verifier key, and the chart generates the Postgres password and OAuth signing key on first install if they do not already exist.
- The sample workload under [examples/secret-consumer](/Users/fork/live/examples/secret-consumer) should be rendered with [render.sh](/Users/fork/live/examples/secret-consumer/render.sh) so it uses the same immutable `secret-runtime` image tag as the cluster.
- The `secret-store-seed` job is an Argo PostSync hook. It can fail if Vault is still sealed or not yet configured; re-sync the `secret-store` application after Vault bootstrap if needed.
- The Docker profile uses a SoftHSM-capable Vault image, but Vault still runs with the software seal in this repo because PKCS#11 sealing is not available in Vault OSS. External KMS or HSM integration remains a production follow-up if you need literal KEKs rooted outside the cluster.
- Manual Vault init and unseal are documented here as bootstrap steps, not as the recommended steady-state production posture.
