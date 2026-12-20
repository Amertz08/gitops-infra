#!/usr/bin/env bash
# Registers the ops cluster with its own Argo CD capability and hands it to GitOps.
# Reads the cluster ARN from SSM (/ops-cluster/arn, published by pulumi/ops-cluster),
# creates or updates the Argo CD cluster secret "in-cluster" in the argocd namespace, then
# applies the root ApplicationSet ops-cluster/applicationset.yaml.
# Run after pulumi/ops-cluster is deployed, with the Client VPN connected. Safe to re-run.
set -euo pipefail

REGION="${AWS_REGION:-us-east-1}"
CLUSTER_NAME=ops-cluster
PARAM_NAME="/${CLUSTER_NAME}/arn"
NAMESPACE=argocd
SECRET_NAME=in-cluster
ROOT_APPSET="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/ops-cluster/applicationset.yaml"

die() {
  echo "error: $*" >&2
  exit 1
}

for cmd in aws kubectl; do
  command -v "$cmd" >/dev/null || die "$cmd not found on PATH"
done
[[ -f "$ROOT_APPSET" ]] || die "root ApplicationSet not found at $ROOT_APPSET"

cluster_arn="$(aws ssm get-parameter --region "$REGION" --name "$PARAM_NAME" \
  --query Parameter.Value --output text)" ||
  die "could not read SSM parameter $PARAM_NAME in $REGION; deploy pulumi/ops-cluster first"
[[ "$cluster_arn" =~ ^arn:aws:eks:${REGION}:[0-9]{12}:cluster/${CLUSTER_NAME}$ ]] ||
  die "unexpected value in $PARAM_NAME: $cluster_arn"

kubeconfig="$(mktemp)"
trap 'rm -f "$kubeconfig"' EXIT
aws eks update-kubeconfig --region "$REGION" --name "$CLUSTER_NAME" --kubeconfig "$kubeconfig" >/dev/null

kc() { kubectl --kubeconfig "$kubeconfig" --request-timeout=15s "$@"; }

kc version >/dev/null 2>&1 || die "cannot reach the $CLUSTER_NAME API; connect the Client VPN"
kc get namespace "$NAMESPACE" >/dev/null ||
  die "namespace $NAMESPACE not found; wait for the Argo CD capability to become ACTIVE"

kc apply -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: ${SECRET_NAME}
  namespace: ${NAMESPACE}
  labels:
    argocd.argoproj.io/secret-type: cluster
    gitops-infra/env: ops
  annotations:
    argocd.argoproj.io/sync-options: Prune=false,Delete=false
type: Opaque
stringData:
  name: ${SECRET_NAME}
  server: ${cluster_arn}
  project: default
EOF

kc apply -f "$ROOT_APPSET"

echo "Registered ${CLUSTER_NAME} (${cluster_arn}) as Argo CD cluster \"${SECRET_NAME}\""
echo "Applied root ApplicationSet ${ROOT_APPSET}"
