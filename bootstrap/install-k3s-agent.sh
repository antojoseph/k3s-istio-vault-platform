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

for required_var in K3S_VERSION K3S_TOKEN API_VIP; do
  eval "value=\${$required_var:-}"
  if [ -z "$value" ]; then
    echo "missing required variable: $required_var" >&2
    exit 1
  fi
done

curl -sfL https://get.k3s.io | \
  INSTALL_K3S_VERSION="$K3S_VERSION" \
  K3S_URL="https://${API_VIP}:6443" \
  K3S_TOKEN="$K3S_TOKEN" \
  sh -

