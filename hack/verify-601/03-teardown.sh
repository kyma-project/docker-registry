#!/usr/bin/env bash
# 03-teardown.sh — Tear down ONLY the dr601 cluster (never touches other clusters)
#
# Usage: ./03-teardown.sh

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CLUSTER_NAME="dr601"
REGISTRY_PORT="5099"

echo "=== [03-teardown] Deleting cluster ${CLUSTER_NAME} ..."
cd "${REPO_ROOT}"
make delete-k3d CLUSTER_NAME="${CLUSTER_NAME}" REGISTRY_PORT="${REGISTRY_PORT}"

echo "=== [03-teardown] Done. Only ${CLUSTER_NAME} was deleted."
echo "=== [03-teardown] Verify other clusters are intact:"
k3d cluster list
