#!/usr/bin/env bash
# probe-gate-test.sh — Fast helm-render gate for issue #601 probe split (< 2s)
#
# Asserts that after the fix:
#   - livenessProbe is tcpSocket (never httpGet) in both default and TLS renders
#   - readinessProbe is httpGet / in default; gains scheme: HTTPS with tlsSecretName set
#   - values.yaml retains health.storagedriver.enabled: true (load-bearing for 503 readiness)
#
# Usage: ./probe-gate-test.sh
# Prerequisite: helm v3 on PATH

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
CHART="${REPO_ROOT}/config/docker-registry"
VALUES="${CHART}/values.yaml"

PASS=0
FAIL=0

pass() { echo "  PASS: $*"; PASS=$((PASS+1)); }
fail() { echo "  FAIL: $*"; FAIL=$((FAIL+1)); }

assert_contains() {
  local label="$1" pattern="$2" rendered="$3"
  if echo "${rendered}" | grep -q "${pattern}"; then
    pass "${label}"
  else
    fail "${label} — expected pattern not found: ${pattern}"
  fi
}

assert_absent() {
  local label="$1" pattern="$2" rendered="$3"
  if echo "${rendered}" | grep -q "${pattern}"; then
    fail "${label} — forbidden pattern found: ${pattern}"
  else
    pass "${label}"
  fi
}

echo "=== probe-gate-test: issue #601 chart regression checks ==="
echo ""

# --- Render 1: default (no --set) ---
echo "--- Render 1: default ---"
DEFAULT_RENDER="$(helm template "${CHART}")"

assert_contains  "default: livenessProbe uses tcpSocket"       "tcpSocket:"            "${DEFAULT_RENDER}"
assert_contains  "default: livenessProbe tcpSocket port 5000"  "port: 5000"            "${DEFAULT_RENDER}"
assert_contains  "default: readinessProbe uses httpGet"        "httpGet:"              "${DEFAULT_RENDER}"
assert_contains  "default: readinessProbe path /"              "path: /"               "${DEFAULT_RENDER}"
assert_contains  "default: readinessProbe port 5000"           "port: 5000"            "${DEFAULT_RENDER}"

# livenessProbe block: take only the 2 indented lines under it (tcpSocket + port).
# -A2 is enough because the liveness probe is exactly:
#   livenessProbe:
#     tcpSocket:
#       port: 5000
LIVENESS_BLOCK="$(echo "${DEFAULT_RENDER}" | grep -A2 "livenessProbe:" || true)"
if echo "${LIVENESS_BLOCK}" | grep -q "httpGet:"; then
  fail "default: livenessProbe must NOT use httpGet"
else
  pass "default: livenessProbe does NOT use httpGet"
fi

echo ""

# --- Render 2: TLS (--set tlsSecretName=mytls) ---
echo "--- Render 2: tlsSecretName=mytls ---"
TLS_RENDER="$(helm template "${CHART}" --set tlsSecretName=mytls)"

assert_contains  "tls: readinessProbe gains scheme: HTTPS"     "scheme: HTTPS"         "${TLS_RENDER}"
assert_contains  "tls: livenessProbe still tcpSocket"          "tcpSocket:"            "${TLS_RENDER}"

LIVENESS_BLOCK_TLS="$(echo "${TLS_RENDER}" | grep -A2 "livenessProbe:" || true)"
if echo "${LIVENESS_BLOCK_TLS}" | grep -q "httpGet:"; then
  fail "tls: livenessProbe must NOT use httpGet"
else
  pass "tls: livenessProbe does NOT use httpGet"
fi

# livenessProbe block must NOT have a scheme: line
if echo "${LIVENESS_BLOCK_TLS}" | grep -q "scheme:"; then
  fail "tls: livenessProbe must NOT have a scheme line"
else
  pass "tls: livenessProbe has no scheme line"
fi

echo ""

# --- Check 3: values.yaml has health.storagedriver.enabled: true ---
echo "--- Check 3: values.yaml storagedriver gate ---"
if grep -q "storagedriver:" "${VALUES}" && grep -A1 "storagedriver:" "${VALUES}" | grep -q "enabled: true"; then
  pass "values.yaml: health.storagedriver.enabled is true"
else
  fail "values.yaml: health.storagedriver.enabled is NOT true (load-bearing for 503 readiness)"
fi

echo ""
echo "=== Results: PASS=${PASS} FAIL=${FAIL} ==="

if [ "${FAIL}" -gt 0 ]; then
  exit 1
fi
