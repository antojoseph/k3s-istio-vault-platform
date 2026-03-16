#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ENV_FILE=${ENV_FILE:-"$SCRIPT_DIR/cluster.env"}
MODE=${1:-}

if [ ! -f "$ENV_FILE" ]; then
  echo "missing env file: $ENV_FILE" >&2
  exit 1
fi

if [ -z "$MODE" ]; then
  echo "usage: $0 init|join" >&2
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

INSTALL_K3S_EXEC="server \
  --token ${K3S_TOKEN} \
  --tls-san ${API_VIP} \
  --disable traefik \
  --disable servicelb \
  --flannel-backend=none \
  --disable-network-policy \
  --secrets-encryption \
  --write-kubeconfig-mode 0640 \
  --node-taint node-role.kubernetes.io/control-plane=true:NoSchedule \
  --node-taint node-role.kubernetes.io/master=true:NoSchedule"

case "$MODE" in
  init)
    INSTALL_K3S_EXEC="$INSTALL_K3S_EXEC --cluster-init"
    ;;
  join)
    INSTALL_K3S_EXEC="$INSTALL_K3S_EXEC --server https://${API_VIP}:6443"
    ;;
  *)
    echo "mode must be init or join" >&2
    exit 1
    ;;
esac

curl -sfL https://get.k3s.io | INSTALL_K3S_VERSION="$K3S_VERSION" INSTALL_K3S_EXEC="$INSTALL_K3S_EXEC" sh -

