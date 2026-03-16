# Vault Bootstrap

This directory contains the day-0 assets needed after the Vault StatefulSet is healthy.

## Bootstrap Order

1. Wait for the `vault` application in Argo CD to become healthy.
2. Initialize the cluster manually and store the recovery material outside Kubernetes.
3. Unseal the Vault pods.
4. Run [platform/vault/bootstrap/configure-vault.sh](/Users/fork/live/platform/vault/bootstrap/configure-vault.sh) from an admin workstation.

## Manual Initialization

The StatefulSet is deployed with Raft and TLS. Initialize only once against `vault-0`.

```sh
kubectl -n vault exec vault-0 -- sh -lc '
  export VAULT_ADDR=https://vault-0.vault-internal.vault.svc.cluster.local:8200
  export VAULT_CACERT=/vault/userconfig/tls/ca.crt
  vault operator init
'
```

Unseal each pod with the threshold number of keys. For example:

```sh
kubectl -n vault exec vault-0 -- sh -lc '
  export VAULT_ADDR=https://vault-0.vault-internal.vault.svc.cluster.local:8200
  export VAULT_CACERT=/vault/userconfig/tls/ca.crt
  vault operator unseal
'
```

## Production Follow-Up

- Replace the bootstrap self-signed CA in [platform/manifests-chart/templates/internal-pki.yaml](/Users/fork/live/platform/manifests-chart/templates/internal-pki.yaml) with your organization PKI before go-live.
- Add an HSM-backed `seal` stanza if you are running Vault Enterprise with PKCS#11.
- Create snapshots of the Raft storage on a schedule and test restores into an isolated cluster.
