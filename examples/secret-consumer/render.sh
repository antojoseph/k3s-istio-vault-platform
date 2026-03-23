#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../.." && pwd)
MODE=${1:-render}

if [ "$MODE" != "render" ] && [ "$MODE" != "--apply" ] && [ "$MODE" != "--cleanup" ]; then
  echo "usage: $0 [render|--apply|--cleanup]" >&2
  exit 1
fi

if [ -z "${SECRET_RUNTIME_IMAGE_TAG:-}" ] && [ -z "${LOCAL_IMAGE_ENV_FILE:-}" ]; then
  if [ -n "${CLUSTER_NAME:-}" ] && [ -f "$REPO_ROOT/bootstrap/.k3d/${CLUSTER_NAME}/local-images.env" ]; then
    LOCAL_IMAGE_ENV_FILE="$REPO_ROOT/bootstrap/.k3d/${CLUSTER_NAME}/local-images.env"
  fi
fi

if [ -z "${SECRET_RUNTIME_IMAGE_TAG:-}" ] && [ -n "${LOCAL_IMAGE_ENV_FILE:-}" ] && [ -f "$LOCAL_IMAGE_ENV_FILE" ]; then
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

apply_job() {
  job_name=$1
  job_file=$2

  kubectl -n secret-store delete job "$job_name" --ignore-not-found=true >/dev/null 2>&1 || true
  sed "s|codex/secret-runtime:replace-me|$SECRET_RUNTIME_IMAGE_REPOSITORY:$SECRET_RUNTIME_IMAGE_TAG|g" "$TMP_DIR/$job_file" | kubectl apply -f -
  kubectl -n secret-store wait --for=condition=complete "job/$job_name" --timeout=5m
}

if [ "$MODE" = "--apply" ]; then
  apply_job payments-run-start controller-job.yaml
  kubectl apply -k "$TMP_DIR"
elif [ "$MODE" = "--cleanup" ]; then
  apply_job payments-run-cleanup cleanup-job.yaml
else
  kubectl kustomize "$TMP_DIR"
fi
