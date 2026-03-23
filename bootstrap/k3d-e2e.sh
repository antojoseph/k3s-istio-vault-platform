#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)
ENV_FILE=${ENV_FILE:-"$SCRIPT_DIR/k3d.env"}
LOCAL_IMAGE_HELPERS=${LOCAL_IMAGE_HELPERS:-"$SCRIPT_DIR/local-images.sh"}
SERVICE_ROOT=${SERVICE_ROOT:-"$REPO_ROOT/services/secret-platform"}
STATE_ROOT=${STATE_ROOT:-"$SCRIPT_DIR/.k3d"}
RUN_NAMESPACE=${RUN_NAMESPACE:-run-payments-demo}
RUN_DEPLOYMENT=${RUN_DEPLOYMENT:-payments-api}
INGRESS_HOST=${INGRESS_HOST:-payments.internal.example.com}
INGRESS_URL=${INGRESS_URL:-http://127.0.0.1:8080/}
TIMEOUT=${K3D_E2E_TIMEOUT:-5m}

cleanup_needed=0

cleanup() {
  status=$?
  trap - EXIT HUP INT TERM
  if [ "${cleanup_needed}" -eq 1 ]; then
    echo "cleaning up sample run"
    if ! CLUSTER_NAME="$CLUSTER_NAME" \
      SECRET_RUNTIME_IMAGE_REPOSITORY="$SECRET_RUNTIME_IMAGE_REPOSITORY" \
      SECRET_RUNTIME_IMAGE_TAG="$SECRET_RUNTIME_IMAGE_TAG" \
      sh "$REPO_ROOT/examples/secret-consumer/render.sh" --cleanup; then
      echo "sample cleanup failed" >&2
      if [ "$status" -eq 0 ]; then
        status=1
      fi
    fi
  fi
  exit "$status"
}

trap cleanup EXIT HUP INT TERM

require_command() {
  command -v "$1" >/dev/null 2>&1 || {
    echo "$1 is required" >&2
    exit 1
  }
}

wait_rollout() {
  namespace=$1
  resource=$2
  kubectl -n "$namespace" rollout status "$resource" --timeout="$TIMEOUT"
}

wait_application_healthy() {
  app=$1
  attempts=60
  while [ "$attempts" -gt 0 ]; do
    health=$(kubectl -n argocd get application "$app" -o jsonpath='{.status.health.status}' 2>/dev/null || true)
    sync=$(kubectl -n argocd get application "$app" -o jsonpath='{.status.sync.status}' 2>/dev/null || true)
    if [ "$health" = "Healthy" ] && [ "$sync" = "Synced" ]; then
      return 0
    fi
    attempts=$((attempts - 1))
    sleep 5
  done
  echo "application $app did not become Healthy/Synced" >&2
  kubectl -n argocd get application "$app" -o wide || true
  return 1
}

retry_ingress_check() {
  attempts=30
  while [ "$attempts" -gt 0 ]; do
    if response=$(curl -fsS -H "Host: $INGRESS_HOST" "$INGRESS_URL" 2>/dev/null); then
      case "$response" in
        *"service=payments-api"*"username=payments-api"*|*"username=payments-api"*"service=payments-api"*)
          printf '%s\n' "$response"
          return 0
          ;;
      esac
    fi
    attempts=$((attempts - 1))
    sleep 5
  done
  echo "ingress check failed for $INGRESS_URL" >&2
  return 1
}

detect_cluster_name() {
  if [ -n "${CLUSTER_NAME:-}" ]; then
    return
  fi

  if [ -f "$ENV_FILE" ]; then
    set -a
    # shellcheck disable=SC1090
    . "$ENV_FILE"
    set +a
  fi
  if [ -n "${CLUSTER_NAME:-}" ]; then
    return
  fi

  current_context=$(kubectl config current-context 2>/dev/null || true)
  case "$current_context" in
    k3d-*)
      CLUSTER_NAME=${current_context#k3d-}
      export CLUSTER_NAME
      return
      ;;
  esac

  if [ -d "$STATE_ROOT" ]; then
    state_dirs=$(find "$STATE_ROOT" -mindepth 1 -maxdepth 1 -type d | sort)
    if [ "$(printf '%s\n' "$state_dirs" | sed '/^$/d' | wc -l | tr -d ' ')" = "1" ]; then
      CLUSTER_NAME=$(basename "$(printf '%s\n' "$state_dirs" | head -n1)")
      export CLUSTER_NAME
      return
    fi
  fi

  echo "unable to determine CLUSTER_NAME" >&2
  exit 1
}

vault_status_json() {
  kubectl -n vault exec vault-0 -- sh -lc '
    set +e
    export VAULT_ADDR=https://vault-0.vault-internal.vault.svc.cluster.local:8200
    export VAULT_CACERT=/vault/userconfig/tls/ca.crt
    vault status -format=json
    exit 0
  '
}

unseal_vault_pod() {
  pod=$1
  key=$2
  printf '%s\n' "$key" | kubectl -n vault exec -i "$pod" -- env POD_NAME="$pod" sh -lc '
    set -eu
    read -r unseal_key
    export VAULT_ADDR="https://${POD_NAME}.vault-internal.vault.svc.cluster.local:8200"
    export VAULT_CACERT=/vault/userconfig/tls/ca.crt
    vault operator unseal "$unseal_key" >/dev/null
  '
}

require_command docker
require_command k3d
require_command kubectl
require_command jq
require_command curl

detect_cluster_name
CONTEXT="k3d-$CLUSTER_NAME"
current_context=$(kubectl config current-context 2>/dev/null || true)
if [ "$current_context" != "$CONTEXT" ]; then
  kubectl config use-context "$CONTEXT" >/dev/null
fi

STATE_DIR="$STATE_ROOT/$CLUSTER_NAME"
VAULT_INIT_FILE="$STATE_DIR/vault-init.json"
[ -d "$STATE_DIR" ] || {
  echo "missing cluster state directory: $STATE_DIR" >&2
  exit 1
}
[ -f "$VAULT_INIT_FILE" ] || {
  echo "missing vault init file: $VAULT_INIT_FILE" >&2
  exit 1
}

. "$LOCAL_IMAGE_HELPERS"
: "${SECRET_RUNTIME_IMAGE_REPOSITORY:=codex/secret-runtime}"
: "${SECRET_RUNTIME_IMAGE_TAG:=$(generate_local_image_tag)}"
export SECRET_RUNTIME_IMAGE_REPOSITORY
export SECRET_RUNTIME_IMAGE_TAG

echo "using cluster $CLUSTER_NAME"
echo "building ${SECRET_RUNTIME_IMAGE_REPOSITORY}:${SECRET_RUNTIME_IMAGE_TAG}"
docker build -f "$SERVICE_ROOT/Dockerfile.secret-runtime" -t "${SECRET_RUNTIME_IMAGE_REPOSITORY}:${SECRET_RUNTIME_IMAGE_TAG}" "$SERVICE_ROOT"
k3d image import -c "$CLUSTER_NAME" "${SECRET_RUNTIME_IMAGE_REPOSITORY}:${SECRET_RUNTIME_IMAGE_TAG}"

kubectl version --request-timeout=10s >/dev/null
wait_application_healthy platform-root
wait_application_healthy spire
wait_application_healthy vault
wait_application_healthy secret-store

wait_rollout spire-server statefulset/spire-server
wait_rollout vault statefulset/vault
wait_rollout secret-store statefulset/secret-store-postgres
wait_rollout secret-store deployment/oauth-svid-as
wait_rollout secret-store deployment/execution-broker
wait_rollout secret-store deployment/secret-store-api

status_json=$(vault_status_json)
initialized=$(printf '%s\n' "$status_json" | jq -r '.initialized')
sealed=$(printf '%s\n' "$status_json" | jq -r '.sealed')
[ "$initialized" = "true" ] || {
  echo "vault is not initialized; use the bootstrap flow before running this check" >&2
  exit 1
}

if [ "$sealed" = "true" ]; then
  threshold=$(jq -r '.unseal_threshold' "$VAULT_INIT_FILE")
  pod_names=$(kubectl -n vault get pods -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | grep '^vault-' | sort)
  printf '%s\n' "$pod_names" | while IFS= read -r pod; do
    [ -n "$pod" ] || continue
    index=0
    while [ "$index" -lt "$threshold" ]; do
      key=$(jq -r ".unseal_keys_b64[$index]" "$VAULT_INIT_FILE")
      unseal_vault_pod "$pod" "$key"
      index=$((index + 1))
    done
  done
fi

ROOT_TOKEN=$(jq -r '.root_token' "$VAULT_INIT_FILE")
VAULT_TOKEN="$ROOT_TOKEN" "$REPO_ROOT/platform/vault/bootstrap/configure-vault.sh"

wait_rollout secret-store deployment/oauth-svid-as
wait_rollout secret-store deployment/execution-broker
wait_rollout secret-store deployment/secret-store-api

cleanup_needed=1
CLUSTER_NAME="$CLUSTER_NAME" \
  SECRET_RUNTIME_IMAGE_REPOSITORY="$SECRET_RUNTIME_IMAGE_REPOSITORY" \
  SECRET_RUNTIME_IMAGE_TAG="$SECRET_RUNTIME_IMAGE_TAG" \
  sh "$REPO_ROOT/examples/secret-consumer/render.sh" --apply

kubectl -n "$RUN_NAMESPACE" rollout status "deployment/$RUN_DEPLOYMENT" --timeout="$TIMEOUT"
retry_ingress_check

CLUSTER_NAME="$CLUSTER_NAME" \
  SECRET_RUNTIME_IMAGE_REPOSITORY="$SECRET_RUNTIME_IMAGE_REPOSITORY" \
  SECRET_RUNTIME_IMAGE_TAG="$SECRET_RUNTIME_IMAGE_TAG" \
  sh "$REPO_ROOT/examples/secret-consumer/render.sh" --cleanup
cleanup_needed=0

if kubectl get namespace "$RUN_NAMESPACE" >/dev/null 2>&1; then
  echo "run namespace $RUN_NAMESPACE still exists after cleanup" >&2
  exit 1
fi

echo "k3d end-to-end validation succeeded for $CLUSTER_NAME"
