#!/usr/bin/env bash
# Authenticated discovery against a disposable Kubernetes API and real Collector.
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)"
chart="$root/examples/observability/worker-collector"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/cvk-discovery.XXXXXX")"
cluster="cvk-discovery-$(date +%s)-$$"
export KUBECONFIG="$tmp/kubeconfig"
owned=false
forward_pid=""
cleanup() {
  status=$?
  trap - EXIT
  if [ "$status" -ne 0 ] && [ "$owned" = true ]; then
    kubectl get pods -A -o wide || true
    kubectl -n cvk-observability logs deploy/discovery-worker-collector --tail=100 || true
    kubectl -n cvk-devices logs combined -c cisco-vk --tail=60 || true
    kubectl get events -A --field-selector type=Warning || true
  fi
  if [ -n "$forward_pid" ]; then kill "$forward_pid" 2>/dev/null || true; fi
  if [ "$owned" = true ]; then kind delete cluster --name "$cluster"; fi
  if [ -n "${image:-}" ]; then docker image rm "$image" >/dev/null 2>&1 || true; fi
  rm -rf "$tmp"
  exit "$status"
}
trap cleanup EXIT
for tool in go docker kind kubectl helm python3 curl; do command -v "$tool" >/dev/null; done
cd "$root"
case "$(docker info --format '{{.Architecture}}')" in
  aarch64|arm64) arch=arm64 ;;
  x86_64|amd64) arch=amd64 ;;
  *) echo "Unsupported Docker architecture" >&2; exit 1 ;;
esac
CGO_ENABLED=0 go build -trimpath -o "$tmp/fixture-native" ./internal/workerdiscovery/testdata/fixture
"$tmp/fixture-native" --mode=certs --output="$tmp/tls"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$tmp/fixture" ./internal/workerdiscovery/testdata/fixture
cat > "$tmp/Dockerfile" <<'EOF'
FROM scratch
COPY fixture /fixture
USER 65532:65532
ENTRYPOINT ["/fixture"]
EOF
image="cvk-discovery-fixture:$$"
docker build -q -t "$image" "$tmp" >/dev/null
if kind get clusters 2>/dev/null | grep -Fxq "$cluster"; then
  echo "Refusing to reuse existing cluster $cluster" >&2; exit 1
fi
owned=true
kind create cluster --name "$cluster" --wait 120s --image \
  "${KIND_NODE_IMAGE:-kindest/node:v1.35.0@sha256:4613778f3cfcd10e615029370f5786704559103cf27bef934597ba562b269661}"
kind load docker-image "$image" --name "$cluster"
for namespace in cvk-observability cvk-devices cvk-adapters cvk-other; do
  kubectl create namespace "$namespace"
  kubectl -n "$namespace" create secret generic fixture-tls --from-file="$tmp/tls/ca.crt" \
    --from-file="$tmp/tls/tls.crt" --from-file="$tmp/tls/tls.key"
done
kubectl -n cvk-observability create secret generic sink-auth --from-literal=authorization='Bearer fixture-sink-token'
python3 "$chart/tests/fixtures.py" manifests "$image" | kubectl apply -f -
kubectl -n cvk-observability wait --for=condition=Ready pod/sink --timeout=120s
kubectl -n cvk-devices wait --for=condition=Ready pod/combined pod/app --timeout=120s
kubectl -n cvk-adapters wait --for=condition=Ready pod/adapter --timeout=120s
kubectl -n cvk-devices wait --for=condition=Ready pod/foreign-manager pod/regex-neighbor --timeout=120s
kubectl -n cvk-other wait --for=condition=Ready pod/foreign-namespace --timeout=120s
cat > "$tmp/values.yaml" <<'EOF'
discovery:
  namespaces: [cvk-devices, cvk-adapters]
  managerNamespace: cvk-system
  managerName: fixture
kubeletResources:
  enabled: true
  nodeNames: [edge.a, edge.b]
tls:
  servingCASecret: {name: fixture-tls}
  serverName: cvk-worker.metrics.test
export:
  endpoint: https://sink.cvk-observability.svc:8443
  caSecret: {name: fixture-tls}
  authorizationSecret: {name: sink-auth}
EOF
helm upgrade --install discovery "$chart" -n cvk-observability -f "$tmp/values.yaml" --wait --timeout 5m

# Verify namespace and exact-node grants through the live API authorizer.
reader=system:serviceaccount:cvk-observability:discovery-worker-collector
test "$(kubectl auth can-i list pods -n cvk-devices --as="$reader")" = yes
test "$(kubectl auth can-i list pods -n cvk-other --as="$reader" || true)" = no
test "$(kubectl auth can-i get nodes/edge.a --subresource=metrics --as="$reader")" = yes
test "$(kubectl auth can-i get nodes/edgexa --subresource=metrics --as="$reader" || true)" = no
test "$(kubectl auth can-i get nodes/edge.a --subresource=proxy --as="$reader" || true)" = no

probe() {
  kubectl -n cvk-devices exec "$@" combined -c cisco-vk -- /fixture --mode=probe \
    --url=https://127.0.0.1:8080/metrics "${probe_args[@]}"
}
probe_args=(--expected-status=401)
probe
probe_args=(--token-stdin --expected-status=401)
kubectl -n cvk-observability create token discovery-worker-collector --audience=wrong-audience | probe -i
probe_args=(--token-stdin --expected-status=403)
kubectl -n cvk-devices create token worker --audience=cisco-vk-worker | probe -i
probe_args=(--token-stdin --expected-status=200)
kubectl -n cvk-observability create token discovery-worker-collector --audience=cisco-vk-worker | probe -i

kubectl -n cvk-observability port-forward service/sink :8443 > "$tmp/forward.log" 2>&1 &
forward_pid=$!
for ((attempt=0; attempt<30; attempt++)); do
  port="$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) ->.*/\1/p' "$tmp/forward.log" | head -1)"
  if [ -n "$port" ]; then break; fi
  sleep 1
done
test -n "$port"
verify() {
  for ((attempt=0; attempt<45; attempt++)); do
    curl --silent --show-error --fail --noproxy '*' --cacert "$tmp/tls/ca.crt" \
      -H 'Authorization: Bearer fixture-sink-token' "https://localhost:$port/snapshot" > "$tmp/snapshot.json"
    kubectl get pods -A -o json > "$tmp/pods.json"
    if python3 "$chart/tests/fixtures.py" verify "$tmp/snapshot.json" "$tmp/pods.json" "$@" > "$tmp/verify.log" 2>&1; then
      cat "$tmp/verify.log"; return 0
    fi
    sleep 2
  done
  cat "$tmp/verify.log" >&2
  return 1
}
verify
python3 "$chart/tests/fixtures.py" added "$image" | kubectl apply -f -
verify added
echo 'Authenticated worker discovery, authorization, TLS, and OTLP integration passed.'
