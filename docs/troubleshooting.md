# Troubleshooting

Start with the symptom, then collect the device and worker state below.

| Symptom | First check | Details |
|---|---|---|
| `CiscoDevice` stays in `Provisioning` | Worker Pod readiness, image pull and TLS errors | [Provisioning](#ciscodevice-stuck-in-provisioning) |
| Workload Pod stays `Pending` | Whether it has a Node assignment, then worker logs | [Pending](#pod-stuck-in-pending) |
| `kubectl logs`, `exec`, `attach` or `port-forward` fails for a hosted app | These endpoints are unsupported; inspect the worker instead | [Application diagnostics](#hosted-application-logs-exec-attach-and-port-forward) |
| App has no IP | Device app oper-data, DHCP pool and interface state | [IP discovery](#pod-never-gets-an-ip-shows-0000) |
| Install reports `PackagePolicyInvalid` | Package signature and effective device verification policy | [Package policy](#packagepolicyinvalid-false-positives) |
| `kubectl top` or Prometheus has no data | Raw endpoint, scrape configuration and TLS trust | [Metrics](#kubectl-top-node-returns-an-error) |
| gNOI operation does not start | Enablement gate, worker plane and device reference | [gNOI gates](#gnoi-actions-or-software-upgrades-do-nothing) |
| gNOI connection fails | Transport, credentials and dedicated trust | [Secure gNOI](#secure-gnoi-authentication-or-connection-fails) |
| Secret change does not restart a worker | Referenced Secret namespace and observed revision | [Rotation](#a-secret-update-did-not-roll-the-vk-pod) |

## First — gather the basics

The Helm release is `cvk` in `cvk-system`, matching [Getting
Started](getting-started.md). The `CiscoDevice`, its credential Secrets and
workers live in the **device namespace**, which can be different from
`cvk-system`. A hosted workload Pod can use another namespace again. Nodes are
cluster-scoped; in managed topology, read the assigned Node name from
`CiscoDevice.status.nodeIdentity.nodeName` rather than assuming it equals the
device name. Adapt the values below to your installation.

```bash
DEVICE_NAMESPACE=default
DEVICE=cat9000-1
NODE=cat9000-1
WORKLOAD_NAMESPACE=default
POD=hello-app

# 1. Device conditions, references and assigned identity
kubectl -n "$DEVICE_NAMESPACE" describe ciscodevice "$DEVICE"
kubectl -n "$DEVICE_NAMESPACE" get ciscodevice "$DEVICE" -o yaml

# 2. Manager and per-device worker readiness/logs
kubectl -n cvk-system logs deploy/cvk-cisco-virtual-kubelet-controller --tail=200
kubectl -n "$DEVICE_NAMESPACE" get deploy,pods \
  -l "app.kubernetes.io/instance=$DEVICE"
kubectl -n "$DEVICE_NAMESPACE" logs \
  -l "app.kubernetes.io/name=cisco-vk,app.kubernetes.io/instance=$DEVICE" \
  --all-containers=true --tail=200 --prefix

# 3. Virtual Node readiness and workload scheduling/events
kubectl describe node "$NODE"
kubectl get pods -A --field-selector "spec.nodeName=$NODE"
kubectl -n "$WORKLOAD_NAMESPACE" describe pod "$POD"
kubectl -n "$WORKLOAD_NAMESPACE" get events --sort-by=.lastTimestamp
```

For configuration or gNOI in managed topology, also inspect the separate
network-management worker (its Deployment name is derived from the device UID):

```bash
kubectl -n "$DEVICE_NAMESPACE" logs \
  -l "app.kubernetes.io/name=cisco-vk-network,app.kubernetes.io/instance=$DEVICE" \
  --all-containers=true --tail=200 --prefix
```

On the device:

```
show iox-service
show app-hosting list
show app-hosting detail appid <app-id>
```

## Hosted-application logs, exec, attach and port-forward

The VK kubelet listener returns HTTP `501 Not Implemented` for hosted-app
logs, exec, attach and port-forward. Changing TLS trust or Kubernetes RBAC
does not enable these endpoints. `kubectl logs` against the **VK worker Pod**
works through its host kubelet and shows CVK reconciliation diagnostics; it
does not return the hosted application's stdout/stderr.

Use worker logs and Pod Events for lifecycle errors, device app-hosting
commands for runtime state, and the application's own supported logging
destination for application output. The [IOS-XE plugin](cisco-vk-cli.md) and
[DeviceOperation](device-diagnostics.md#run-a-read-only-operation) offer bounded device
diagnostics; neither provides a shell inside the hosted application.

---

## Apps are unexpectedly removed when a second VK worker starts

CVK currently requires exactly one active app-hosting worker per physical
device endpoint. This applies to IOS-XE and NX-OS, including different
hostnames or addresses that identify the same device.

At startup, a worker compares CVK-managed apps discovered device-wide with
Pods assigned to its own virtual node. A second worker with a different node
identity cannot see the incumbent node's Pods, so it can classify their apps as
dangling and stop, deactivate, or uninstall them. Config-operation leases do
not serialize this pod-lifecycle cleanup.

Stop the duplicate worker immediately and leave only one device owner running.
For a controlled handoff, choose one path:

- To retain existing Pods and apps, stop the incumbent worker, wait until its
  process has terminated, then start the replacement with the same virtual-node
  identity while preserving the existing Pod objects.
- To change identity, keep the incumbent running while you drain or delete Pods
  assigned to the old node and verify their device apps have been removed.
  Then stop the incumbent, wait until it has terminated, and start the
  replacement.

Never overlap old and new app-hosting workers against the same physical device.
For parallel diagnostics, use read-only transport or `DeviceOperation` checks
that do not start another Virtual Kubelet app runtime.

---

## CiscoDevice stuck in `Provisioning`

`Provisioning` means the controller has created the ConfigMap and Deployment but no VK pod is Ready yet.

**Check the VK Deployment:**

```bash
kubectl get deploy <device-name>-vk -o yaml
kubectl describe pod -l app.kubernetes.io/name=cisco-vk,app.kubernetes.io/instance=<device-name>
```

**Common causes:**

- **Image pull error** — make sure `image.repository`/`vkImage.repository` points at a registry the cluster can pull from.
- **Bad credentials** — look for `401 Unauthorized` in VK pod logs. Verify the Secret key is spelled `password` (not `PASSWORD`, not `pass`).
- **Device unreachable** — look for `dial tcp: i/o timeout` in VK pod logs. Check routing, firewall, and that RESTCONF is enabled (`restconf` in device config).
- **TLS verification failing** — look for `x509` errors and check both the trusted CA and certificate address/SAN. Device HTTPS and dedicated gNOI trust are separate: use [Shared TLS](CONFIGURATION.md#shared-tls) for HTTPS and `spec.gnoi.tls.secretRef` for dedicated gNOI. Managed HTTPS `spec.tls.caSecretRef` is introduced in `v2026.11.1` and requires matching CRDs, admission policies, manager and workers. October `v2026.10.0` installations need a system-trusted device certificate or an explicitly mounted CA in a custom Deployment. Use `tls.insecureSkipVerify: true` only as a temporary, non-gNOI lab diagnostic.

---

## Pod stuck in `Pending`

First inspect `spec.nodeName` and scheduling Events. An unassigned `Pending`
Pod has not reached a VK worker: check selectors, taints, affinity and capacity.
For a Pod assigned to the intended virtual Node, `Pending` can mean that the
device app has not yet reached `RUNNING`.

**Walk the state machine.** Check VK logs for the reconcile line:

```
ReconcileApp cvk00000_<uid>: observed="INSTALLING" desired=Running phase=Converging
```

Known intermediate states that are expected:

- `INSTALLING` — normal during the first 5–30 seconds.
- `DEPLOYED` — very brief; VK will issue `activate` on the next poll.
- `ACTIVATED` — very brief; VK will issue `start` on the next poll.

If the pod stays in the same state for more than a minute, there is something wrong. See specific sections below.

---

## PackagePolicyInvalid false positives

### Symptom

Pod shows `Failed` with:

```
status:
  phase: Failed
  reason: PackagePolicyInvalid
  message: "install blocked: app package policy is invalid ..."
```

### Why it happens

IOS-XE reports `pkg-policy = iox-pkg-policy-invalid` as the YANG default during the first 1–3 seconds of every install, before signature verification completes. A confirming install notification only appears when the device actually rejects the package. The reconciler tries to distinguish the two by waiting for the notification, but if the notification ordering is off or the device never emits one, you can get stuck.

### Fix

If you're running unsigned packages on purpose — your own custom application builds or test images:

```yaml
spec:
  allowUnsignedApps: true
```

This does two things:

1. **Device-side** — on connect, CVK writes `app-hosting-cfg-data/controls` with `sign-verification: false`, then invokes the app-hosting runtime verification-disable RPC. IOS-XE can accept the persistent datastore write while refusing the runtime change, so CVK requires both operations to succeed.
2. **Reconciler-side** — treats `iox-pkg-policy-invalid` during `INSTALLING` as a transient (non-fatal) signal.

If either device operation fails (for example because the platform does not support runtime changes from its current storage mode, or the account lacks privilege), CVK logs `failed to disable sign-verification`. Confirm the effective state with `show app-hosting infra`; the RESTCONF configuration value alone is not proof that enforcement changed. Resolve the device prerequisite or use a signed package before retrying the Pod. Do not disable signing merely to bypass an unexpected package-verification failure.

If you want signing enforced:

1. Verify the package is actually signed (`show app-hosting detail appid <id>` → `Signature verified: YES`).
2. If the package is signed but the check is firing, check logs for the full notification text — the device explains what failed:
   ```
   kubectl logs deploy/<device-name>-vk | grep "install blocked"
   ```

The pod recovery loop will automatically retry these failed pods with exponential backoff; you don't need to `kubectl delete` them.

---

## Pod never gets an IP (shows `0.0.0.0`)

IP discovery runs in two stages. If both come up empty the pod stays at `0.0.0.0`.

**1. Oper-data path**

```bash
# On the device
show app-hosting detail appid <app-id> | include ipv4
```

If the oper-data shows a real IP but the pod doesn't, the VK isn't scraping it — check VK logs for errors calling `app-hosting-oper-data`.

**2. ARP fallback**

```
show arp
```

If the container's MAC appears but the IP is still `0.0.0.0` at the pod, the VK's ARP lookup is failing. Most common cause: the MAC in oper-data doesn't match the ARP entry because the container hasn't finished DHCP handshake yet. Give it 30 s; the reconciler will retry.

**If no ARP entry exists at all:**

- DHCP pool is misconfigured (wrong network, exhausted pool).
- VirtualPortGroup interface is down or has no IP.
- App-hosting does not have the `guest-ipaddress` fields populated (check `show app-hosting list detailed`).

---

## `kubectl top node` returns an error

```
error: Metrics not available for node <name>
```

Verify the stats endpoint is reachable:

```bash
kubectl get --raw "/api/v1/nodes/<name>/proxy/stats/summary" | head
```

A successful response proves the summary endpoint is reachable through that
API proxy. `kubectl top` reads the cluster Metrics API through metrics-server,
so also inspect metrics-server's logs, selected scrape endpoint and accepted
metric format. The VK summary contains device/Node statistics only, with no
Pod/container usage; `/metrics/resource` exposes CVK's custom metrics. These
endpoints do not by themselves provide HPA/VPA resource metrics or guarantee
`kubectl top` compatibility.

If the collector reports an `x509` error, supply a serving certificate trusted
by that client via `--tls-cert-file` / `--tls-key-file`, with SANs matching its
connection address. Avoid disabling verification cluster-wide to troubleshoot
one virtual Node. See [Kubelet-side TLS](security-tls.md#kubelet-side-tls) and
[Stats / summary](observability.md#stats-summary).

---

## Prometheus metrics missing

`cisco_device_*` metrics are served from the VK pod's kubelet endpoint (`/metrics/resource`).

Confirm that your Prometheus configuration selects the virtual Node and
scrapes `/metrics/resource`; a kubelet scrape job using another path will not
collect these custom metrics automatically.

**Check:**

```bash
# Are the metrics there at all?
kubectl get --raw "/api/v1/nodes/<name>/proxy/metrics/resource" | grep cisco_device
```

**If the raw endpoint returns metrics but Prometheus doesn't see them:**

- The node ServiceMonitor isn't matching (check labels).
- The scrape job for kubelets doesn't use the `/metrics/resource` path — some configurations only scrape `/metrics/cadvisor`.

**If the raw endpoint returns only `cisco_device_cpu_*`/`memory_*`/`storage_*` but no `interface_*` or `cdp_*`:**

- The driver does not implement `TopologyProvider`. This is always the case for the FAKE driver and will be the case for future drivers that don't implement topology.
- Or the device has no CDP/OSPF neighbors to report.

---

## gNOI actions or software upgrades do nothing

Both write-class gNOI surfaces are opt-in on the per-device VK pod:

- `IOSXEOperationalAction` requires `--enable-write-class-gnoi` or
  `CISCO_VK_ENABLE_WRITE_CLASS_GNOI=true`.
- `IOSXESoftwareUpgrade` requires `--enable-iosxesoftwareupgrade` or
  `CISCO_VK_ENABLE_IOSXE_SOFTWARE_UPGRADE=true`.

For a legacy combined worker, check its args and logs:

```bash
kubectl -n <device-namespace> get deploy <device-name>-vk -o yaml | grep -E "enable-write-class-gnoi|enable-iosxesoftwareupgrade"
kubectl -n <device-namespace> logs deploy/<device-name>-vk --tail=200 | grep -i gnoi
```

In managed topology, inspect the separate network-management worker using the
label-based commands in [gather the basics](#first-gather-the-basics). It must
have `readWrite` access for mutations; the app-hosting worker is not the
software-upgrade executor.

If the CR remains untouched, verify the `spec.deviceRef.name` matches the
device worker's `CiscoDevice` name and that the VK service account can update
the CR status and finalizer subresources.

---

## Secure gNOI authentication or connection fails

IOS-XE 17.18.x serves password-authenticated gNOI on the secure gNXI listener,
port `9339` by default. Start by comparing the device and `CiscoDevice`
settings:

```bash
# IOS-XE CLI
show running-config | include ^gnxi
show gnxi state detail
show crypto pki trustpoints

# Kubernetes; this displays references and transport settings, not Secret data
kubectl -n <device-namespace> get ciscodevice <device-name> \
  -o jsonpath='{.spec.username}{"\n"}{.spec.gnoi}{"\n"}{.spec.xe.gnoi}{"\n"}{.spec.tls}{"\n"}'

kubectl -n <device-namespace> logs deploy/<device-name>-vk --tail=200 | grep -iE 'gnoi|gnxi|grpc|x509'
```

The worker startup log reports `trust_source=system`, `shared`, `gnoi`, or
`xe-provisioning` and `auth_mode=iosxe-password-metadata` (or `none`) for
explicit TLS without logging certificate or credential contents.

| Symptom / gRPC status | Most likely cause | Check |
|---|---|---|
| Admission rejects `spec.gnoi.tls` | The transport is not explicitly TLS, file paths were placed in a Kubernetes object, or provisioning is also configured | Set `spec.gnoi.transportSecurity: tls`, use only `gnoi.tls.secretRef` in Kubernetes, and choose either generic gNOI TLS or `spec.xe.gnoi.certificateProvisioning`, not both. |
| `GNOITLSInvalid` event or reconcile error | The referenced Secret is missing, `ca.crt` is empty/invalid, or only one client-certificate key is present | Keep the Secret in the `CiscoDevice` namespace. Supply a parseable `ca.crt` and either both `tls.crt` and `tls.key` or neither. |
| `Unauthenticated` | Missing or rejected metadata | Check `spec.username`, the referenced Secret's exact `password` key, and `gnxi secure-password-auth`. CVK sends separate lowercase `username` and `password` metadata only over TLS. |
| `PermissionDenied` | Authentication succeeded but AAA denied the RPC | Check the IOS-XE AAA method list, user privilege, and authorization policy for the requested operation. |
| `x509` trust or hostname error | The selected trust source does not validate the certificate or `spec.address` | Check the logged trust source. Update the generic gNOI TLS Secret's `ca.crt`, or, for provisioning only, supply the exact temporary leaf as `bootstrap.crt`. Explicit secure/dedicated gNOI has no skip-verification mode. |
| Trust Secret changed but failures persist | The enabled per-device worker has not completed its Secret-driven restart | Check the per-device Deployment rollout and controller events. Generic TLS Secret rotation affects new connections only and never rotates the device certificate. There is no worker restart in aggregated config-only topology or while gNOI is globally disabled. |
| Startup reports `gNOI: resolve configuration` | The selected trust sources conflict, certificate files are invalid, explicit TLS inherited insecure shared TLS, or `CISCO_VK_GNOI_PORT` is invalid | Correct the named validation error. CVK does not silently downgrade transport, ignore an invalid port override, or fall back to another trust source. |
| `Unavailable`, connection refused, or deadline exceeded | Listener, port, route, firewall, VRF, or expected gNXI restart | Check port `9339`, `show gnxi state detail`, pod reachability, and recent provisioning events. |
| `FailedPrecondition: Device has not been provisioned` | Authentication works, but the OS service lacks a provisioned identity | Confirm `gnxi enable-gnoi` and `gnxi secure-init`, configure `spec.xe.gnoi.certificateProvisioning`, enable write-class gNOI, and create a `ProvisionCertificate` action. `GNOIOSVerify` never installs. |
| `ProvisioningUnavailable` | The worker has no authorized certificate provisioner | Confirm `spec.xe.gnoi.certificateProvisioning` and the write-class gate, and ensure the gated Secret projection contains a valid `ca.key`; the action is rejected before device access. |
| `ProvisioningIntentMismatch` | The action was created for a different certificate ID or public-material digest than the worker loaded | Recompute SHA-256 over the exact `tls.crt` bytes followed by `ca.crt`, wait for the Secret-driven worker rollout, then create a new immutable action. No device RPC was sent for the rejected action. |
| Missing `ca.key` | The Secret is in post-provision/read-only form, or the write-class gate is disabled | The built-in provisioner/action is available only with the dedicated intermediate CA key and write-class gate, even if `OS.Verify` might make the action a no-op. Never supply a root CA key. |
| CSR `InvalidArgument` | The profile or signer is invalid | Check that `tls.crt` has C, ST, O, OU, and an IP SAN and chains through the intermediate whose key is in `ca.key`. |
| Certificate ID conflict / already exists | The create-only ID is stale or belongs to another identity | Compare `GNOICertGet` with device trustpoints. Resolve or remove stale state out of band, or choose a new ID; CVK will not overwrite it. |
| `Unimplemented` | That platform does not implement the requested service | Use `GNOICertGet` as the broad pre-provision connectivity probe. `GNOIOSVerify` is also read-only before provisioning, but only the exact not-provisioned response is expected; success requires `State: Provisioned`. |

Before creating the action, use one of the two starting states documented in
the [IOS-XE upgrade and downgrade
runbook](gnoi-iosxe-upgrade-runbook.md#2-configure-secure-gnxi-on-ios-xe):
`secure-init` for temporary bootstrap, or `secure-trustpoint` plus
`secure-server` for an already-provisioned identity. Both paths require
`gnxi enable-gnoi` and `gnxi secure-password-auth`. After a mutation, the
action reconnects and succeeds only when the exact installed certificate is
the active TLS leaf and `OS.Verify` works over that same peer; it never retries
Install. If `OS.Verify` already succeeds, the action is a no-op and its
requested certificate ID/digest are intent only, not an attestation of the
active identity. Confirm the trustpoint and `State: Provisioned` on the device,
then remove `ca.key` and `bootstrap.crt` and disable write-class gNOI. See the
[canonical secure gNOI workflow](gnoi-iosxe-upgrade-runbook.md)
for configuration, Secret contents, and the shared gNXI/gNMI CA-bundle warning.

---

## IOSXEOperationalAction is rejected

Common rejection reasons:

- `ConfirmMismatch` — `spec.confirm` must exactly equal
  `spec.deviceRef.name`.
- `InvalidAction` — exactly one typed args block must match
  `spec.action.kind`.
- Kubernetes admission rejects updates because `spec` is immutable after
  creation. Create a new action CR for a changed request.

For actions that reach `Running` and then fail, inspect both events and status:

```bash
kubectl describe iosxeoperationalaction <name>
kubectl get events --field-selector involvedObject.name=<name>
```

`Running` means the controller may already have invoked the device-side RPC.
The reconciler will not dispatch the same CR again after a restart. It waits
for the bounded RPC-and-persistence window, then records
`ActionOutcomeUnknown`, removes the finalizer so deletion can complete, and
retains the shared mutation Lease until its normal expiry. Verify the device's
actual state before submitting a replacement action.

---

## IOSXESoftwareUpgrade fails during resolution, staging, or transfer

For URL sources, `imageSource.sha256` is required. URL userinfo is rejected;
query strings and fragments remain visible in the immutable CR even though CVK
redacts them from status, events, logs, and errors, so do not put secrets there.
For SCP/SFTP, host-key verification is required unless a custom/local
deployment explicitly enables both parts of the lab-only escape hatch (the
stock Helm chart intentionally does not expose it):

```yaml
imageSource:
  url: sftp://images.example.net/image.bin?insecureSkipHostKey=true
```

```bash
export CISCO_VK_UPGRADE_ALLOW_INSECURE_SSH=true
```

`image exceeds configured size limit` means an HTTP `Content-Length`, remote
file-size report, SCP header, or the streamed bytes exceeded
`CISCO_VK_UPGRADE_MAX_IMAGE_BYTES`. The Helm equivalent is
`gnoi.softwareUpgrade.maxImageBytes`; it defaults to 8 GiB. Do not simply raise
the limit: URL resolution stores one full image plus small filesystem and pod
overhead in the pod's `/tmp` `emptyDir`. The resolver hashes into a private
temporary file, atomically promotes that same file to the cache, retains at
most one completed managed digest, and removes owned crash residue before the
next resolution. Check pod eviction events, node ephemeral-storage pressure,
and storage requests/limits.

Transient network, HTTP `408`/`425`/`429`/`5xx`, and Kubernetes API read
failures remain in `Transferring` with reason `ImageResolveRetry` and retry only
until `installTimeoutSeconds` expires. A resolver's shorter per-attempt timeout
does not end the upgrade while that overall deadline remains. Credential,
endpoint-binding, host-key or TLS verification, malformed source, size, digest,
and unsafe-cache errors fail immediately as `ImageResolveFailed`.

An `unsafe image cache entry` error means the digest path is a symlink or is
not a regular file. CVK will not follow or overwrite it. Treat unexpected cache
mutation as a security signal. After confirming no upgrade RPC is in flight,
replace the affected worker pod to clear its ephemeral cache.

`preinstalled: {}` and deprecated `localPath` require `targetVersion` to resolve
to one exact, activatable install-inventory entry. A matching file on flash is
not sufficient. `localPathSHA256`, when supplied, verifies the legacy path but
does not register it.

Use `deviceFile.path` plus required `deviceFile.sha256` when a file already on
IOS-XE must be registered. CVK reads it through gNOI `File.Get` before the
IOS-XE RESTCONF install RPC. `DeviceFileHashFailed`,
`SoftwareLifecycleUnsupported`, `AmbiguousTargetVersion`, or
`TargetNotActivatable` are fail-closed outcomes; there is no CLI fallback.
`UncorrelatedDeviceFileInventory` means the target was already installed or in
progress before this CR recorded its staging request, so CVK cannot prove that
the verified file produced that inventory entry. If status reports an unknown
staging or activation outcome, inspect the IOS-XE install inventory and
operation UUID before creating a new CR. The original CR is not replayed after
an ambiguous device mutation. `installTimeoutSeconds` first bounds gNOI
readiness and device-file `File.Get`. The native-registration claim then starts
a fresh window shared by registration and inventory convergence; retries inside
either window receive only its remaining time.

`MutationLeaseBlocked` means another CVK-managed write action, upgrade, or
uncertain prior outcome owns the device's shared disruptive-mutation Lease.
Inspect that object's status and the Lease holder identity. Do not delete the
Lease merely to bypass an unknown device result; wait for the safety TTL or
establish device state before taking an explicitly controlled recovery action.

After gNOI `OS.Install` is dispatched, a transport interruption moves the CR
to `TransferInterrupted`. CVK retains the durable attempt marker and observes
without replay until `installTimeoutSeconds` expires, even when native
inventory reports the target absent. The CR then fails with
`InstallOutcomeUnknown`; inspect the device before creating a new upgrade CR.

With `rollbackOnFailure: true`, a verify mismatch enters `RollingBack` and
attempts to re-activate the previously observed running version only when the
lifecycle backend proves it remains activatable. If no previous version was
captured, the CR fails with `RollbackVersionMissing`. Rollback receives a new
`rebootTimeoutSeconds` timer when that phase begins, including any pre-dispatch
reachability wait; its activation RPC is capped by the remaining time. The
primary activation sequence follows the same remaining-time cap. After a
durable mutation claim, `ActivationControlTimeout` or
`RollbackDidNotConverge` retains the shared Lease until its safety TTL expires.

`strategy: ISSU` fails preflight with `ISSUVerificationUnsupported`. CVK does
not claim a non-disruptive upgrade until the platform backend can verify that
IOS-XE selected the ISSU path; `NoReboot` is not that verification.

---

## OTEL traces not appearing

**Check it's enabled:**

```bash
kubectl get ciscodevice <name> -o yaml | yq .spec.otel
```

**Verify VK pod startup:**

```bash
kubectl logs deploy/<device-name>-vk | grep -i otel
```

You should see one of:

- `OTEL topology exporter started` — good, emitting
- `Failed to initialise OTEL topology exporter` — endpoint unreachable or config invalid
- `driver does not implement TopologyProvider` — wrong driver (FAKE doesn't, XE does)

**Common misconfigurations:**

- `endpoint` has scheme prefix (wrong): `https://otel:4317`. Use `host:port` only.
- `insecure: false` against a plaintext gRPC collector — use `insecure: true` for typical in-cluster OTLP collectors without TLS.
- `intervalSecs` set below 10 — the minimum is enforced to 10 s; values below will silently use 60 s.

**No traces after 60 s**: check the collector logs — it will receive spans in batches. Splunk Observability Cloud can sometimes take a minute to surface the first trace.

---

## Pod stuck in `PullingImage` waiting state

### Symptom

The Pod has not reached `Running`, and its events show `Pulling` without a
subsequent `Pulled` event. Older workers may report `PullingImage` while a copy
fallback runs; current Standard delivery confirms the copy before installation.

### What is happening

For a new remote Standard installation, the device first downloads the tar to
flash through the synchronous RESTCONF copy RPC. CVK requires a successful copy
before app configuration and local installation. This can take several minutes,
depending on package size and network speed. A native `DEPLOYED` observation is
not evidence that a failed download succeeded.

Monitor the `Pulling` and `Pulled` events with `kubectl describe pod <name>`.
If copying fails, inspect the worker error and device logs. Check origin
reachability, HTTPS certificate validation, device storage and the destination
path. Correct the cause and let normal retry/fencing proceed; do not reset
mutation Leases or run an install against a leftover cache filename.

### Wait times

- A 500 MB image over a 100 Mb/s management link takes roughly 40 seconds for the copy alone, plus 30 seconds for app activation. Allow 3–5 minutes total.
- If the pod does not transition to `Running` after 10 minutes, check VK logs for errors:

```bash
kubectl -n <device-namespace> logs deploy/<device-name>-vk | grep -E "copy|error|Error"
```

### Using a preloaded local package

For offline deployment, pre-copy the tar to flash and reference that path with `imagePullPolicy: Never`:

```yaml
image: flash:/virtual-kubelet/my-app.tar
imagePullPolicy: Never
```

---

## `imagePullPolicy: IfNotPresent` still re-downloads the image every time

### Symptom

You set `imagePullPolicy: IfNotPresent` expecting a previous tar filename to be
reused, but a new app deployment downloads the remote package again.

### Why

A cache filename alone does not establish which image it contains. Standard
requires a completed device copy before every new remote installation, under
both `IfNotPresent` and `Always`. This avoids installing older package data after
a failed download. Existing app lifecycle reconciliation can reuse the installed
app; it does not treat an unchecked flash filename as proof of a successful pull.

### Offline deployment

Preload the desired package and use a device-local reference with
`imagePullPolicy: Never`, for example `flash:/virtual-kubelet/my-app.tar`.
Optional Verified adds package identity checks and a durable installation journal;
Standard does not require that configuration.

See also [Image Distribution](image-distribution.md) for serving registry images over HTTP.

---

## `imagePullPolicy: Never` with HTTP image URL

### Symptom

Pod immediately goes to `Failed` with:

```
status:
  phase: Failed
  message: "app ...: imagePullPolicy is Never but image is a remote URL ..."
```

### Why

`imagePullPolicy: Never` means the image must already exist on device flash and no download of any kind will be attempted. Using an HTTP or HTTPS URL with this policy is invalid.

### Fix

Either:

1. Change the image reference to a flash path: `flash:/virtual-kubelet/my-app.tar`
2. Or change the `imagePullPolicy` to `IfNotPresent` or `Always` to allow the VK to download it.

---

## Pod stuck `Failed` forever

Usually one of:

- `reason: NotFound` — VK pod was restarted and lost state. The pod recovery loop handles this automatically.
- `reason: ProviderFailed` — transient device issue. Recovery loop handles this.
- `reason: PackagePolicyInvalid` — see [above](#packagepolicyinvalid-false-positives).

The pod recovery loop resets matching Failed pods to `Pending` with exponential backoff (15 s → 5 min). You should see this in VK logs:

```
Recovered <n> stale failed pods
```

If the loop isn't running, check the VK pod is healthy (not crash-looping). The recovery goroutine starts with the rest of the VK and stops when the VK exits.

---

## Virtual node lingers after `CiscoDevice` deletion

Normally the controller deletes the virtual `Node` as part of finalizer cleanup. If you see a lingering node:

```bash
kubectl get node <device-name>
# Status: NotReady
```

This usually means the finalizer was skipped (force-delete of the CR, or the controller was down when deletion happened). Clean up by hand:

```bash
kubectl delete node <device-name>
```

Check no orphaned Deployment / ConfigMap remains:

```bash
kubectl -n <ns> get deploy,cm | grep <device-name>
```

Avoid `kubectl delete ciscodevice --force --grace-period=0` — it skips the finalizer and will cause this.

---

## A Secret update did not roll the VK pod

The controller normally watches referenced credential Secrets and copies their
`resourceVersion` into the Deployment pod template, which triggers an automatic
rollout. Compare the source and observed versions and check the manager:

```bash
kubectl -n <ns> get secret <secret-name> \
  -o jsonpath='{.metadata.resourceVersion}{"\n"}'
kubectl -n <ns> get deploy/<device-name>-vk \
  -o jsonpath='{.spec.template.metadata.annotations.cisco\.vk/credential-resource-version}{"\n"}'
kubectl -n cvk-system get deploy,pods
kubectl -n cvk-system logs deploy/cvk-cisco-virtual-kubelet-controller --tail=200
```

Confirm the `CiscoDevice` references that same-namespace Secret. After fixing
the manager or reference, the watch-driven reconcile should roll the pod. For
an immediate troubleshooting fallback, force one manually:

```bash
kubectl -n <ns> rollout restart deploy/<device-name>-vk
```

---

## Where to look next

- [Architecture](ARCHITECTURE.md) — internal state machines and data flow
- [Configuration](CONFIGURATION.md) — every field and its defaults
- [Observability](observability.md) — metrics and OTEL details
- GitHub issues — if your problem isn't listed here, file an issue with:
  - CiscoDevice spec (redact credentials)
  - `kubectl describe ciscodevice` output
  - VK pod logs (`--tail=200`)
  - `show app-hosting detail appid <id>` from the device

## Standard staging tar remains on flash

Check worker logs for `Standard staging cleanup confirmed absent`, cleanup
failure, or ownership-unavailable warnings. Automatic cleanup only covers fresh
files with a live ownership receipt; preloaded/explicit destinations, legacy
files and restart or uncertain-operation orphans are deliberately retained.
Never delete files just because their names begin with `cvk-` or `cvk-stage-`.
Inspect the exact file, active app/install state, worker diagnostics and normal
mutation fence before operator-directed removal. A consumed temporary tar can be
removed while its app runs, but an unconsumed installation may still need it.
Verify RESTCONF filesystem-read and exact `delete` RPC permissions if cleanup
fails. Do not clear a Lease or journal to accelerate cleanup or rollback. Keep
prior versioned upstream packages or caller-owned local packages for rollback.
See [Standard staging cleanup](CONFIGURATION.md#standard-staging-cleanup).
