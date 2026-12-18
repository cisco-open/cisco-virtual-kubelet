#!/usr/bin/env bash
# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
# Rehearse a December upgrade and rollback on a private, disposable kind cluster.
# The FAKE driver tests Kubernetes object continuity, not IOS-XE persistence.
set -euo pipefail
cd "$(dirname "$0")/../../.."
for t in kind kubectl helm docker shasum jq curl openssl go; do command -v "$t" >/dev/null; done
cluster="cvk-january-$$-$(date +%s)"
ns=cvk-upgrade
node=cvk-upgrade-fake
chart=charts/cisco-virtual-kubelet
baseline=ghcr.io/cisco-open/cisco-virtual-kubelet:v2026.12.0
candidate="${CVK_TEST_IMAGE:?Set CVK_TEST_IMAGE to a locally built, tagged candidate image}"
repo=${candidate%:*}
tag=${candidate##*:}
[[ "$candidate" == *:* && -n "$repo" && -n "$tag" && "$tag" != latest && "$candidate" != "$baseline" && "$candidate" != *@* && "$tag" != */* ]]
tmp=$(mktemp -d "${TMPDIR:-/tmp}/cvk-january.XXXXXXXX")
export KUBECONFIG="$tmp/kubeconfig"
owned=false
forward_pid=""
stop_forward() {
  if [[ -n "$forward_pid" ]]; then
    kill "$forward_pid" 2>/dev/null || true
    wait "$forward_pid" 2>/dev/null || true
    forward_pid=""
  fi
}
cleanup() {
  code=$?
  trap - EXIT
  stop_forward
  if [[ "$owned" == true ]]; then
    if [[ "$code" != 0 ]]; then
      kubectl -n "$ns" get deployments,pods -o wide || true
      kubectl -n "$ns" get events --field-selector type=Warning || true
    fi
    kind delete cluster --name "$cluster" || code=1
  fi
  rm -rf "$tmp"
  exit "$code"
}
trap cleanup EXIT
helm version --short
go build -o "$tmp/plugin" ./tools/kubectl-ciscovk
helm pull oci://ghcr.io/cisco-open/charts/cisco-virtual-kubelet --version 2026.12.0 --destination "$tmp"
echo "17d6b04fec0f6e45920cf458b0edfa117cd32ca8a413f27b8285b58b6df45e74  $tmp/cisco-virtual-kubelet-2026.12.0.tgz" | shasum -a 256 -c -
docker image inspect "$candidate" --format 'Candidate image {{.Id}}'
docker image inspect "$baseline" >/dev/null 2>&1 || docker pull "$baseline"
docker image inspect "$baseline" --format '{{json .RepoDigests}}' | jq -e 'index("ghcr.io/cisco-open/cisco-virtual-kubelet@sha256:143cde3ff6fcff66d7bc0006bb8a612490842457a83d710e6bb74c6801f41e37") != null' >/dev/null
clusters=$(kind get clusters)
if grep -Fxq "$cluster" <<<"$clusters"; then echo "Refusing to reuse $cluster" >&2; exit 1; fi
owned=true
kind create cluster --name "$cluster" --image "${KIND_NODE_IMAGE:-kindest/node:v1.35.0}" --wait 120s
test "$(kubectl config current-context)" = "kind-$cluster"
# Export just the native image. A multi-arch registry index in Docker's
# local store may refer to other platform layers that were never pulled.
platform=$(docker image inspect "$candidate" --format '{{.Os}}/{{.Architecture}}')
for image in "$baseline" "$candidate"; do
  if docker save --help | grep -q -- '--platform'; then
    docker save --platform "$platform" -o "$tmp/image.tar" "$image"
  else
    docker save -o "$tmp/image.tar" "$image"
  fi
  kind load image-archive "$tmp/image.tar" --name "$cluster"
done
helm install cvk "$tmp/cisco-virtual-kubelet-2026.12.0.tgz" --namespace "$ns" --create-namespace \
  --set image.pullPolicy=IfNotPresent --wait --timeout 180s
kubectl -n "$ns" apply -f - <<YAML
apiVersion: cisco.vk/v1alpha1
kind: CiscoDevice
metadata:
  name: $node
spec:
  driver: FAKE
  address: 192.0.2.1
  username: probe
  maxPods: 2
YAML
for _ in $(seq 1 60); do
  worker=$(kubectl -n "$ns" get deploy -o json | jq -r --arg node "$node" '.items[] | select(any(.metadata.ownerReferences[]?; .kind=="CiscoDevice" and .name==$node)) | .metadata.name')
  [[ -n "$worker" ]] && break
  sleep 2
done
test -n "$worker"
kubectl -n "$ns" rollout status deployment/"$worker" --timeout=120s
kubectl wait --for=condition=Ready node/"$node" --timeout=120s
kubectl -n "$ns" apply -f - <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: maintained
spec:
  nodeName: $node
  tolerations:
    - operator: Exists
  containers:
    - name: app
      image: registry.k8s.io/pause:3.10
YAML
kubectl -n "$ns" wait --for=condition=Ready pod/maintained --timeout=120s
node_uid=$(kubectl get node "$node" -o jsonpath='{.metadata.uid}')
pod_uid=$(kubectl -n "$ns" get pod maintained -o jsonpath='{.metadata.uid}')
echo "December virtual Node $node_uid and workload Pod $pod_uid"
inventory() {
  "$tmp/plugin" preflight -n "$ns" --node "$node" -o json | jq -e --argjson expected "$1" --arg uid "$pod_uid" '
    .artifactSchema==$expected and (.pods|length)==1 and .pods[0].pod=="maintained" and
    .pods[0].uid==$uid and .pods[0].ready=="True" and .pods[0].appImageConverged=="Missing"'
}
inventory false
"$tmp/plugin" preflight -n "$ns" --node "$node" -o prometheus > "$tmp/metrics"
grep -Fq "uid=\"$pod_uid\",status=\"Missing\"} 1" "$tmp/metrics"
if command -v promtool >/dev/null; then promtool check metrics < "$tmp/metrics"; fi
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj /CN=worker.cvk.test -addext subjectAltName=DNS:worker.cvk.test \
  -keyout "$tmp/tls.key" -out "$tmp/tls.crt" >/dev/null 2>&1
kubectl -n "$ns" create secret tls worker-serving --cert="$tmp/tls.crt" --key="$tmp/tls.key"
kubectl -n "$ns" create sa worker-reader
kubectl -n "$ns" create sa denied
kubectl create clusterrole worker-reader --verb=get --resource=nodes/metrics --resource-name="$node"
kubectl create clusterrolebinding worker-reader --clusterrole=worker-reader --serviceaccount="$ns:worker-reader"
kubectl apply --server-side --force-conflicts -f "$chart/crds/" >/dev/null
kubectl wait --for=condition=Established -f "$chart/crds/" --timeout=60s >/dev/null
helm upgrade cvk "$chart" -n "$ns" --reset-values --set-string image.repository="$repo" --set-string image.tag="$tag" \
  --set image.pullPolicy=IfNotPresent --set workerEndpoints.servingCertSecretName=worker-serving --wait --timeout 180s
continuity() {
  local expected=$1
  kubectl -n "$ns" wait --for="jsonpath={.spec.template.spec.containers[0].image}=$expected" deployment/"$worker" --timeout=180s
  kubectl -n "$ns" rollout status deployment/"$worker" --timeout=180s
  kubectl wait --for=condition=Ready node/"$node" --timeout=120s
  kubectl -n "$ns" wait --for=condition=Ready pod/maintained --timeout=120s
  test "$(kubectl get node "$node" -o jsonpath='{.metadata.uid}')" = "$node_uid"
  test "$(kubectl -n "$ns" get pod maintained -o jsonpath='{.metadata.uid}')" = "$pod_uid"
  inventory true
  echo "Ready with original Node and Pod UIDs under $expected"
}
continuity "$candidate"
start_forward() {
  kubectl -n "$ns" port-forward --address 127.0.0.1 deployment/"$worker" :10250 > "$tmp/forward.log" 2>&1 &
  forward_pid=$!
  for _ in $(seq 1 30); do
    port=$(sed -nE 's/^Forwarding from 127\.0\.0\.1:([0-9]+) -> 10250$/\1/p' "$tmp/forward.log" | head -1)
    [[ -n "$port" ]] && return
    sleep 1
  done
  cat "$tmp/forward.log" >&2
  return 1
}
check() {
  local expected=$1 actual
  actual=$(curl --noproxy '*' -sS -o "$tmp/response" -w '%{http_code}' --max-time 15 --cacert "$tmp/tls.crt" \
    --resolve "worker.cvk.test:$port:127.0.0.1" -H @- "https://worker.cvk.test:$port/metrics/resource")
  echo "Expected HTTP $expected, got $actual"
  test "$actual" = "$expected"
  if [[ "$expected" == 200 ]]; then grep -q '^# HELP ' "$tmp/response"; fi
}
token() {
  kubectl -n "$ns" create token "$1" --audience="$2" --duration=10m | sed 's/^/Authorization: Bearer /'
}
start_forward
check 401 </dev/null
token worker-reader other-audience | check 401
token denied cisco-vk-worker | check 403
token worker-reader cisco-vk-worker | check 200
stop_forward
# A rollout restart annotation can be reconciled away by the manager.
# Replace only the named, synthetic worker and wait for a new Ready UID.
ready_worker() {
  kubectl -n "$ns" get pods -l "app.kubernetes.io/instance=$node" -o json |
    jq -r --arg image "$candidate" '[.items[] |
      select(.metadata.deletionTimestamp==null and .spec.containers[0].image==$image and
        any(.status.conditions[]?; .type=="Ready" and .status=="True"))] |
      if length==1 then .[0].metadata | [.name,.uid] | @tsv else empty end'
}
read -r worker_name previous_worker <<<"$(ready_worker)"
test -n "$previous_worker"
test "$(kubectl config current-context)" = "kind-$cluster"
kubectl -n "$ns" delete pod "$worker_name" --timeout=90s
for _ in $(seq 1 90); do
  read -r worker_name next_worker <<<"$(ready_worker)"
  if [[ -n "$next_worker" && "$next_worker" != "$previous_worker" ]]; then break; fi
  sleep 2
done
test -n "$next_worker" && test "$next_worker" != "$previous_worker" || exit 1
echo "Worker changed from $previous_worker to $next_worker"
continuity "$candidate"
start_forward
token worker-reader cisco-vk-worker > "$tmp/reader"
check 200 < "$tmp/reader"
kubectl delete clusterrolebinding worker-reader
# Wait for API authorization to observe the removal, then replay the same token.
for _ in $(seq 1 15); do
  if ! kubectl auth can-i get nodes/"$node" --subresource=metrics --as="system:serviceaccount:$ns:worker-reader" --quiet; then break; fi
  sleep 1
done
check 403 < "$tmp/reader"
stop_forward
helm rollback cvk 1 -n "$ns" --wait --timeout 180s
continuity "$baseline"
echo "PASS: December upgrade, worker restart, authorization and rollback (FAKE)"
