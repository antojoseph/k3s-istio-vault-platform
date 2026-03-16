#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ENV_FILE=${ENV_FILE:-"$SCRIPT_DIR/k3d.env"}

if [ ! -f "$ENV_FILE" ]; then
  echo "missing env file: $ENV_FILE" >&2
  exit 1
fi

set -a
. "$ENV_FILE"
set +a

if [ -z "${CLUSTER_NAME:-}" ]; then
  echo "missing required variable: CLUSTER_NAME" >&2
  exit 1
fi

command -v k3d >/dev/null 2>&1 || {
  echo "k3d is required" >&2
  exit 1
}

k3d cluster delete "$CLUSTER_NAME"

