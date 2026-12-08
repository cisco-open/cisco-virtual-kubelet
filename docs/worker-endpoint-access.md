# Worker endpoint identity and access

The December identity/access change makes worker data endpoints require TLS,
authentication, and Kubernetes authorization. Upgrade collector credentials and
worker RBAC with the worker image. Anonymous scrapes and plain HTTP on port 8080
will stop working. This page describes worker endpoints; the manager's metrics
ServiceMonitor remains separate.

## Endpoint contract

| Listener | Available in | Required permission |
| --- | --- | --- |
| HTTPS `10250/metrics/resource` | Combined and app-hosting workers | `get` on core `nodes/metrics`, with the exact virtual Node name |
| HTTPS `10250/stats/summary` | Combined and app-hosting workers | `get` on core `nodes/stats`, with the exact virtual Node name |
| Other HTTPS 10250 paths | Combined and app-hosting workers | Upstream Virtual Kubelet mapping: `/logs` and descendants use `nodes/log`; remaining paths use `nodes/proxy` |
| HTTPS `8080/metrics` | Configuration workers, including IOS XE and NX-OS, and controller-adapter workers | Non-resource `get` on `/metrics` |
| HTTP health probes on 8081 | Workers that already expose probes | Unchanged; no metrics or device API on this listener |

Port 8080 retains `CONFIG_METRICS_ADDR` / controller-worker
`--metrics-bind-address`; `0` disables it. App-hosting-only workers have no
configuration metrics listener. Probes continue to reflect the existing runtime
lifecycle; an authorization failure is not a reason to restart a healthy worker.

On 10250, GET and HEAD authorize as `get`, POST as `create`, PUT as `update`,
PATCH as `patch`, and DELETE as `delete`. Other methods are rejected. The metrics
listener permits only GET/HEAD `/metrics`. Grants on non-resource `/metrics`
cover every worker metrics listener using this contract; they are not scoped to
a device. Use separate scraper identities and network policy for tenant access.
A metrics grant does not grant `nodes/proxy`. Avoid granting proxy access to an
observability collector: that permission covers other kubelet handlers.

Authentication accepts either:

- A short-lived Kubernetes ServiceAccount bearer token issued for audience
  `cisco-vk-worker` (or the configured replacement). A TokenReview must explicitly
  report that audience. A default API-server-audience token is insufficient.
- A client certificate signed by the explicitly configured client-auth CA. Its
  Kubernetes username/groups are still checked by SubjectAccessReview.

Anonymous access, proxy identity headers, and a serving certificate used as a
client CA are not enabled. Both review stages share a ten-second deadline.
Token and authorization decisions are not cached locally: each request rechecks
the API, including requests on an established TLS connection. API outages deny
access; permission changes apply when the API returns the updated decision.
Expect up to two API reviews per token-authenticated scrape (one for certificate
authentication); size scrape intervals and API capacity accordingly. Failed
checks never reach the device handler. Responses use sanitized 401, 403, or 503
errors rather than returning review backend details.

## Prepare serving and client trust

For controller-generated workers, configure:

```yaml
workerEndpoints:
  tokenAudience: cisco-vk-worker
  servingCertSecretName: cvk-worker-serving-tls
  clientCASecret:
    name: cvk-worker-client-ca  # Optional: omit to use bearer tokens only.
    key: ca.crt
```

Provision the named Secrets in **each device and NetworkController worker
namespace**, before starting workers. The serving Secret contains `tls.crt` and
`tls.key`. Its certificate must match the DNS name or IP used by collectors and
the API server; use the collector's explicit TLS server name when appropriate.
The client CA Secret contains public CA certificates only, never a CA private
key. The manager propagates reference names, and kubelet projects only the
selected keys. These settings also apply to combined and managed split workers.

Only trusted authentication administrators may change the client CA Secret or
its reference. A writer can mint identities accepted by the worker, including
privileged Kubernetes usernames/groups. Restrict Secret write permissions and
worker Pod mutation in these namespaces. The shipped worker roles cannot write
Secrets; a worker-writable ConfigMap is deliberately not a client trust source.
Do not reuse device/gNOI trust as client-auth trust.

For standalone processes, set `CISCO_VK_WORKER_TOKEN_AUDIENCE` and optionally
`CISCO_VK_WORKER_CLIENT_CA_FILE`. For `cisco-vk run`, serving certificate/key flags apply to both worker
HTTPS listeners, defaulting to `/etc/virtual-kubelet/tls/tls.crt` and `tls.key`.
`controller-worker` uses these default mounted paths.
Without a mounted pair, development self-signed certificates are generated in
`/var/lib/virtual-kubelet/tls/` (separate `metrics.crt`/`metrics.key` for 8080).
Production collectors must verify a trusted serving certificate; do not disable
TLS verification to accommodate the development fallback. Certificates and
client CA files are read at startup: roll workers after rotating either Secret.
Changing a Secret's contents alone does not trigger a restart for these endpoint
Secrets. Keep old/new client CA overlap until the rollout completes.

For API-server-to-kubelet requests, mount the CA that actually signs the API
server's kubelet **client** certificate, and ensure that certificate's identity
has the required named-Node permissions. The Kubernetes API serving CA is not
automatically a client-auth CA. Outgoing worker API credentials keep their
normal API audience and bound-Pod identity; do not replace them with scraper
tokens. The public serving certificate and its private key belong to the worker,
not to the API server's client identity.

## Collector permissions and tokens

Grant only the required endpoints to the collector. This example restricts
kubelet metric access to one virtual Node and also allows worker process metrics:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: cvk-observability-reader
rules:
  - apiGroups: [""]
    resources: ["nodes/metrics"]
    resourceNames: ["edge-switch-virtual-node"]
    verbs: ["get"]
  - nonResourceURLs: ["/metrics"]
    verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: cvk-observability-reader
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: cvk-observability-reader
subjects:
  - kind: ServiceAccount
    name: cvk-collector
    namespace: monitoring
```

Create that ServiceAccount in the collector namespace. Add `nodes/stats` only
when collecting summary data. Mount an additional audience-bound token in the
collector Pod and let kubelet rotate it:

```yaml
spec:
  serviceAccountName: cvk-collector
  containers:
    - name: collector
      # Keep the existing image, configuration and mounts.
      volumeMounts:
        - name: cvk-worker-token
          mountPath: /var/run/secrets/cvk-worker
          readOnly: true
  volumes:
    - name: cvk-worker-token
      projected:
        sources:
          - serviceAccountToken:
              audience: cisco-vk-worker
              expirationSeconds: 3600
              path: token
```

Use a file-reading authorization configuration so refreshes take effect. For a
Prometheus scrape job (including the Collector's Prometheus receiver):

```yaml
scrape_configs:
  - job_name: cvk-device-resources
    scheme: https
    metrics_path: /metrics/resource
    authorization:
      credentials_file: /var/run/secrets/cvk-worker/token
    tls_config:
      ca_file: /etc/cvk-serving-trust/ca.crt
      server_name: cvk-worker.example.internal
    static_configs:
      - targets: ["worker-address:10250"]
  - job_name: cvk-worker-process
    scheme: https
    metrics_path: /metrics
    authorization:
      credentials_file: /var/run/secrets/cvk-worker/token
    tls_config:
      ca_file: /etc/cvk-serving-trust/ca.crt
      server_name: cvk-worker.example.internal
    static_configs:
      - targets: ["worker-address:8080"]
```

Replace addresses, TLS names and mounts with deployment-specific values. For
automatic Pod discovery, use the optional PodMonitors or vendor-neutral
Collector in [Authenticated worker metrics discovery](worker-metrics-discovery.md).
Existing manager ServiceMonitor credentials do not configure worker scrapes.
Restrict network ingress to intended collectors and API-server clients separately.

## Upgrade and verification

1. Provision protected serving/client-CA Secrets, collector reader RBAC, and the
   rotated audience-bound token mount **before upgrading** the manager or worker
   image. Prepare the collector's HTTPS configuration and API-server client trust.
   Keep workers' normal API tokens intact.
2. Install updated chart/RBAC and manager with the image as a coordinated
   upgrade. Existing worker roles gain only `create` on `tokenreviews` and
   `subjectaccessreviews`. Controller-adapter workers receive a manager-maintained,
   UID-scoped ClusterRoleBinding to a role containing only those two rules.
   Custom RBAC must provide the same review permissions. Managed mode validates
   exact role rules, so mixed old/new managed contracts are not supported.
3. Roll workers and switch scrapes to HTTPS with explicit serving trust and
   token credentials. If API-server kubelet access is used, verify its client CA
   and authorization before completing the rollout.
4. Check an authorized scrape returns metrics; no credentials returns 401;
   a valid identity without permission returns 403; a wrong-audience token
   returns 401; plaintext to 8080 fails. Revoke a test reader permission and
   confirm its next request is denied. Ensure probes still work separately.
5. Verify the backend sees the CiscoDevice name, namespace and UID separately
   from the virtual Node name and actual worker host. Existing name-based joins
   may need adjustment as described in [Observability](observability.md#process-identity).

Controller-adapter bindings use explicit finalizer cleanup, not Kubernetes
owner-reference garbage collection. ServiceAccount names are stable across
controller recreation.
A stale or foreign direct ClusterRoleBinding to that account blocks new endpoint
grants and confirmed cleanup. An administrator must inspect and remove stale
grants before reusing the controller/account name; the manager does not adopt
or delete grants belonging to an older controller incarnation.

Roll back manager, worker image and RBAC contracts together if necessary. Older
worker images do not enforce this access boundary; keep external network access
restricted during any rollback. The tests cover local review servers, generated
Pods, RBAC contracts and real TLS listeners; live cluster/API-server and APM
backend validation remain deployment acceptance checks.
