# Authenticated worker metrics discovery

CVK discovers workers through their Kubernetes Pods. This covers combined and
split device workers and controller adapters, including workers that never
register a virtual Node. Use either the optional PodMonitors or the standalone
OpenTelemetry Collector reference below, and disable overlapping scrape jobs.
Manager metrics, MDT/OTLP pushes, logs, and traces remain separate pipelines.

## Worker discovery contract

The manager adds discovery metadata to generated Pod templates without changing
Deployment selectors. Updating the manager/image rolls Standard workers and
uses the existing revision and replacement fencing for Managed workers.

| Runtime | Port and path | Identity |
| --- | --- | --- |
| Combined IOS XE/NX-OS, configuration enabled | HTTPS `metrics` (8080), `/metrics`; optional HTTPS `kubelet` (10250), `/metrics/resource` | CiscoDevice and virtual Node |
| App-hosting-only worker | HTTPS `kubelet` (10250), `/metrics/resource` | CiscoDevice and virtual Node |
| Network-management-only IOS XE/NX-OS worker | HTTPS `metrics` (8080), `/metrics` | CiscoDevice; no virtual Node |
| Controller adapter | HTTPS `metrics` (8080), `/metrics` | NetworkController; no virtual Node |

AP and FAKE app drivers expose resource metrics only. Aggregator mode removes
the per-device configuration listener. XR and OPENCONFIG placeholder drivers
do not reach a listener and advertise neither scrape port. Named ports describe
implemented listeners; collection still reports `up=0` when a listener fails.

Every generated worker has `telemetry.cisco.vk/worker: "true"` and a
`telemetry.cisco.vk/worker-mode` label. The Helm manager sets
`CISCO_VK_METRICS_MANAGER_NAMESPACE` to its release namespace and
`CISCO_VK_METRICS_MANAGER_NAME` to its chart fullname; these become the
`telemetry.cisco.vk/manager-namespace` and `manager-name` Pod labels.
Standalone managers must set both variables to enable installation-scoped
discovery. With both absent, ownership labels are omitted; partial or invalid
settings fail worker generation. Do not assign the same pair to independent
manager installations.

The `telemetry.cisco.vk/` annotations carry `device-name`, `device-namespace`,
`device-uid`, and, for app-capable workers, `virtual-node-name`. Adapters carry
`controller-name`, `controller-namespace`, and `controller-uid` instead. The
actual host remains the Pod's Kubernetes Node. A managed device, its virtual
Node, and the host running its worker are different identities.

Device workers also project the three `device-*` annotations into the
`CISCO_VK_TELEMETRY_DEVICE_NAME`, `CISCO_VK_TELEMETRY_DEVICE_NAMESPACE`, and
`CISCO_VK_TELEMETRY_DEVICE_UID` environment variables. VK/MDT OTel resource
builders use that projection, so pushed telemetry and discovered metrics agree
on the CiscoDevice even when a Standard worker has a custom virtual Node name.
This does not change operational identity, reconciliation targets, lease keys,
or existing metric labels. Adapters project no CiscoDevice identity. See
[process identity](observability.md#process-identity) for standalone fallback
and upgrade behavior.

Both integrations select explicit namespaces, the exact manager identity,
Running Pods, worker containers, and named ports. Unready Running workers remain
visible. Health ports, unrelated sidecars, and completed Pods are excluded.
Pod discovery supplies the address directly, preserving IPv6 addresses. Do not
also scrape these endpoints through virtual-Node discovery.

## Authentication and serving trust

Follow [Worker endpoint identity and access](worker-endpoint-access.md) to
provision serving certificates and delegated review permissions. Supply one
trusted serving DNS identity that matches every selected worker certificate,
then configure it as `tls.serverName`. The collector connects to discovered Pod
addresses while verifying that identity. Put public CA bundles in the scraper's
namespace; keep serving keys in worker namespaces. The optional worker client
CA is a separate trust configuration.

Discovery uses the scraper's ordinary Kubernetes API credentials. Worker
scrapes use a second projected ServiceAccount token whose audience matches
`workerEndpoints.tokenAudience` (default `cisco-vk-worker`). Mount its directory
without `subPath` so kubelet token rotation remains visible. Prometheus file
authorization reads the credentials for requests; do not copy a short-lived
token into a Secret or embed it in configuration. See Kubernetes
[token projection](https://kubernetes.io/docs/tasks/configure-pod-container/configure-service-account/#serviceaccount-token-volume-projection).

Process scrapes require non-resource `get /metrics`. That grant is global
across endpoints honoring it: namespace and manager filters narrow discovery,
not authorization. Resource scrapes additionally require `get nodes/metrics`.
Prefer an exact Node-name allowlist. The alternative `allNodesMetrics: true`
grants metrics access to **every physical and virtual Node**; it is mutually
exclusive with an allowlist. Neither integration grants `nodes/proxy`.
Use separate reader identities and network restrictions for tenant isolation.

## OpenTelemetry Collector

The [standalone reference chart](https://github.com/cisco-open/cisco-virtual-kubelet/tree/main/examples/observability/worker-collector)
uses Collector Contrib 0.166.0 and requires no observability Operator CRDs. Copy
its `values.example.yaml` or save this as `worker-collector-values.yaml`
for the [getting-started device](getting-started.md). In this example the
manager runs in `cvk-system` and the device worker runs in `default`. Verify
their labels before using these values. The worker must already have the
matching [serving certificate and permissions](worker-endpoint-access.md).

```yaml
discovery:
  namespaces: [default]
  managerNamespace: cvk-system
  managerName: cvk-cisco-virtual-kubelet
kubeletResources:
  enabled: true
  nodeNames: [cat9000-1]
tls:
  servingCASecret:
    name: cvk-worker-serving-ca
  serverName: cvk-worker.example.internal
export:
  endpoint: https://otel-gateway.observability.svc:4318
  caSecret:
    name: otel-gateway-ca
  authorizationSecret:
    name: otel-gateway-authorization
```

These are Helm values. Replace the endpoint, server name and Secret names.
In `monitoring`, provision the two CA Secrets with key `ca.crt` and the
gateway credential with key `authorization` containing its complete header
value. Omit `authorizationSecret` only if the gateway allows it. Run the
install from the matching repository checkout.

```sh
helm upgrade --install cvk-scraper examples/observability/worker-collector \
  --namespace monitoring --create-namespace -f worker-collector-values.yaml
```

Look for `up=1` in the backend for both jobs on a combined worker. Check
`cisco.device.name` and `cvk.virtual_node.name` against `cat9000-1`. When the
worker is replaced, `k8s.pod.uid` should change. Verify fresh samples after
the worker token lifetime. A healthy Collector process alone cannot prove
that a scrape succeeded.

Enable `kubeletResources` and supply `nodeNames` to include app-hosting-only
workers and device resource metrics. The default collects process metrics.
The chart creates a dedicated ServiceAccount, namespace-scoped Pod discovery
Roles, and a separate metrics reader ClusterRole. A private gateway CA and
Authorization header can be supplied through Secret references. Restart the
Collector after rotating the exporter Authorization Secret, which is read from
an environment variable. Scrape-token rotation uses the projected file.

The two jobs, `cvk-worker-process` and `cvk-device-resources`, remain distinct
services. The receiver supplies actual worker Pod/namespace/container/host
attributes; an explicit allowlist promotes discovered device/controller/virtual
Node identity to OTel resource attributes and removes those temporary point
labels. It preserves metric labels describing hosted applications. This lets
APM backends join worker metrics with runtime telemetry without treating a
device name as the worker's host or inventing a cluster UID.
The reference drops `target_info` before translation so scraped endpoint labels
cannot overwrite the resource identity obtained from Pod discovery.

The reference has one replica and `Recreate` upgrades. It provides bounded
memory, batching, queues, and retries, with no durable spool. Scaling it creates
duplicate scrapes; high availability needs explicit sharding or a Target
Allocator. Its health probe is process health; exported `up` and scrape metrics
indicate target health. Allow DNS, Kubernetes API discovery, selected worker
ports, and gateway egress through deployment-specific network policy. This
chart does not add blanket network-policy exceptions or change the bundled lab
collector. See the [Prometheus receiver's limitations](https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/v0.166.0/receiver/prometheusreceiver/README.md).

## Prometheus Operator

The main chart can instead install separate process and resource PodMonitors
under `workerMetrics.podMonitor`. This requires **Prometheus Operator and CRDs
v0.79.0 or later**, including `ScrapeClass.authorization.credentialsFile`.
ScrapeClass is an experimental upstream API; verify it against the deployed
Operator before upgrading. PodMonitor's endpoint authorization type cannot
reference a mounted file, so these monitors inherit authorization from an
explicitly named, nondefault scrape class. See the
[v0.79.0 release](https://github.com/prometheus-operator/prometheus-operator/releases/tag/v0.79.0)
and [ScrapeClass API](https://prometheus-operator.dev/docs/api-reference/api/#monitoring.coreos.com/v1.ScrapeClass).

Repository examples provide matching settings:

- `examples/observability/worker-podmonitor-values.yaml`: optional chart values
  for finite namespaces, trusted serving CA/name, the scrape class, and named
  virtual Nodes. Reader RBAC is opt-in and binds an existing scraper account.
- `examples/observability/prometheus-worker-scrapeclass.yaml`: an external
  Prometheus resource with matching monitor selectors, a separate projected
  worker token, and a nondefault scrape class. Adapt this fragment into the
  operator-owned Prometheus/PrometheusAgent configuration and preserve its
  ordinary API token and namespace discovery permissions.

The chart does not mutate an existing Prometheus installation, install its
Operator, or widen discovery permissions. A CA Secret referenced by the
PodMonitor lives in the PodMonitor's namespace (the CVK release namespace).
The external Prometheus installation must select that namespace and these
monitors. Do not enable unrestricted filesystem access to work around endpoint
authorization limitations. Choose a sufficiently current Operator or the
Collector reference above.

## Verification

Check that each expected listener is scraped once, including split workers
and adapters. Validate both endpoint paths with the reader identity, then
verify anonymous and wrong-audience requests fail with 401, and an authenticated
identity without permission fails with 403. Confirm an unready Running worker
remains a target. Verify device UID, virtual Node, and actual worker host appear
separately in the destination backend.

The repository includes Helm/relabel/RBAC tests, minimum-version Operator CRD
validation, and `examples/observability/worker-collector/tests/kind-test.sh`.
The kind test creates its own isolated cluster and uses production worker
authentication, real TokenReview/SubjectAccessReview, the pinned Collector,
verified TLS, and an authenticated OTLP sink. It checks all four worker modes,
dynamic Pod discovery, scope exclusions, unready workers, and exported resource
identity without contacting a device. Real token expiry/rotation, the external
Prometheus deployment, and the chosen APM backend still need deployment
acceptance testing.
