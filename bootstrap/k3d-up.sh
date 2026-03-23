#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ENV_FILE=${ENV_FILE:-"$SCRIPT_DIR/k3d.env"}
CONFIG_TEMPLATE=${CONFIG_TEMPLATE:-"$SCRIPT_DIR/k3d/k3d-config.yaml.tpl"}
ARGOCD_VALUES_FILE=${ARGOCD_VALUES_FILE:-"$SCRIPT_DIR/values/argocd-values-k3d.yaml"}
ROOT_APPLICATION_TEMPLATE=${ROOT_APPLICATION_TEMPLATE:-"$SCRIPT_DIR/manifests/root-application-k3d.yaml.tpl"}
LOCAL_IMAGE_BUILD_SCRIPT=${LOCAL_IMAGE_BUILD_SCRIPT:-"$SCRIPT_DIR/build-local-images.sh"}
LOCAL_IMAGE_HELPERS=${LOCAL_IMAGE_HELPERS:-"$SCRIPT_DIR/local-images.sh"}
BOOTSTRAP_ROLLOUT_TIMEOUT=${BOOTSTRAP_ROLLOUT_TIMEOUT:-15m}

if [ ! -f "$ENV_FILE" ]; then
  echo "missing env file: $ENV_FILE" >&2
  exit 1
fi

if [ ! -f "$CONFIG_TEMPLATE" ]; then
  echo "missing config template: $CONFIG_TEMPLATE" >&2
  exit 1
fi

set -a
. "$ENV_FILE"
set +a

. "$LOCAL_IMAGE_HELPERS"
default_local_image_env

: "${K3D_VAULT_SOFTHSM_DIR:=$SCRIPT_DIR/.k3d/${CLUSTER_NAME}/vault-softhsm}"
: "${LOCAL_IMAGE_ENV_FILE:=$SCRIPT_DIR/.k3d/${CLUSTER_NAME}/local-images.env}"
mkdir -p "$K3D_VAULT_SOFTHSM_DIR"
write_local_image_env "$LOCAL_IMAGE_ENV_FILE"
export K3D_VAULT_SOFTHSM_DIR
export LOCAL_IMAGE_ENV_FILE

for required_var in CLUSTER_NAME K3D_K3S_IMAGE K3D_AGENTS K3D_API_HOST K3D_API_PORT K3D_HTTP_PORT K3D_HTTPS_PORT K3D_SUBNET K3S_TOKEN CILIUM_CHART_VERSION GITOPS_REPO_URL GITOPS_TARGET_REVISION ARGOCD_CHART_VERSION CERT_MANAGER_CHART_VERSION ISTIO_CHART_VERSION SPIRE_CHART_VERSION VAULT_CHART_VERSION KUBE_PROMETHEUS_STACK_CHART_VERSION METALLB_CHART_VERSION VAULT_REPLICAS VAULT_STORAGE_SIZE; do
  eval "value=\${$required_var:-}"
  if [ -z "$value" ]; then
    echo "missing required variable: $required_var" >&2
    exit 1
  fi
done

for required_command in docker k3d kubectl helm envsubst; do
  command -v "$required_command" >/dev/null 2>&1 || {
    echo "$required_command is required" >&2
    exit 1
  }
done

if [ -x "$LOCAL_IMAGE_BUILD_SCRIPT" ]; then
  "$LOCAL_IMAGE_BUILD_SCRIPT"
fi

TMP_CONFIG=$(mktemp)
trap 'rm -f "$TMP_CONFIG"' EXIT HUP INT TERM
envsubst < "$CONFIG_TEMPLATE" > "$TMP_CONFIG"

k3d cluster create --config "$TMP_CONFIG"
k3d image import -c "$CLUSTER_NAME" \
  "${OAUTH_IMAGE_REPOSITORY}:${OAUTH_IMAGE_TAG}" \
  "${SECRET_RUNTIME_IMAGE_REPOSITORY}:${SECRET_RUNTIME_IMAGE_TAG}" \
  "${VAULT_IMAGE_REPOSITORY}:${VAULT_IMAGE_TAG}"
kubectl config use-context "k3d-${CLUSTER_NAME}" >/dev/null

ENV_FILE="$ENV_FILE" "$SCRIPT_DIR/bootstrap-cilium.sh"
kubectl -n kube-system rollout status ds/cilium --timeout="$BOOTSTRAP_ROLLOUT_TIMEOUT"
kubectl -n kube-system rollout status deploy/cilium-operator --timeout="$BOOTSTRAP_ROLLOUT_TIMEOUT"

ENV_FILE="$ENV_FILE" \
ARGOCD_VALUES_FILE="$ARGOCD_VALUES_FILE" \
ROOT_APPLICATION_TEMPLATE="$ROOT_APPLICATION_TEMPLATE" \
"$SCRIPT_DIR/bootstrap-argocd.sh"

echo "k3d cluster ${CLUSTER_NAME} is ready"
echo "HTTP ingress:  http://${K3D_API_HOST}:${K3D_HTTP_PORT}"
echo "HTTPS ingress: https://${K3D_API_HOST}:${K3D_HTTPS_PORT}"
echo "Local image refs: ${LOCAL_IMAGE_ENV_FILE}"
