#!/bin/sh
# Build the kube-viktor e2e images, load them into a local kind/minikube
# cluster, and run the chainsaw scenarios.
#
# Usage: test/e2e/run.sh [--kubeconfig PATH] [-- <extra chainsaw args>]
#
# Environment:
#   KUBECONFIG        path to kubeconfig (required unless --kubeconfig given;
#                     there is deliberately no ~/.kube/config fallback)
#   E2E_FILTER        regex of test names to run (chainsaw --include-test-regex)
#   KIND_CLUSTER_NAME kind cluster name (default: kind)
set -eu

ROOT=$(cd "$(dirname "$0")/../.." && pwd)

usage() {
  cat >&2 <<'EOF'
usage: test/e2e/run.sh [--kubeconfig PATH] [-- <extra chainsaw args>]

environment:
  KUBECONFIG        path to kubeconfig (required unless --kubeconfig is given)
  E2E_FILTER        regex of test names to run
  KIND_CLUSTER_NAME kind cluster name (default: kind)
EOF
}

# --- 1. kubeconfig FIRST (before any tool checks): it is a hard requirement.

KUBECONFIG_FLAG=""
while [ $# -gt 0 ]; do
  case "$1" in
    --kubeconfig)
      if [ $# -lt 2 ]; then
        echo "error: --kubeconfig requires a path" >&2
        exit 1
      fi
      KUBECONFIG_FLAG=$2
      shift 2
      ;;
    --)
      shift
      break
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown argument: $1" >&2
      usage
      exit 1
      ;;
  esac
done

if [ -n "$KUBECONFIG_FLAG" ]; then
  KUBECONFIG=$KUBECONFIG_FLAG
elif [ -n "${KUBECONFIG:-}" ]; then
  : # already provided through the environment
else
  echo "error: kubeconfig is not provided; pass --kubeconfig <path> or set KUBECONFIG env" >&2
  exit 1
fi
export KUBECONFIG

# --- 2. preflight: required tools, then cluster reachability.

for tool in docker kubectl chainsaw; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "error: $tool is required but not found in PATH" >&2
    case "$tool" in
      docker)
        echo "  install: Docker Desktop or Docker Engine (https://docs.docker.com/get-docker/)" >&2
        ;;
      kubectl)
        echo "  install: https://kubernetes.io/docs/tasks/tools/" >&2
        ;;
      chainsaw)
        echo "  install: go install github.com/kyverno/chainsaw@latest (https://github.com/kyverno/chainsaw)" >&2
        ;;
    esac
    exit 1
  fi
done

if ! CONTEXT=$(kubectl config current-context 2>/dev/null); then
  echo "error: cluster unreachable via KUBECONFIG=$KUBECONFIG (kubectl config current-context failed)" >&2
  exit 1
fi

# --- 3. cluster type detection.

case "$CONTEXT" in
  kind-*)
    CLUSTER_TYPE=kind
    CLUSTER_NAME=${KIND_CLUSTER_NAME:-kind}
    ;;
  minikube)
    CLUSTER_TYPE=minikube
    ;;
  *)
    echo "error: unsupported cluster type (expected kind or minikube context, got: $CONTEXT)" >&2
    exit 1
    ;;
esac

# --- 4. build images.

echo "==> building kube-viktor:e2e and kube-viktor-stub:e2e"
docker build -t kube-viktor:e2e "$ROOT"
docker build -t kube-viktor-stub:e2e "$ROOT/test/e2e/stub-prometheus"

# --- 5. load images into the cluster.

echo "==> loading images into $CLUSTER_TYPE cluster (${CONTEXT})"
if [ "$CLUSTER_TYPE" = kind ]; then
  if ! command -v kind >/dev/null 2>&1; then
    echo "error: kind CLI is required for kind clusters (https://kind.sigs.k8s.io/docs/user/quick-start/#installation)" >&2
    exit 1
  fi
  kind load docker-image --name "$CLUSTER_NAME" kube-viktor:e2e kube-viktor-stub:e2e
else
  minikube image load kube-viktor:e2e
  minikube image load kube-viktor-stub:e2e
fi

# --- 6. run chainsaw.

echo "==> running chainsaw scenarios"
cd "$ROOT"
if [ -n "${E2E_FILTER:-}" ]; then
  chainsaw test test/e2e/scenarios \
    --assert-timeout 60s --exec-timeout 30s \
    --include-test-regex "$E2E_FILTER" \
    "$@"
else
  chainsaw test test/e2e/scenarios \
    --assert-timeout 60s --exec-timeout 30s \
    "$@"
fi