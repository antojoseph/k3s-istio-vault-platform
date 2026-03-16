#!/usr/bin/env sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

ENV_FILE=${ENV_FILE:-"$SCRIPT_DIR/k3d.env"} \
ARGOCD_VALUES_FILE=${ARGOCD_VALUES_FILE:-"$SCRIPT_DIR/values/argocd-values-k3d.yaml"} \
ROOT_APPLICATION_TEMPLATE=${ROOT_APPLICATION_TEMPLATE:-"$SCRIPT_DIR/manifests/root-application-k3d.yaml.tpl"} \
"$SCRIPT_DIR/bootstrap-argocd.sh"

