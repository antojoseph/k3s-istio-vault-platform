# Sample Secret Consumer

This example deploys a workload into `prod-payments` and retrieves a static secret from Vault using Kubernetes auth in an init container.

## Assumptions

- The `prod-payments` namespace already exists from the platform root chart.
- [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh) has been run.
- Vault is reachable at `https://vault.vault.svc:8200`.

## Apply

```sh
kubectl apply -k examples/secret-consumer
```

## Notes

- The sample sets `sidecar.istio.io/inject: "false"` so it can run under the namespace's `restricted` Pod Security policy without Istio CNI. North-south traffic still flows through Istio ingress.
- The init container logs into Vault with the pod's service-account token, writes `/vault/secrets/app.env`, and exits before the app starts.
- The manifest uses `VAULT_SKIP_VERIFY=true` only to avoid duplicating the internal CA into the application namespace. Replace this with a trusted CA bundle before production use.
- On the `k3d` profile, test the ingress with `curl -H 'Host: payments.internal.example.com' http://127.0.0.1:8080/`.
