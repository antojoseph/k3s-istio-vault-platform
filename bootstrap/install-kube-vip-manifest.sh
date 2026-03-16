#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ENV_FILE=${ENV_FILE:-"$SCRIPT_DIR/cluster.env"}
TARGET_DIR=${TARGET_DIR:-/var/lib/rancher/k3s/server/manifests}
TARGET_FILE=${TARGET_FILE:-"$TARGET_DIR/kube-vip.yaml"}

if [ ! -f "$ENV_FILE" ]; then
  echo "missing env file: $ENV_FILE" >&2
  exit 1
fi

set -a
. "$ENV_FILE"
set +a

command -v envsubst >/dev/null 2>&1 || {
  echo "envsubst is required" >&2
  exit 1
}

for required_var in API_VIP API_INTERFACE KUBE_VIP_VERSION; do
  eval "value=\${$required_var:-}"
  if [ -z "$value" ]; then
    echo "missing required variable: $required_var" >&2
    exit 1
  fi
done

mkdir -p "$TARGET_DIR"
envsubst < "$SCRIPT_DIR/manifests/kube-vip.yaml.tpl" > "$TARGET_FILE"
echo "rendered kube-vip manifest to $TARGET_FILE"
