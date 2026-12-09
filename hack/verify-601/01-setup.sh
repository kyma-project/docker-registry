#!/usr/bin/env bash
# 01-setup.sh — Stand up k3d cluster + LocalStack S3 mock + operator (issue #601 e2e)
#
# Usage: ./01-setup.sh
# Idempotent: re-running deletes the old dr601 cluster and starts fresh.
#
# Prerequisites: docker, k3d, kubectl
# The operator image is built from the current working tree and loaded into the
# cluster via `k3d image import`, so no external registry is needed.
#
# S3 backend: LocalStack 3.0 (available from docker.io/localstack/localstack:3.0)
# Note: quay.io/minio/minio was unavailable (401) during development; LocalStack
# provides an identical S3-compatible API.
#
# S3 path-style: distribution registry v3 uses virtual-hosted S3 style by default.
# LocalStack requires path-style requests. After operator deploy we patch the
# Deployment with REGISTRY_STORAGE_S3_FORCEPATHSTYLE=true. The operator's
# server-side apply with its own field manager does not remove this extra env var.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CLUSTER_NAME="dr601"
REGISTRY_PORT="5099"
IMG="k3d-${CLUSTER_NAME}-registry:${REGISTRY_PORT}/dockerregistry-operator:e2e"
DR_NS="docker-registry"

echo "=== [01-setup] REPO_ROOT=${REPO_ROOT}"
echo "=== [01-setup] Creating k3d cluster ${CLUSTER_NAME} ..."

cd "${REPO_ROOT}"
# create-k3d deletes the old cluster first (see k3d.mk)
make create-k3d CLUSTER_NAME="${CLUSTER_NAME}" REGISTRY_PORT="${REGISTRY_PORT}"

# Switch kubectl context
kubectl config use-context "k3d-${CLUSTER_NAME}"

echo "=== [01-setup] Ensuring LocalStack image is available ..."
if ! docker image inspect localstack/localstack:3.0 >/dev/null 2>&1; then
  docker pull localstack/localstack:3.0
fi
if ! docker image inspect amazon/aws-cli:latest >/dev/null 2>&1; then
  docker pull amazon/aws-cli:latest
fi
if ! docker image inspect gcr.io/go-containerregistry/crane:latest >/dev/null 2>&1; then
  docker pull gcr.io/go-containerregistry/crane:latest
fi

echo "=== [01-setup] Loading images into k3d cluster ${CLUSTER_NAME} ..."
k3d image import localstack/localstack:3.0 amazon/aws-cli:latest gcr.io/go-containerregistry/crane:latest \
  -c "${CLUSTER_NAME}"

echo "=== [01-setup] Deploying LocalStack (S3 mock) ..."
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
      value: "minio-admin"
    - name: AWS_SECRET_ACCESS_KEY
      value: "minio-pass1234"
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

echo "=== [01-setup] Waiting for LocalStack to be Ready ..."
kubectl wait pod/localstack -n "${DR_NS}" --for=condition=Ready --timeout=120s

echo "=== [01-setup] Creating bucket 'registry' in LocalStack ..."
kubectl apply -n "${DR_NS}" -f - <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  name: create-bucket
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
          value: "minio-admin"
        - name: AWS_SECRET_ACCESS_KEY
          value: "minio-pass1234"
        - name: AWS_DEFAULT_REGION
          value: "us-east-1"
        command:
        - /bin/sh
        - -ec
        - |
          aws --endpoint-url http://localstack:4566 s3 mb s3://registry --region us-east-1 || true
          echo "Bucket ready."
YAML

kubectl wait job/create-bucket -n "${DR_NS}" --for=condition=Complete --timeout=60s

echo "=== [01-setup] Creating S3 credentials Secret ..."
# Secret key names read by the operator: accessKey / secretKey (see storage.go prepareS3Storage)
kubectl -n "${DR_NS}" create secret generic s3-creds \
  --from-literal=accessKey="minio-admin" \
  --from-literal=secretKey="minio-pass1234" \
  --dry-run=client -o yaml | kubectl apply -f -

echo "=== [01-setup] Building operator image from working tree ..."
make -C "${REPO_ROOT}/components/operator" docker-build IMG="${IMG}"

echo "=== [01-setup] Loading operator image into k3d cluster ${CLUSTER_NAME} ..."
k3d image import "${IMG}" -c "${CLUSTER_NAME}"

echo "=== [01-setup] Deploying operator ..."
IMG="${IMG}" make -C "${REPO_ROOT}/components/operator" deploy

echo "=== [01-setup] Waiting for operator Deployment to become Available ..."
kubectl wait deployment/dockerregistry-operator -n "${DR_NS}" \
  --for=condition=Available --timeout=120s

echo "=== [01-setup] Applying DockerRegistry CR with VALID LocalStack S3 creds ..."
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
      secretName: s3-creds
YAML

echo "=== [01-setup] Waiting for initial registry Deployment rollout ..."
# Wait for the deployment to exist first
for i in $(seq 1 24); do
  if kubectl get deployment/dockerregistry -n "${DR_NS}" >/dev/null 2>&1; then
    break
  fi
  sleep 5
done
kubectl rollout status deployment/dockerregistry -n "${DR_NS}" --timeout=120s || true

echo "=== [01-setup] Patching registry Deployment with REGISTRY_STORAGE_S3_FORCEPATHSTYLE=true ..."
# distribution registry v3 uses virtual-hosted S3 style by default; custom endpoints
# (LocalStack) require path-style. The operator's server-side apply preserves this
# extra env var because it uses a different field manager.
kubectl patch deployment dockerregistry -n "${DR_NS}" --type=json -p='[
  {"op": "add", "path": "/spec/template/spec/containers/0/env/-", "value": {
    "name": "REGISTRY_STORAGE_S3_FORCEPATHSTYLE",
    "value": "true"
  }}
]'

kubectl rollout status deployment/dockerregistry -n "${DR_NS}" --timeout=120s

echo "=== [01-setup] Waiting up to 3 min for DockerRegistry CR to reach Ready ..."
for i in $(seq 1 36); do
  STATE=$(kubectl get dockerregistry default -n "${DR_NS}" -o jsonpath='{.status.state}' 2>/dev/null || echo "")
  echo "  [${i}/36] state=${STATE}"
  if [ "${STATE}" = "Ready" ]; then
    echo "=== [01-setup] CR is Ready!"
    break
  fi
  sleep 5
done

STATE=$(kubectl get dockerregistry default -n "${DR_NS}" -o jsonpath='{.status.state}' 2>/dev/null || echo "")
if [ "${STATE}" != "Ready" ]; then
  echo "ERROR: CR did not reach Ready after 3 min. Final state: ${STATE}"
  kubectl get dockerregistry default -n "${DR_NS}" -o yaml
  kubectl get pods -n "${DR_NS}"
  exit 1
fi

echo "=== [01-setup] Setting up crane docker config for in-cluster push tests ..."
REG_USER=$(kubectl get secret dockerregistry-config -n "${DR_NS}" -o jsonpath='{.data.username}' | base64 -d)
REG_PASS=$(kubectl get secret dockerregistry-config -n "${DR_NS}" -o jsonpath='{.data.password}' | base64 -d)
PUSH_ADDR="dockerregistry.${DR_NS}.svc.cluster.local:5000"
AUTH_B64=$(printf "%s:%s" "${REG_USER}" "${REG_PASS}" | base64 -w 0)
CONFIG_JSON="{\"auths\":{\"${PUSH_ADDR}\":{\"auth\":\"${AUTH_B64}\"}}}"
kubectl create configmap crane-config \
  --from-literal='config.json'="${CONFIG_JSON}" \
  -n "${DR_NS}" \
  --dry-run=client -o yaml | kubectl apply -f -

echo "=== [01-setup] DONE. Cluster=${CLUSTER_NAME}, state=Ready."
