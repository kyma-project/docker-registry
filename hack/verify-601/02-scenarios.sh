#!/usr/bin/env bash
# 02-scenarios.sh — Run all 5 verification scenarios for issue #601
#
# Run AFTER 01-setup.sh has completed successfully.
# Writes evidence to ./evidence/ directory (relative to this script).
#
# Scenarios:
#   S1: Baseline — pod Ready, CR Ready, in-cluster image push succeeds
#   S2: Runtime storage outage (storagedriver health failure) — restart LocalStack with wrong keys
#   S3: Assert fix — pod Running+NotReady (no CrashLoopBackOff), CR Error+DeploymentFailure
#   S4: Recovery — restore creds, assert pod Ready + CR Ready + condition cleared
#   S5: Bad-creds-at-install — fresh CR with bad creds → pod NotReady, CR Error
#
# NOTE on S2/S3 mechanism: LocalStack community ignores the secret key and its in-memory
# bucket is wiped on restart, so Stat("/") fails with bucket-not-found / backend-unreachable
# (a storagedriver error), not an auth rejection. The fix gates on ANY storagedriver error,
# which is the same code path hit by invalid/expired credentials, out-of-credits, and an
# unreachable backend — so the no-crashloop outcome generalizes to the reported credential
# case (#601), but the mock exercises a generic outage, not credential rejection specifically.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
EVIDENCE_DIR="${SCRIPT_DIR}/evidence"
mkdir -p "${EVIDENCE_DIR}"

CLUSTER_NAME="dr601"
DR_NS="docker-registry"
MINIO_ACCESS_KEY="minio-admin"
MINIO_SECRET_KEY="minio-pass1234"

kubectl config use-context "k3d-${CLUSTER_NAME}"

PASS=0
FAIL=0

pass() { echo "  PASS: $*"; PASS=$((PASS+1)); }
fail() { echo "  FAIL: $*"; FAIL=$((FAIL+1)); }

snapshot() {
  local label="$1"
  local file="${EVIDENCE_DIR}/${label}.txt"
  echo "=== ${label} ===" > "${file}"
  echo "--- kubectl get pods -n ${DR_NS} ---" >> "${file}"
  kubectl get pods -n "${DR_NS}" -o wide >> "${file}" 2>&1 || true
  echo "" >> "${file}"
  echo "--- kubectl get dockerregistry default -n ${DR_NS} -o yaml ---" >> "${file}"
  kubectl get dockerregistry default -n "${DR_NS}" -o yaml >> "${file}" 2>&1 || true
  echo "Snapshot saved to ${file}"
}

wait_cr_state() {
  local want="$1"
  local timeout_secs="${2:-120}"
  local steps=$((timeout_secs/5))
  for i in $(seq 1 ${steps}); do
    STATE=$(kubectl get dockerregistry default -n "${DR_NS}" -o jsonpath='{.status.state}' 2>/dev/null || echo "")
    echo "  [${i}/${steps}] CR state=${STATE} (want: ${want})"
    if [ "${STATE}" = "${want}" ]; then
      return 0
    fi
    sleep 5
  done
  return 1
}

wait_pod_condition() {
  local want="$1"
  local timeout_secs="${2:-120}"
  local steps=$((timeout_secs/5))
  for i in $(seq 1 ${steps}); do
    READY=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
      -o jsonpath='{.items[0].status.containerStatuses[0].ready}' 2>/dev/null || echo "")
    PHASE=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
      -o jsonpath='{.items[0].status.phase}' 2>/dev/null || echo "")
    echo "  [${i}/${steps}] pod phase=${PHASE} ready=${READY}"
    if [ "${want}" = "ready" ] && [ "${READY}" = "true" ]; then return 0; fi
    if [ "${want}" = "notready" ] && [ "${READY}" = "false" ]; then return 0; fi
    sleep 5
  done
  return 1
}

restart_localstack() {
  local access_key="$1"
  local secret_key="$2"
  kubectl delete pod localstack -n "${DR_NS}" 2>/dev/null || true
  kubectl apply -n "${DR_NS}" -f - <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: localstack
  namespace: ${DR_NS}
  labels:
    app: localstack
spec:
  containers:
  - name: localstack
    image: localstack/localstack:3.0
    env:
    - name: SERVICES
      value: "s3"
    - name: DEBUG
      value: "0"
    - name: AWS_DEFAULT_REGION
      value: "us-east-1"
    - name: AWS_ACCESS_KEY_ID
      value: "${access_key}"
    - name: AWS_SECRET_ACCESS_KEY
      value: "${secret_key}"
    ports:
    - containerPort: 4566
      name: s3
    readinessProbe:
      httpGet:
        path: /_localstack/health
        port: 4566
      initialDelaySeconds: 10
      periodSeconds: 5
---
apiVersion: v1
kind: Service
metadata:
  name: localstack
  namespace: ${DR_NS}
spec:
  selector:
    app: localstack
  ports:
  - port: 4566
    targetPort: 4566
    name: s3
YAML
  kubectl wait pod/localstack -n "${DR_NS}" --for=condition=Ready --timeout=120s
}

recreate_bucket() {
  local job_name="$1"
  kubectl delete job "${job_name}" -n "${DR_NS}" --ignore-not-found=true 2>/dev/null || true
  kubectl apply -n "${DR_NS}" -f - <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  name: ${job_name}
  namespace: ${DR_NS}
spec:
  ttlSecondsAfterFinished: 300
  backoffLimit: 3
  template:
    spec:
      restartPolicy: OnFailure
      containers:
      - name: awscli
        image: amazon/aws-cli:latest
        env:
        - name: AWS_ACCESS_KEY_ID
          value: "${MINIO_ACCESS_KEY}"
        - name: AWS_SECRET_ACCESS_KEY
          value: "${MINIO_SECRET_KEY}"
        - name: AWS_DEFAULT_REGION
          value: "us-east-1"
        command:
        - /bin/sh
        - -ec
        - |
          aws --endpoint-url http://localstack:4566 s3 mb s3://registry --region us-east-1 || true
          echo "Bucket ready."
YAML
  kubectl wait job/"${job_name}" -n "${DR_NS}" --for=condition=Complete --timeout=60s
}

run_push_job() {
  local job_name="$1"
  local tag="$2"
  kubectl delete job "${job_name}" -n "${DR_NS}" --ignore-not-found=true 2>/dev/null || true
  kubectl apply -n "${DR_NS}" -f - <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  name: ${job_name}
  namespace: ${DR_NS}
spec:
  ttlSecondsAfterFinished: 300
  backoffLimit: 1
  template:
    spec:
      restartPolicy: Never
      volumes:
      - name: crane-config
        configMap:
          name: crane-config
      containers:
      - name: crane
        image: gcr.io/go-containerregistry/crane:latest
        command:
        - /ko-app/crane
        args:
        - copy
        - --insecure
        - gcr.io/distroless/static:nonroot
        - dockerregistry.${DR_NS}.svc.cluster.local:5000/${tag}
        env:
        - name: DOCKER_CONFIG
          value: /crane-config
        volumeMounts:
        - name: crane-config
          mountPath: /crane-config
          readOnly: true
YAML
  kubectl wait job/"${job_name}" -n "${DR_NS}" --for=condition=Complete --timeout=120s
}

echo ""
echo "====================================================================="
echo "=== SCENARIO 1: Baseline — pod Ready, CR Ready, push succeeds    ==="
echo "====================================================================="
snapshot "s1-baseline"

STATE=$(kubectl get dockerregistry default -n "${DR_NS}" -o jsonpath='{.status.state}' 2>/dev/null || echo "")
if [ "${STATE}" = "Ready" ]; then
  pass "S1: CR state=Ready"
else
  fail "S1: CR state=${STATE} (expected Ready)"
fi

READY=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.containerStatuses[0].ready}' 2>/dev/null || echo "")
if [ "${READY}" = "true" ]; then
  pass "S1: dockerregistry pod is Ready"
else
  fail "S1: dockerregistry pod ready=${READY} (expected true)"
fi

echo "  Running in-cluster push job (crane copy to registry) ..."
if run_push_job push-s1 "verify-601:s1"; then
  pass "S1: in-cluster image push (crane copy) succeeded"
else
  fail "S1: in-cluster image push failed"
fi

snapshot "s1-after-push"

echo ""
echo "====================================================================="
echo "=== SCENARIO 2: Runtime storage outage (storagedriver health failure) ==="
echo "====================================================================="
RESTART_BEFORE=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.containerStatuses[0].restartCount}' 2>/dev/null || echo "0")
echo "  Restart count BEFORE outage: ${RESTART_BEFORE}"
echo "${RESTART_BEFORE}" > "${EVIDENCE_DIR}/restart-count-before.txt"

echo "  Restarting LocalStack with MISMATCHED credentials ..."
echo "  (LocalStack community ignores the secret key; its in-memory bucket is wiped on restart."
echo "   Stat('/') will fail with bucket-not-found/backend-unreachable — a storagedriver error."
echo "   This is the same error code path hit by invalid/expired creds in production S3/MinIO.)"
echo "  (in-cluster Secret s3-creds is NOT changed — still holds valid creds)"
restart_localstack "INVALID_ACCESS_KEY" "INVALID_SECRET_KEY"
echo "  LocalStack restarted (bucket wiped, keys mismatched). Waiting 90s for health check to detect failure ..."
sleep 90

snapshot "s2-after-storage-outage"

echo ""
echo "====================================================================="
echo "=== SCENARIO 3: Assert fix — no CrashLoopBackOff, pod Running+NotReady ==="
echo "====================================================================="

RESTART_AFTER=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.containerStatuses[0].restartCount}' 2>/dev/null || echo "unknown")
echo "${RESTART_AFTER}" > "${EVIDENCE_DIR}/restart-count-after.txt"

WAITING_REASON=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.containerStatuses[0].state.waiting.reason}' 2>/dev/null || echo "")
POD_PHASE=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.phase}' 2>/dev/null || echo "")
POD_READY=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.containerStatuses[0].ready}' 2>/dev/null || echo "")

echo "  Pod: phase=${POD_PHASE} ready=${POD_READY} waiting.reason=${WAITING_REASON}"
echo "  Restart count: before=${RESTART_BEFORE} after=${RESTART_AFTER}"

if [ "${WAITING_REASON}" = "CrashLoopBackOff" ]; then
  fail "S3: pod is in CrashLoopBackOff (should be Running+NotReady)"
else
  pass "S3: pod NOT in CrashLoopBackOff (waiting.reason='${WAITING_REASON}')"
fi

if [ "${POD_PHASE}" = "Running" ]; then
  pass "S3: pod phase=Running"
else
  fail "S3: pod phase=${POD_PHASE} (expected Running)"
fi

if [ "${POD_READY}" = "false" ]; then
  pass "S3: pod is NotReady (readiness 503)"
else
  fail "S3: pod ready=${POD_READY} (expected false)"
fi

if [ "${RESTART_AFTER}" -eq "${RESTART_BEFORE}" ] 2>/dev/null; then
  pass "S3: restart count strictly flat (before=${RESTART_BEFORE} after=${RESTART_AFTER})"
else
  fail "S3: restart count changed (before=${RESTART_BEFORE} after=${RESTART_AFTER}); expected strictly equal — container was restarted or killed"
fi

CR_STATE=$(kubectl get dockerregistry default -n "${DR_NS}" -o jsonpath='{.status.state}' 2>/dev/null || echo "")
if [ "${CR_STATE}" = "Error" ]; then
  pass "S3: CR state=Error"
else
  fail "S3: CR state=${CR_STATE} (expected Error)"
fi

DF_CONDITION=$(kubectl get dockerregistry default -n "${DR_NS}" \
  -o jsonpath='{.status.conditions[?(@.type=="DeploymentFailure")].status}' 2>/dev/null || echo "")
if [ "${DF_CONDITION}" = "True" ]; then
  pass "S3: DeploymentFailure condition=True"
else
  fail "S3: DeploymentFailure condition status=${DF_CONDITION} (expected True)"
fi

snapshot "s3-assert-fix"

echo ""
echo "====================================================================="
echo "=== SCENARIO 4: Recovery — restore creds, assert Ready          ===="
echo "====================================================================="
echo "  Restoring LocalStack with VALID credentials ..."
restart_localstack "${MINIO_ACCESS_KEY}" "${MINIO_SECRET_KEY}"
recreate_bucket "minio-recover"

echo "  Waiting up to 3 min for pod to return to Ready ..."
if wait_pod_condition "ready" 180; then
  pass "S4: pod returned to Ready"
else
  fail "S4: pod did NOT return to Ready within 3 min"
fi

echo "  Waiting up to 3 min for CR to return to Ready ..."
if wait_cr_state "Ready" 180; then
  pass "S4: CR returned to state=Ready"
else
  fail "S4: CR did NOT return to Ready within 3 min"
fi

DF_AFTER=$(kubectl get dockerregistry default -n "${DR_NS}" \
  -o jsonpath='{.status.conditions[?(@.type=="DeploymentFailure")].status}' 2>/dev/null || echo "absent")
if [ -z "${DF_AFTER}" ] || [ "${DF_AFTER}" = "absent" ] || [ "${DF_AFTER}" = "False" ]; then
  pass "S4: DeploymentFailure condition cleared (status='${DF_AFTER}')"
else
  fail "S4: DeploymentFailure condition NOT cleared (status='${DF_AFTER}')"
fi

echo "  Verifying push still works after recovery ..."
if run_push_job push-s4 "verify-601:s4"; then
  pass "S4: in-cluster push still works after recovery"
else
  fail "S4: in-cluster push failed after recovery"
fi

snapshot "s4-recovery"

echo ""
echo "====================================================================="
echo "=== SCENARIO 5: Bad-creds-at-install — fresh CR with wrong creds ==="
echo "====================================================================="
kubectl -n "${DR_NS}" create secret generic s3-bad-creds \
  --from-literal=accessKey="WRONG_ACCESS_KEY" \
  --from-literal=secretKey="WRONG_SECRET_KEY" \
  --dry-run=client -o yaml | kubectl apply -f -

echo "  Deleting existing DockerRegistry CR ..."
kubectl delete dockerregistry default -n "${DR_NS}" --ignore-not-found=true --timeout=60s

echo "  Waiting 20s for cleanup ..."
# kubectl wait --for=delete doesn't work well here; just poll
for i in $(seq 1 10); do
  if ! kubectl get pod -n "${DR_NS}" -l app=docker-registry -o name 2>/dev/null | grep -q .; then
    break
  fi
  echo "  [$i/10] waiting for registry pod to be gone..."
  sleep 2
done

echo "  Creating new DockerRegistry CR with BAD credentials ..."
kubectl apply -n "${DR_NS}" -f - <<YAML
apiVersion: operator.kyma-project.io/v1alpha1
kind: DockerRegistry
metadata:
  name: default
  namespace: ${DR_NS}
spec:
  storage:
    s3:
      bucket: registry
      region: us-east-1
      regionEndpoint: http://localstack:4566
      secure: false
      secretName: s3-bad-creds
YAML

echo "  Waiting 90s for pod to settle ..."
# Use a monitor-style poll instead of sleep
for i in $(seq 1 36); do
  PHASE=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
    -o jsonpath='{.items[0].status.phase}' 2>/dev/null || echo "none")
  READY=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
    -o jsonpath='{.items[0].status.containerStatuses[0].ready}' 2>/dev/null || echo "")
  STATE=$(kubectl get dockerregistry default -n "${DR_NS}" -o jsonpath='{.status.state}' 2>/dev/null || echo "")
  echo "  [$i/36] pod phase=${PHASE} ready=${READY} CR=${STATE}"
  if [ "${PHASE}" = "Running" ] && [ "${READY}" = "false" ] && [ "${STATE}" = "Error" ]; then
    echo "  Pod Running+NotReady + CR=Error reached."
    break
  fi
  sleep 5
done

snapshot "s5-bad-creds-install"

PHASE_S5=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.phase}' 2>/dev/null || echo "")
READY_S5=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.containerStatuses[0].ready}' 2>/dev/null || echo "")
WAITING_S5=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.containerStatuses[0].state.waiting.reason}' 2>/dev/null || echo "")
RESTART_S5=$(kubectl get pod -n "${DR_NS}" -l app=docker-registry \
  -o jsonpath='{.items[0].status.containerStatuses[0].restartCount}' 2>/dev/null || echo "")
CR_STATE_S5=$(kubectl get dockerregistry default -n "${DR_NS}" -o jsonpath='{.status.state}' 2>/dev/null || echo "")
DF_S5=$(kubectl get dockerregistry default -n "${DR_NS}" \
  -o jsonpath='{.status.conditions[?(@.type=="DeploymentFailure")].status}' 2>/dev/null || echo "")

echo "  pod: phase=${PHASE_S5} ready=${READY_S5} waiting.reason=${WAITING_S5} restarts=${RESTART_S5}"
echo "  CR state: ${CR_STATE_S5}"

if [ "${WAITING_S5}" = "CrashLoopBackOff" ]; then
  fail "S5: pod is in CrashLoopBackOff"
else
  pass "S5: pod NOT in CrashLoopBackOff (waiting.reason='${WAITING_S5}')"
fi

if [ "${PHASE_S5}" = "Running" ]; then
  pass "S5: pod phase=Running"
else
  fail "S5: pod phase=${PHASE_S5} (expected Running)"
fi

if [ "${READY_S5}" = "false" ]; then
  pass "S5: pod is NotReady"
else
  fail "S5: pod ready=${READY_S5} (expected false)"
fi

if [ "${CR_STATE_S5}" = "Error" ]; then
  pass "S5: CR state=Error"
else
  fail "S5: CR state=${CR_STATE_S5} (expected Error)"
fi

if [ "${DF_S5}" = "True" ]; then
  pass "S5: DeploymentFailure condition=True"
else
  fail "S5: DeploymentFailure condition status='${DF_S5}' (expected True)"
fi

echo ""
echo "====================================================================="
echo "=== SUMMARY                                                       ==="
echo "====================================================================="
echo "  PASS: ${PASS}"
echo "  FAIL: ${FAIL}"
echo ""
echo "Evidence files:"
ls -la "${EVIDENCE_DIR}/" 2>/dev/null || true

if [ "${FAIL}" -gt 0 ]; then
  echo ""
  echo "WARNING: ${FAIL} assertion(s) failed — see FAIL lines above."
  exit 1
else
  echo ""
  echo "ALL ${PASS} assertions passed."
  exit 0
fi
