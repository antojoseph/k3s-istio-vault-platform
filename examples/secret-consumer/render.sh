#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../.." && pwd)
MODE=${1:-render}

if [ "$MODE" != "render" ] && [ "$MODE" != "--apply" ]; then
  echo "usage: $0 [render|--apply]" >&2
  exit 1
fi

if [ -z "${LOCAL_IMAGE_ENV_FILE:-}" ]; then
  if [ -n "${CLUSTER_NAME:-}" ] && [ -f "$REPO_ROOT/bootstrap/.k3d/${CLUSTER_NAME}/local-images.env" ]; then
    LOCAL_IMAGE_ENV_FILE="$REPO_ROOT/bootstrap/.k3d/${CLUSTER_NAME}/local-images.env"
  fi
fi

if [ -n "${LOCAL_IMAGE_ENV_FILE:-}" ] && [ -f "$LOCAL_IMAGE_ENV_FILE" ]; then
  set -a
  # shellcheck disable=SC1090
  . "$LOCAL_IMAGE_ENV_FILE"
  set +a
fi

: "${SECRET_RUNTIME_IMAGE_REPOSITORY:=codex/secret-runtime}"
: "${SECRET_RUNTIME_IMAGE_TAG:?set SECRET_RUNTIME_IMAGE_TAG or LOCAL_IMAGE_ENV_FILE before rendering the sample consumer}"

TMP_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_DIR"' EXIT HUP INT TERM

cp "$SCRIPT_DIR"/kustomization.yaml "$TMP_DIR/kustomization.yaml"
cp "$SCRIPT_DIR"/*.yaml "$TMP_DIR/"

cat >>"$TMP_DIR/kustomization.yaml" <<EOF
images:
  - name: codex/secret-runtime
    newName: $SECRET_RUNTIME_IMAGE_REPOSITORY
    newTag: $SECRET_RUNTIME_IMAGE_TAG
EOF

if [ "$MODE" = "--apply" ]; then
  kubectl apply -k "$TMP_DIR"
else
  kubectl kustomize "$TMP_DIR"
fi
