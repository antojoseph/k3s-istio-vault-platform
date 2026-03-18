#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../../.." && pwd)
POLICY_FILE=${POLICY_FILE:-"$REPO_ROOT/platform/vault/policies/secret-store-transit.hcl"}
VAULT_TOKEN=${VAULT_TOKEN:-}
VAULT_CA_CONFIGMAP_NAME=${VAULT_CA_CONFIGMAP_NAME:-vault-ca}
VAULT_CA_NAMESPACE_SELECTOR=${VAULT_CA_NAMESPACE_SELECTOR:-platform.codex.io/secret-consumers=true}
SPIRE_NAMESPACE=${SPIRE_NAMESPACE:-spire-server}
TRUST_DOMAIN=${TRUST_DOMAIN:-cluster.local}
VAULT_CERT_ROLE=${VAULT_CERT_ROLE:-secret-store-api}
VAULT_JWT_ROLE=${VAULT_JWT_ROLE:-secret-store-api}
VAULT_JWT_AUDIENCE=${VAULT_JWT_AUDIENCE:-vault}
SPIRE_OIDC_DISCOVERY_URL=${SPIRE_OIDC_DISCOVERY_URL:-https://spire-spiffe-oidc-discovery-provider.spire-server.svc.cluster.local}
TRANSIT_KEY_NAME=${TRANSIT_KEY_NAME:-payments-prod-api}
SECRET_STORE_SPIFFE_ID=${SECRET_STORE_SPIFFE_ID:-spiffe://$TRUST_DOMAIN/ns/secret-store/sa/secret-store-api}

command -v kubectl >/dev/null 2>&1 || {
  echo "kubectl is required" >&2
  exit 1
}

[ -n "$VAULT_TOKEN" ] || {
  echo "VAULT_TOKEN is required" >&2
  exit 1
}

VAULT_CA_CERT=$(mktemp)
SPIRE_BUNDLE=$(mktemp)
trap 'rm -f "$VAULT_CA_CERT" "$SPIRE_BUNDLE"' EXIT HUP INT TERM

if echo YQo= | base64 --decode >/dev/null 2>&1; then
  kubectl -n vault get secret vault-server-tls -o jsonpath='{.data.ca\.crt}' | base64 --decode > "$VAULT_CA_CERT"
else
  kubectl -n vault get secret vault-server-tls -o jsonpath='{.data.ca\.crt}' | base64 -D > "$VAULT_CA_CERT"
fi

POLICY_B64=$(base64 < "$POLICY_FILE" | tr -d '\n')

SPIRE_SERVER_POD=$(kubectl -n "$SPIRE_NAMESPACE" get pods -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | grep '^spire-server' | head -n1)
[ -n "$SPIRE_SERVER_POD" ] || {
  echo "unable to find a spire-server pod in namespace $SPIRE_NAMESPACE" >&2
  exit 1
}

kubectl -n "$SPIRE_NAMESPACE" exec "$SPIRE_SERVER_POD" -- /opt/spire/bin/spire-server bundle show -format pem > "$SPIRE_BUNDLE"
SPIRE_BUNDLE_B64=$(base64 < "$SPIRE_BUNDLE" | tr -d '\n')

{
  kubectl get ns -l "$VAULT_CA_NAMESPACE_SELECTOR" -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}'
  printf '%s\n' secret-store
} | sort -u | while IFS= read -r namespace; do
  [ -n "$namespace" ] || continue
  kubectl -n "$namespace" create configmap "$VAULT_CA_CONFIGMAP_NAME" \
    --from-file=ca.crt="$VAULT_CA_CERT" \
    --dry-run=client \
    -o yaml | kubectl apply -f -
done

kubectl -n vault exec vault-0 -- sh -lc "
  set -eu
  export VAULT_ADDR=https://vault-0.vault-internal.vault.svc.cluster.local:8200
  export VAULT_CACERT=/vault/userconfig/tls/ca.crt
  export VAULT_TOKEN='${VAULT_TOKEN}'
  echo '${POLICY_B64}' | base64 -d | sed 's/__TRANSIT_KEY_NAME__/${TRANSIT_KEY_NAME}/g' > /tmp/secret-store-transit.hcl
  echo '${SPIRE_BUNDLE_B64}' | base64 -d > /tmp/spire-bundle.pem

  vault secrets enable transit || true
  vault auth enable cert || true
  vault auth enable jwt || true

  vault policy write secret-store-transit /tmp/secret-store-transit.hcl

  vault read transit/keys/${TRANSIT_KEY_NAME} >/dev/null 2>&1 || \
    vault write -f transit/keys/${TRANSIT_KEY_NAME} type='aes256-gcm96'

  vault write auth/jwt/config \
    oidc_discovery_url='${SPIRE_OIDC_DISCOVERY_URL}' \
    oidc_discovery_ca_pem=@/tmp/spire-bundle.pem \
    default_role='${VAULT_JWT_ROLE}'

  vault write auth/jwt/role/${VAULT_JWT_ROLE} \
    role_type='jwt' \
    user_claim='sub' \
    bound_subject='${SECRET_STORE_SPIFFE_ID}' \
    bound_audiences='${VAULT_JWT_AUDIENCE}' \
    token_policies='secret-store-transit' \
    token_ttl='15m' \
    token_max_ttl='1h' \
    token_no_default_policy='true' \
    token_type='service'

  vault write auth/cert/certs/${VAULT_CERT_ROLE} \
    certificate=@/tmp/spire-bundle.pem \
    allowed_uri_sans='${SECRET_STORE_SPIFFE_ID}' \
    token_policies='secret-store-transit' \
    token_ttl='15m' \
    token_max_ttl='1h' \
    token_no_default_policy='true' \
    token_type='service'

  vault audit list | grep -q '^stdout/' || \
    vault audit enable -path=stdout file file_path='stdout'
  vault audit list | grep -q '^disk/' || \
    vault audit enable -path=disk file file_path='/vault/audit/audit.log' mode='0600'
"
