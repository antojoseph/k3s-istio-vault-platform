#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)
SERVICE_ROOT=${SERVICE_ROOT:-"$REPO_ROOT/services/secret-platform"}
VAULT_IMAGE_ROOT=${VAULT_IMAGE_ROOT:-"$REPO_ROOT/platform/vault"}
LOCAL_IMAGE_HELPERS=${LOCAL_IMAGE_HELPERS:-"$SCRIPT_DIR/local-images.sh"}

command -v docker >/dev/null 2>&1 || {
  echo "docker is required" >&2
  exit 1
}

. "$LOCAL_IMAGE_HELPERS"
default_local_image_env

docker build -f "$SERVICE_ROOT/Dockerfile.oauth" -t "${OAUTH_IMAGE_REPOSITORY}:${OAUTH_IMAGE_TAG}" "$SERVICE_ROOT"
docker build -f "$SERVICE_ROOT/Dockerfile.secret-runtime" -t "${SECRET_RUNTIME_IMAGE_REPOSITORY}:${SECRET_RUNTIME_IMAGE_TAG}" "$SERVICE_ROOT"
docker build -f "$VAULT_IMAGE_ROOT/Dockerfile.softhsm" -t "${VAULT_IMAGE_REPOSITORY}:${VAULT_IMAGE_TAG}" "$VAULT_IMAGE_ROOT"

if [ -n "${LOCAL_IMAGE_ENV_FILE:-}" ]; then
  write_local_image_env "$LOCAL_IMAGE_ENV_FILE"
fi

echo "built ${OAUTH_IMAGE_REPOSITORY}:${OAUTH_IMAGE_TAG}"
echo "built ${SECRET_RUNTIME_IMAGE_REPOSITORY}:${SECRET_RUNTIME_IMAGE_TAG}"
echo "built ${VAULT_IMAGE_REPOSITORY}:${VAULT_IMAGE_TAG}"
