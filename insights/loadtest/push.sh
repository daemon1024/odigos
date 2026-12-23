#!/usr/bin/env bash
# Build + push insights-k6-runner to the private Depot registry (single arch - fast).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
REGISTRY="${REGISTRY:-p0xd21zf5r.registry.depot.dev/test}"
IMAGE="${IMAGE:-insights-k6-runner}"
TAG="${TAG:-v0.0.3}"
# EKS nodes are usually amd64; override with PLATFORM=linux/arm64 for Graviton.
PLATFORM="${PLATFORM:-linux/amd64}"
FULL="${REGISTRY}/${IMAGE}:${TAG}"
LATEST="${REGISTRY}/${IMAGE}:latest"

# Without DEPOT_TOKEN (a Depot push token), an existing docker login to the registry is used.
if [ -n "${DEPOT_TOKEN:-}" ]; then
  echo "Logging into ${REGISTRY%%/*} ..."
  printf '%s' "${DEPOT_TOKEN}" | docker login "${REGISTRY%%/*}" -u x-token --password-stdin
fi

echo "Building + pushing ${FULL} (${PLATFORM}) ..."
docker buildx build \
  --platform "${PLATFORM}" \
  -f "${ROOT}/Dockerfile" \
  -t "${FULL}" \
  -t "${LATEST}" \
  --push \
  "${ROOT}"

echo "Pushed:"
echo "  ${FULL}"
echo "  ${LATEST}"
