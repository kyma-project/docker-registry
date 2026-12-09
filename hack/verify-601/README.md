# hack/verify-601 — End-to-End Verification for Issue #601

## Purpose

Verifies two behaviors implemented in issue #601:

**Part 1 (operator):** When the managed `dockerregistry` Deployment becomes unavailable, the DockerRegistry CR transitions to `state: Error` with condition `DeploymentFailure=True`. On recovery it returns to `state: Ready` with the condition removed.

**Part 2 (chart):** When a runtime storage outage occurs (storagedriver health failure — the same code path hit by invalid/expired credentials, out-of-credits, or an unreachable backend), the registry pod does NOT enter `CrashLoopBackOff`. It stays `Running` but `NotReady` (liveness is `tcpSocket`, readiness is `httpGet /` which returns 503 via the storage health gate). The motivating real-world trigger is credential revocation (#601); the mock exercises a generic storage outage (LocalStack community ignores the secret key and wipes its in-memory bucket on restart).

## Setup

- k3d cluster `dr601` (isolated; never touches other clusters)
- LocalStack 3.0 as the S3-compatible backend (bucket `registry`)
- Operator built from this working tree and loaded via `k3d image import`
- DockerRegistry CR configured to use S3 (LocalStack endpoint)

### S3 path-style note

The distribution registry v3 defaults to virtual-hosted–style S3 (`http://{bucket}.{endpoint}`). LocalStack expects path-style (`http://{endpoint}/{bucket}`). The `dockerregistry` Deployment was patched with `REGISTRY_STORAGE_S3_FORCEPATHSTYLE=true` after initial deploy. The operator uses server-side apply with a different field manager, so the extra env var persists across reconciles. This env var is not currently exposed in the chart values or operator CR spec — noted as a follow-up.

## Scripts

| Script | Purpose |
|--------|---------|
| `01-setup.sh` | Create cluster, deploy LocalStack, build+load operator, apply CR |
| `02-scenarios.sh` | Run all 5 scenarios with assertions |
| `03-teardown.sh` | Delete ONLY cluster `dr601`; never touches other clusters |

```bash
./01-setup.sh
./02-scenarios.sh
./03-teardown.sh
```

## Scenarios and Observed Results

### S1: Baseline — pod Ready, CR Ready, in-cluster push succeeds

**Commands:**
```bash
kubectl get pods -n docker-registry -o wide
kubectl get dockerregistry default -n docker-registry -o jsonpath='{.status.state}'
# In-cluster push via crane Job (see 02-scenarios.sh)
```

**Observed output:**
```
NAME                                       READY   STATUS      RESTARTS   AGE
dockerregistry-d44758996-cfxg5             1/1     Running     0          9m24s
dockerregistry-operator-74c944f84c-gwndq   1/1     Running     0          17m
localstack                                 1/1     Running     0          19m
push-test-s1-788q4                         0/1     Completed   0          17s

CR state: Ready
Installed condition: status=True
```

**Push method:** in-cluster `crane copy` Job (`gcr.io/go-containerregistry/crane:latest`), copying `gcr.io/distroless/static:nonroot` to `dockerregistry.docker-registry.svc.cluster.local:5000/verify-601:s1`. Job completed successfully.

**Assertions:**
- PASS: pod `1/1 Running`
- PASS: CR `state: Ready`
- PASS: in-cluster push job completed

---

### S2: Runtime storage outage (storagedriver health failure)

**Method:** Restarted LocalStack pod with `AWS_ACCESS_KEY_ID=INVALID_ACCESS_KEY / AWS_SECRET_ACCESS_KEY=INVALID_SECRET_KEY`. The in-cluster Kubernetes Secret (`s3-creds`) was NOT changed — it still holds the original valid credentials.

**What the mock actually exercises:** LocalStack community ignores the secret key and its in-memory bucket is wiped on restart, so `Stat("/")` fails with bucket-not-found / backend-unreachable — a storagedriver error. This is the same storagedriver error code path that invalid/expired credentials, out-of-credits, and an unreachable backend all hit in production S3/MinIO. The no-crashloop result therefore generalizes to the credential-revocation case reported in #601, but the mock exercises a generic storage outage, not credential rejection specifically.

**Restart count before outage:** 0

**Wait:** 90 seconds for the registry's storage health check to detect the failure.

---

### S3: Assert fix — no CrashLoopBackOff, pod Running+NotReady, CR Error

**Observed output (after 90s):**
```
NAME                             READY   STATUS    RESTARTS   AGE
dockerregistry-d44758996-cfxg5   0/1     Running   0          11m
```

**Pod events:**
```
Warning  Unhealthy  6s (x10 over 86s)  kubelet  Readiness probe failed: HTTP probe failed with statuscode: 503
```
(No `Killing` events, no container restarts — liveness tcpSocket passes; only readiness fails.)

**CR status:**
```yaml
status:
  state: Error
  conditions:
  - type: DeploymentFailure
    status: "True"
    reason: DeploymentReplicaFailure
    message: Deployment does not have minimum availability.
    lastTransitionTime: "2026-12-08T22:23:10Z"
  - type: Installed
    status: "True"
  - type: Configured
    status: "True"
```

**Assertions:**
- PASS: pod NOT in `CrashLoopBackOff` (waiting.reason = `""`)
- PASS: pod `phase=Running`
- PASS: pod `ready=false` (readiness probe returns 503)
- PASS: restart count flat (`before=0, after=0`)
- PASS: CR `state=Error`
- PASS: `DeploymentFailure` condition `status=True, reason=DeploymentReplicaFailure`

---

### S4: Recovery — restore creds, pod Ready, CR Ready, condition cleared

**Method:** Restarted LocalStack pod with the original valid credentials (`minio-admin / minio-pass1234`). Re-created the `registry` bucket (LocalStack restarts without persistent data). The in-cluster Secret was unchanged throughout.

**Observed recovery timeline:**
```
[1] pod phase=Running ready=false CR state=Error
[2] pod phase=Running ready=true CR state=Error
[3] pod phase=Running ready=true CR state=Ready
```
Recovery completed within ~15 seconds.

**CR status after recovery:**
```yaml
status:
  state: Ready
  conditions:
  - type: Installed
    status: "True"
  - type: Configured
    status: "True"
  # DeploymentFailure condition is completely absent (removed by operator)
```

**Post-recovery push:** in-cluster `crane copy` Job for `verify-601:s4` completed successfully.

**Assertions:**
- PASS: pod returned to `1/1 Running`
- PASS: CR returned to `state: Ready`
- PASS: `DeploymentFailure` condition removed (not present in `.status.conditions`)

---

### S5: Bad-creds-at-install — fresh CR with wrong creds from the start

**Method:** Deleted the existing DockerRegistry CR, waited for cleanup, created a new CR referencing a Secret `s3-bad-creds` (`accessKey=WRONG_ACCESS_KEY, secretKey=WRONG_SECRET_KEY`).

**Observed behavior:**
- Pod initially starts and briefly passes readiness (before storage health check threshold triggers)
- After ~30s (3 health check failures × 10s interval), pod transitions to `0/1 Running`
- CR transitions: `Processing → Ready → Error`

**Final observed state (after ~90s):**
```
NAME                              READY   STATUS    RESTARTS   AGE
dockerregistry-5fd6d9ff9d-2w6jj   0/1     Running   0          89s

CR state: Error
DeploymentFailure: True, reason=DeploymentReplicaFailure, message="Deployment does not have minimum availability."
Restart count: 0
```

**Assertions:**
- PASS: pod NOT in `CrashLoopBackOff`
- PASS: pod `phase=Running`
- PASS: pod `ready=false`
- PASS: CR `state=Error`
- PASS: `DeploymentFailure` condition `status=True`

---

## Summary

| Scenario | Result |
|----------|--------|
| S1: Baseline (pod Ready, CR Ready, push works) | PASS |
| S2: Runtime storage outage (storagedriver health failure) | PASS (setup) |
| S3: No CrashLoopBackOff + CR=Error+DeploymentFailure | PASS |
| S4: Recovery (pod Ready, CR Ready, condition cleared) | PASS |
| S5: Bad-creds-at-install (pod Running+NotReady, CR Error) | PASS |

**All 5 scenarios passed.**

## Evidence / Notes

### Failure-cause legibility

The fix gates on any storagedriver health-check error: the registry's `health.storagedriver` block calls `Stat("/")` on the configured backend; any non-PathNotFound error causes the global health endpoint to return 503. Runtime credential revocation, out-of-credits, and bucket-unreachable all drive this identical code path and produce identical pod behavior (readiness 503, liveness tcpSocket stays up, no container restart). The e2e proves the OUTCOME — no crashloop, pod NotReady, CR Error — but does not capture the literal storagedriver error line. To confirm the failure cause on a future run, grep the registry pod logs for `storage driver health check` or `response error` during the outage window. This is recommended as evidence on the next full cluster run.

## Concerns / Deviations

1. **S3 `forcepathstyle` not in operator CR spec or chart values:** The distribution registry v3 S3 driver defaults to virtual-hosted style. For custom endpoints (MinIO, LocalStack), `REGISTRY_STORAGE_S3_FORCEPATHSTYLE=true` is required. This is not currently exposed in the `DockerRegistry` CR spec or chart values. The env var was manually patched onto the Deployment for this e2e run. A follow-up should add `StorageS3.ForcePathStyle bool` to the CR spec and thread it through the flags builder and chart template.

2. **S3 mock image pull restrictions:** `quay.io/minio/minio` and `minio/minio:latest` from Docker Hub were both unavailable (401 / access denied) in the test environment. LocalStack (`localstack/localstack:3.0` from Docker Hub) was used instead — it provides a fully S3-compatible API and is more stable as a test dependency.

3. **Bucket loss on LocalStack restart:** LocalStack stores data in memory by default; restarting it clears all buckets. The test recreates the `registry` bucket after each LocalStack restart. In production MinIO/S3 this would not be an issue.

4. **Deployment patch persistence:** The `REGISTRY_STORAGE_S3_FORCEPATHSTYLE=true` env var was added via `kubectl patch` with the default field manager. The operator uses its own field manager via server-side apply, so the extra env var is preserved across operator reconciliations. This is a quirk of field ownership and may break if the operator ever switches to a full replacement apply strategy.

5. **No negative control:** The harness runs only against the fixed chart (tcpSocket liveness). It does not run the old httpGet-liveness chart to show it WOULD crashloop. The restart-count==0 assertion is strict (`-eq`) and meaningful, but is near-tautological once liveness is tcpSocket — tcpSocket can never kill the container for a storage error. A future run should capture a before/after comparison against the old probe configuration as a true negative control.

6. **S3 single-instant sampling (race window):** Scenario S3 samples pod-ready and CR-state at a point in time after a fixed 90s sleep, which can race the ~30s readiness-flip window if timing varies. S5 already polls to condition. S3 should be converted to poll-to-condition — asserting the target state is stable across two samples ~5s apart — on the next revision to eliminate the sampling race.

## Teardown

```bash
./03-teardown.sh
# or:
make delete-k3d CLUSTER_NAME=dr601 REGISTRY_PORT=5099
```
