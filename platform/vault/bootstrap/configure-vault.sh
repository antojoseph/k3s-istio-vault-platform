#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../../.." && pwd)
POLICY_FILE=${POLICY_FILE:-"$REPO_ROOT/platform/vault/policies/prod-payments-payments-api.hcl"}
VAULT_TOKEN=${VAULT_TOKEN:-}

command -v kubectl >/dev/null 2>&1 || {
  echo "kubectl is required" >&2
  exit 1
}

[ -n "$VAULT_TOKEN" ] || {
  echo "VAULT_TOKEN is required" >&2
  exit 1
}

TOKEN_REVIEW_JWT=$(kubectl -n vault create token vault --duration=24h)
KUBE_HOST=${KUBE_HOST:-https://kubernetes.default.svc:443}
KUBE_CA_CERT=$(mktemp)
trap 'rm -f "$KUBE_CA_CERT"' EXIT HUP INT TERM

if echo YQo= | base64 --decode >/dev/null 2>&1; then
  kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 --decode > "$KUBE_CA_CERT"
else
  kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -D > "$KUBE_CA_CERT"
fi

KUBE_CA_CERT_B64=$(base64 < "$KUBE_CA_CERT" | tr -d '\n')
POLICY_B64=$(base64 < "$POLICY_FILE" | tr -d '\n')

kubectl -n vault exec vault-0 -- sh -lc "
  export VAULT_ADDR=https://vault-0.vault-internal.vault.svc.cluster.local:8200
  export VAULT_CACERT=/vault/userconfig/tls/ca.crt
  export VAULT_TOKEN='${VAULT_TOKEN}'
  echo '${KUBE_CA_CERT_B64}' | base64 -d > /tmp/kube-ca.crt
  echo '${POLICY_B64}' | base64 -d > /tmp/prod-payments-payments-api.hcl

  vault auth enable kubernetes || true

  vault write auth/kubernetes/config \
    kubernetes_host='${KUBE_HOST}' \
    kubernetes_ca_cert=@/tmp/kube-ca.crt \
    token_reviewer_jwt='${TOKEN_REVIEW_JWT}'

  vault secrets enable -path=kv-prod kv-v2 || true
  vault secrets enable -path=kv-stage kv-v2 || true
  vault secrets enable -path=kv-dev kv-v2 || true

  vault policy write prod-payments-payments-api /tmp/prod-payments-payments-api.hcl

  vault write auth/kubernetes/role/prod-payments-payments-api \
    bound_service_account_names='payments-api' \
    bound_service_account_namespaces='prod-payments' \
    token_policies='prod-payments-payments-api' \
    ttl='1h'

  vault kv put kv-prod/payments/api/app \
    APP_USERNAME='payments-api' \
    APP_PASSWORD='replace-me-before-production'
"
