#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)
SERVICE_ROOT=${SERVICE_ROOT:-"$REPO_ROOT/services/secret-platform"}

command -v docker >/dev/null 2>&1 || {
  echo "docker is required" >&2
  exit 1
}

docker build -f "$SERVICE_ROOT/Dockerfile.oauth" -t codex/oauth-svid-as:dev "$SERVICE_ROOT"
docker build -f "$SERVICE_ROOT/Dockerfile.secret-runtime" -t codex/secret-runtime:dev "$SERVICE_ROOT"
