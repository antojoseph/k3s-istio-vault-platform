#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ENV_FILE=${ENV_FILE:-"$SCRIPT_DIR/cluster.env"}
ARGOCD_VALUES_FILE=${ARGOCD_VALUES_FILE:-"$SCRIPT_DIR/values/argocd-values.yaml"}
ROOT_APPLICATION_TEMPLATE=${ROOT_APPLICATION_TEMPLATE:-"$SCRIPT_DIR/manifests/root-application.yaml.tpl"}
BOOTSTRAP_ROLLOUT_TIMEOUT=${BOOTSTRAP_ROLLOUT_TIMEOUT:-15m}

if [ ! -f "$ENV_FILE" ]; then
  echo "missing env file: $ENV_FILE" >&2
  exit 1
fi

if [ ! -f "$ARGOCD_VALUES_FILE" ]; then
  echo "missing Argo CD values file: $ARGOCD_VALUES_FILE" >&2
  exit 1
fi

if [ ! -f "$ROOT_APPLICATION_TEMPLATE" ]; then
  echo "missing root application template: $ROOT_APPLICATION_TEMPLATE" >&2
  exit 1
fi

set -a
. "$ENV_FILE"
set +a

for required_var in GITOPS_REPO_URL GITOPS_TARGET_REVISION CLUSTER_NAME CLUSTER_DOMAIN API_VIP ARGOCD_CHART_VERSION METALLB_CHART_VERSION CERT_MANAGER_CHART_VERSION ISTIO_CHART_VERSION VAULT_CHART_VERSION KUBE_PROMETHEUS_STACK_CHART_VERSION METALLB_POOL ISTIO_INGRESS_VIP; do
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

command -v envsubst >/dev/null 2>&1 || {
  echo "envsubst is required" >&2
  exit 1
}

kubectl create namespace argocd --dry-run=client -o yaml | kubectl apply -f -

helm repo add argo https://argoproj.github.io/argo-helm >/dev/null
helm repo update argo >/dev/null

helm upgrade --install argocd argo/argo-cd \
  --namespace argocd \
  --create-namespace \
  --version "$ARGOCD_CHART_VERSION" \
  --values "$ARGOCD_VALUES_FILE" \
  --set crds.install=true \
  --wait

kubectl -n argocd rollout status deploy/argocd-server --timeout="$BOOTSTRAP_ROLLOUT_TIMEOUT"

envsubst < "$ROOT_APPLICATION_TEMPLATE" | kubectl apply -f -
