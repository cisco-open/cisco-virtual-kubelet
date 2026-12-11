# Authenticated worker Collector reference

This separate, opt-in chart discovers CVK worker Pods and exports their metrics
to an operator-owned OTLP/HTTP gateway. It uses Collector Contrib **0.166.0**;
the main CVK chart's optional 0.121.0 lab collector is unchanged. No
OpenTelemetry Operator or Prometheus Operator CRDs are required.

The reference has one replica and uses `Recreate` upgrades. It is not a highly
available scraper: restarts create a collection gap. Do not scale it or install
another scraper for the same targets without explicit sharding or a Target
Allocator. Disable overlapping CVK PodMonitors/generic annotation scrapes.

## Deploy

1. Install the matching CVK worker image and manager discovery metadata. Record
   the manager's release namespace and chart fullname. Workers created before
   that rollout do not have this discovery contract.
2. Select existing, operator-controlled worker namespaces. This chart creates
   Roles and RoleBindings in those namespaces; it does not create namespaces.
3. Configure trusted worker serving certificates with one shared DNS identity
   matching `tls.serverName`. Place their **public** CA bundle in
   `tls.servingCASecret` in the Collector release namespace. This is serving
   trust, separate from the workers' optional client-certificate CA.
4. Configure an HTTPS OTLP/HTTP gateway. The gateway must have a certificate
   matching its URL hostname. Use `export.caSecret` for a private CA; otherwise
   the Collector uses its system trust store. An optional
   `export.authorizationSecret` holds the entire Authorization header value.
   This Secret is referenced as an environment variable, never copied into
   rendered ConfigMaps or Helm values. Restart the Collector after changing it.
5. Copy `values.example.yaml`, replace every deployment-specific value, and
   install from the repository root:

```sh
helm upgrade --install cvk-scraper examples/observability/worker-collector \
  --namespace monitoring --create-namespace -f /path/to/worker-collector-values.yaml
```

The defaults intentionally fail validation until the namespace scope, manager
identity, serving trust, and gateway URL are provided. Default collection covers
worker process/configuration metrics. The example additionally enables resource
metrics for an explicit virtual Node, including app-hosting-only workers.

## Collection and permissions

| Worker mode | Named port | HTTPS path |
| --- | --- | --- |
| Combined IOS XE/NX-OS with configuration reconciliation | `metrics` | `/metrics` |
| Dedicated IOS XE/NX-OS network-management | `metrics` | `/metrics` |
| Controller adapter | `metrics` | `/metrics` |
| Combined/app-hosting with kubelet listener | `kubelet` | `/metrics/resource` when enabled |

The manager advertises ports only for existing listeners. The receiver uses the
discovered address directly, including IPv6; it does not reconstruct Pod IPs or
assume every worker has both ports. It selects only `cisco-vk` or
`controller-worker` containers, exact named ports, known worker modes, and the
configured manager labels. Running but unready Pods remain visible for failure
diagnosis. Health ports and unrelated sidecars are excluded.

Discovery uses the normal Kubernetes API-audience ServiceAccount token and
`get/list/watch` Pods through namespace Roles. It does not read Nodes,
namespaces, Services, Endpoints, Secrets, or token review APIs. Discovery labels
are filters, not an authorization boundary; the role can read Pods throughout
each selected namespace.

Scrapes use a separate projected token with audience `cisco-vk-worker` by
default. Kubelet rotates this token and Prometheus reads its file for requests.
The token volume is mounted as a directory, without `subPath`. Set the same
custom audience on workers and this chart if overriding it. TLS verification is
mandatory and redirects are disabled. The token grants only:

- Non-resource `get /metrics`, which is global across endpoints honoring that
  permission. Namespace and manager discovery filters do not narrow this RBAC
  grant. Restrict network reachability and use separate identities for tenants.
- Optional `get nodes/metrics` for the exact `kubeletResources.nodeNames`; the
  same list filters virtual Node annotations in discovery. Alternatively,
  explicit `allNodesMetrics: true` grants access to **all physical and virtual
  Nodes**. It cannot be combined with a name allowlist.

No `nodes/proxy`, `nodes/stats`, mutation, or credential-reading grants are
installed. No Node-discovery job, node exporter, or host filesystem access is
used. Network policy is deployment-specific: allow Collector-to-API-server,
selected worker metrics ports, DNS, and the configured gateway. Existing deny
policies must explicitly admit these paths. The chart installs no broad network
policy exception.

## Identity and delivery

The receiver derives `k8s.pod.name`, `k8s.pod.uid`, `k8s.namespace.name`,
`k8s.container.name`, and `k8s.node.name` from the worker Pod. `host.name` is set
from that actual Kubernetes host, never from a virtual Node or managed device.
Only the explicit CVK metadata allowlist is promoted into `cisco.device.*`,
`cisco.controller.*`, `cvk.virtual_node.name`, `cvk.worker.mode`, and
`cvk.manager.*` resource attributes. Those temporary target labels are removed
from datapoints after promotion. Existing metric labels describing hosted apps
and device resources remain intact. `target_info` is dropped because the
receiver otherwise promotes its labels over discovered resource identity.
Optional `cluster.name`/`cluster.uid` are
operator-supplied known values; nothing invents a cluster identity.

The two scrape jobs are distinct services, `cvk-worker-process` and
`cvk-device-resources`; their instance identity remains the actual scrape
address. They do not claim to be the runtime's OTLP service identity. This chart
collects metrics only, independently of MDT/OTLP pushes, logs, traces, and
manager metrics. Exported `up` and scrape duration/sample metrics reveal target
collection failures. Collector health probes only establish process health.

Memory limiting, batching, a finite in-memory queue, and bounded export retries
limit buffering. A long gateway outage can drop data; there is no durable spool.
The default 512 MiB limit accompanies a 384 MiB memory-limiter budget and a
96 MiB spike allowance. Adjust these together when editing the reference for a
larger fleet. Scrapes also bound response size, samples, and label lengths.

## Validation

```sh
go test ./examples/observability/worker-collector/tests -count=1
```

The tests render real Helm manifests, check fail-closed schema/scope and RBAC,
and exercise discovery relabel rules against worker, sidecar, namespace, and
Node-name cases. Set `CVK_COLLECTOR_BINARY` to a Collector Contrib 0.166.0 binary
to additionally validate the rendered Collector/OTTL configuration. Run
`tests/kind-test.sh` for the persisted disposable-cluster integration. It
exercises Kubernetes Pod discovery, production worker authentication against the
real Kubernetes API, Collector 0.166.0, and a TLS OTLP sink. It checks permitted
and denied targets, trust failures, exported identity, and scrape health. A
long-running deployment test spanning kubelet's projected-token rotation remains
an acceptance check; rendering and short-lived integration tests do not prove
that operational lifecycle.

Upstream contracts: [Collector release](https://github.com/open-telemetry/opentelemetry-collector-releases/releases/tag/v0.166.0),
[Prometheus receiver](https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/v0.166.0/receiver/prometheusreceiver/README.md),
[Kubernetes discovery](https://prometheus.io/docs/prometheus/latest/configuration/configuration/#kubernetes_sd_config).
