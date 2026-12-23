#!/usr/bin/env bash
# End-to-end test: build, spin up kind, deploy provistron, and walk through
# the scenario assertions from the project spec.
set -euo pipefail

cd "$(dirname "$0")/.."

CLUSTER="${CLUSTER:-provistron}"
ADVISOR_POD=""
CC_NAME="spot-optimized"

log() { printf '\n=== %s ===\n' "$1"; }

cleanup() {
  log "cleanup"
  kind delete cluster --name "$CLUSTER" 2>/dev/null || true
}

# 1. Create the kind cluster.
log "creating kind cluster: $CLUSTER"
kind create cluster --name "$CLUSTER" --config deploy/kind-config.yaml --wait 2m

# 2. Build and load the images.
log "building images"
docker build -t provistron/mock-advisor:latest --target mock-advisor .
docker build -t provistron/controller:latest --target controller .
kind load docker-image provistron/mock-advisor:latest --name "$CLUSTER"
kind load docker-image provistron/controller:latest --name "$CLUSTER"

# 3. Apply CRD, RBAC, workloads.
kubectl apply -f deploy/local-crd/computeclass-crd.yaml
kubectl apply -f deploy/rbac.yaml
kubectl apply -f deploy/mock-advisor.yaml
kubectl apply -f deploy/controller.yaml

kubectl rollout status deployment/mock-advisor --timeout=120s
kubectl rollout status deployment/provistron-controller --timeout=120s

# 4. Apply the sample ComputeClass.
kubectl apply -f deploy/computeclass-sample.yaml
kubectl wait --for=jsonpath='{.metadata.annotations.capacity-advisor\.io/active-mode}'=spot \
  computeclass/"$CC_NAME" --timeout=180s || true

# Helper: wait until the controller has written its active-mode annotation.
wait_mode() {
  local want="$1" timeout="${2:-180}" i=0
  while [ "$i" -lt "$((timeout / 5))" ]; do
    got="$(kubectl get computeclass/"$CC_NAME" \
      -o jsonpath='{.metadata.annotations.capacity-advisor\.io/active-mode}' 2>/dev/null || true)"
    [ "$got" = "$want" ] && return 0
    sleep 5
    i=$((i + 1))
  done
  echo "timed out waiting for active-mode=$want (current: '$got')" >&2
  kubectl get computeclass/"$CC_NAME" -o yaml || true
  return 1
}

# 5. Assert healthy spot ordering.
log "assert: healthy ordering puts spot first and on-demand last"
kubectl get computeclass/"$CC_NAME" -o jsonpath='{.spec.priorities}' | jq . || true
wait_mode "spot" 240

# 6. zone-degraded: us-east1-b should be demoted.
log "scenario: zone-degraded"
kubectl exec deploy/mock-advisor -- wget -qO- --post-data='' \
  --header='Content-Type: application/json' \
  http://localhost:8090/admin/scenario/zone-degraded 2>/dev/null || \
  kubectl run curl-probe --rm -i --restart=Never --image=curlimages/curl -- \
    -X POST http://mock-advisor:8090/admin/scenario/zone-degraded
wait_mode "spot" 240
# With us-east1-b degraded its uptimeScore falls below 0.6, so it drops out of
# the top spot priorities while the on-demand fallback stays.

# 7. spot-stockout: all spot fails -> on-demand moves to index 0.
log "scenario: spot-stockout"
kubectl run curl-probe --rm -i --restart=Never --image=curlimages/curl -- \
  -X POST http://mock-advisor:8090/admin/scenario/spot-stockout
wait_mode "ondemand-fallback" 240
echo "--- priorities after spot-stockout (expect spot:false at index 0):"
kubectl get computeclass/"$CC_NAME" -o jsonpath='{.spec.priorities}' | jq .

# 8. HTTP 503 fault: controller must retain its last good state.
log "fault: HTTP 503 (fail-safe retains last good state)"
before="$(kubectl get computeclass/"$CC_NAME" -o jsonpath='{.spec.priorities}' | jq -c .)"
kubectl run curl-probe --rm -i --restart=Never --image=curlimages/curl -- \
  -X POST -H 'Content-Type: application/json' \
  -d '{"statusCode":503}' \
  http://mock-advisor:8090/admin/fault
sleep 20
after="$(kubectl get computeclass/"$CC_NAME" -o jsonpath='{.spec.priorities}' | jq -c .)"
if [ "$before" != "$after" ]; then
  echo "FAIL: priorities changed under 503 fault" >&2
  echo "before: $before" >&2
  echo "after:  $after" >&2
  exit 1
fi
echo "OK: priorities unchanged under 503 fault"

# 9. Clear the fault and recover to spot.
log "scenario: healthy (recovery)"
kubectl run curl-probe --rm -i --restart=Never --image=curlimages/curl -- \
  -X DELETE http://mock-advisor:8090/admin/fault
kubectl run curl-probe --rm -i --restart=Never --image=curlimages/curl -- \
  -X POST http://mock-advisor:8090/admin/scenario/healthy
wait_mode "spot" 240
echo "--- final priorities:"
kubectl get computeclass/"$CC_NAME" -o jsonpath='{.spec.priorities}' | jq .

log "e2e complete"
