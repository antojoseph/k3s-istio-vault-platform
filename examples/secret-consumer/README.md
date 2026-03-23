# Sample Secret Consumer

This example deploys a workload into `run-payments-demo` and retrieves a static secret from the Secret Store API through a dedicated sidecar that uses SPIFFE mTLS plus a cert-bound run token from `execution-broker`.

## Assumptions

- The `secret-store` namespace exists and the platform charts are healthy.
- [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh) has been run.
- SPIRE, the Secret Store API, the execution broker, and the management issuer are healthy.
- The Secret Store seed job has already written the sample secret.

## Apply

```sh
CLUSTER_NAME=docker-platform-hardened \
sh examples/secret-consumer/render.sh --apply
```

## Cleanup

```sh
CLUSTER_NAME=docker-platform-hardened \
sh examples/secret-consumer/render.sh --cleanup
```

## Notes

- The base manifest intentionally does not ship with a real `secret-runtime` tag. For `k3d`, `bootstrap/k3d-up.sh` writes the generated immutable image refs to `bootstrap/.k3d/<cluster>/local-images.env`, and `render.sh` uses that file when `CLUSTER_NAME` is set.
- The example includes controller jobs in `secret-store` that create the run namespace and service account, register the run, and clean it up afterward.
- The pod runs with Istio sidecar injection enabled and relies on Istio CNI so it can stay inside the namespace's `restricted` Pod Security profile.
- `automountServiceAccountToken` is disabled. The pod gets its workload identity from SPIRE through the `csi.spiffe.io` volume mounted at `/spiffe-workload-api`.
- The sample workload manifests no longer create the namespace or service account directly; `render.sh --apply` waits for the controller start job to create them first.
- The `secret-sync` sidecar requests a short-lived cert-bound run token from `execution-broker`, then fetches the secret from `secret-store-api`, and writes `/run/secrets/app.env` into an in-memory volume.
- The main container waits for the secret file before starting the HTTP server. No Kubernetes `Secret` object is created for the application secret.
- `render.sh --cleanup` waits for the controller cleanup job to revoke the run registration and fully remove the run namespace before it exits.
- On the `k3d` profile, test the ingress with `curl -H 'Host: payments.internal.example.com' http://127.0.0.1:8080/`.
