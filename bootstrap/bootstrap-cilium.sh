#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ENV_FILE=${ENV_FILE:-"$SCRIPT_DIR/cluster.env"}

if [ ! -f "$ENV_FILE" ]; then
  echo "missing env file: $ENV_FILE" >&2
  exit 1
fi

set -a
. "$ENV_FILE"
set +a

for required_var in CILIUM_CHART_VERSION; do
  eval "value=\${$required_var:-}"
  if [ -z "$value" ]; then
    echo "missing required variable: $required_var" >&2
    exit 1
  fi
done

command -v helm >/dev/null 2>&1 || {
  echo "helm is required" >&2
  exit 1
}

command -v kubectl >/dev/null 2>&1 || {
  echo "kubectl is required" >&2
  exit 1
}

kubectl apply -f "$SCRIPT_DIR/manifests/cilium-cni-config.yaml" >/dev/null

helm repo add cilium https://helm.cilium.io/ >/dev/null
helm repo update cilium >/dev/null

set -- \
  cilium/cilium \
  --namespace kube-system \
  --version "$CILIUM_CHART_VERSION" \
  --values "$SCRIPT_DIR/values/cilium-values.yaml"

if [ -n "${CILIUM_K8S_SERVICE_HOST:-}" ]; then
  set -- "$@" --set "k8sServiceHost=${CILIUM_K8S_SERVICE_HOST}"
fi

if [ -n "${CILIUM_K8S_SERVICE_PORT:-}" ]; then
  set -- "$@" --set "k8sServicePort=${CILIUM_K8S_SERVICE_PORT}"
fi

set -- "$@" --wait

helm upgrade --install cilium "$@"

use_hubble_relay_hostnetwork=${CILIUM_HUBBLE_RELAY_HOSTNETWORK:-}
if [ -z "$use_hubble_relay_hostnetwork" ] && [ -n "${K3D_K3S_IMAGE:-}" ]; then
  use_hubble_relay_hostnetwork=true
fi

if [ "$use_hubble_relay_hostnetwork" = "true" ]; then
  kubectl -n kube-system patch deployment hubble-relay \
    --type=merge \
    --patch-file "$SCRIPT_DIR/manifests/hubble-relay-hostnetwork-patch.yaml" >/dev/null
fi
