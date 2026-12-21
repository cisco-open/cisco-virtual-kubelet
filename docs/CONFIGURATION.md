# Configuration Reference

This page documents the `CiscoDevice` custom resource and the explicitly marked
local-configuration variants. Unless a field is labelled local-only, it lives
under `spec` on the CR. The controller reads the CR, strips credentials and
controller-resolved references, and materializes the non-secret runtime
configuration into a ConfigMap that the VK pod reads — you do not edit the
ConfigMap directly. Credentials and private keys are never copied into that
ConfigMap. The public-CA option described below copies only validated public
certificates; other reference fields state how their Secrets are projected.

For device-side prerequisites (IOS-XE CLI config, DHCP pools, VLANs, etc.) and per-platform networking examples, see:

- [Catalyst 8000V](configuration-cat8000v.md) — VirtualPortGroup install
- [Catalyst 9000](configuration-cat9000.md) — AppGigabitEthernet install (access and trunk)
- [Catalyst AP](configuration-ap.md) — native IOx app hosting (opt-in Alpha)

## Minimal spec

```yaml
apiVersion: cisco.vk/v1alpha1
kind: CiscoDevice
metadata:
  name: cat9000-1
  namespace: default
spec:
  driver: XE
  address: "192.168.1.100"
  port: 443
  username: admin
  credentialSecretRef:
    name: cat9000-1-creds       # Secret with key: password
  tls:
    enabled: true
    insecureSkipVerify: false
  # allowUnsignedApps: true      # enable when running unsigned packages
                                  # (your own builds, or devices without
                                  # signed-verification enforcement)
  xe:
    networking:
      interface:
        type: AppGigabitEthernet
        appGigabitEthernet:
          mode: trunk
          vlanIf:
            dhcp: true
            vlan: 200
            guestInterface: 0
```

This Catalyst 9000 example assumes the VLAN and DHCP setup in the
[platform guide](configuration-cat9000.md). It requires a device certificate trusted by the
worker's system CA store and matching `spec.address`. For a private CA, see
[Shared TLS](#shared-tls) below. It leaves gNOI in backward-compatible `auto`
mode. Configure explicit verified
[`spec.gnoi`](gnoi-software-lifecycle.md#secure-ios-xe-gnxi) before invoking any
gNOI operation.

## CLI flags & environment variables

Runtime settings are generally passed as flags or environment variables.
Node name and log level also accept device-configuration fallbacks, as noted
below. See the [CLI reference](cisco-vk-cli.md#cisco-vk-run) for the full list.

| Flag | Env var | Default | Description |
|---|---|---|---|
| `--nodename` | `CISCO_VK_NODE_NAME`, then `VKUBELET_NODE_NAME` | `device.nodeName`, then `cisco-vk-<device-address>` | Resolution: flag → listed environment variables → `device.nodeName` → address-derived name; falls back to `cisco-virtual-kubelet` without an address. |
| `--config` / `-c` | — | `/etc/virtual-kubelet/config.yaml` | Device config path |
| `--kubeconfig` | `KUBECONFIG` | in-cluster | kubeconfig path |
| `--log-level` | `LOG_LEVEL` | `device.logLevel`, then `info` | Resolution: flag → environment → device setting → `info`; accepts `debug`, `info`, `warn`/`warning`, or `error`. |
| `--tls-cert-file` | — | `/etc/virtual-kubelet/tls/tls.crt` | Worker HTTPS listener certificate; if both files are absent, generate a self-signed pair under `/var/lib/virtual-kubelet/tls/`. |
| `--tls-key-file` | — | `/etc/virtual-kubelet/tls/tls.key` | Worker HTTPS listener key; exactly one file being present is an error. |
| — | `CISCO_VK_WORKER_TOKEN_AUDIENCE` | `cisco-vk-worker` | Audience required for incoming worker endpoint bearer tokens; independent of the worker's Kubernetes API token. |
| — | `CISCO_VK_WORKER_CLIENT_CA_FILE` | unset | Optional explicit client-auth CA file. Restart workers after rotation; see [Worker endpoint access](worker-endpoint-access.md). |
| — | `VK_DEVICE_PASSWORD` | — | Device password. Overrides `device.password` from the config file. Set by the controller when `credentialSecretRef` is used. |

## Configuration fields

### Core

| Field | Type | Required | Default | Notes |
|---|---|---|---|---|
| `driver` | enum | yes | — | `XE`, `NXOS`, `AP`, `XR`, `OPENCONFIG`, `FAKE`. `AP` supports [native IOx app hosting](configuration-ap.md) as an opt-in Alpha feature. `XE` is the broadest production driver. `NXOS` supports NX-API CLI app-hosting plus the initial NX-API REST/DME `NXOSConfig` Network as Code slice (`system`, `feature`, `feature_set`, `vlan`, `interface_ethernet`). `XR` and `OPENCONFIG` remain reserved placeholders. |
| `address` | string | yes | — | Management IP or hostname |
| `port` | int (1–65535) | no | AP: 8443; otherwise 443 (TLS) / 80 | Device API port. AP always uses HTTPS. IOS-XE uses RESTCONF/NETCONF/gNMI depending on transport; NX-OS uses NX-API CLI and NX-API REST/DME over HTTP(S). |
| `username` | string | yes | — | Device username |
| `password` | string | no | — | Device password. **Do not set in controller mode** — use `credentialSecretRef` instead. |
| `credentialSecretRef` | LocalObjectReference | no | — | Reference to a `Secret` in the same namespace containing key `password`. See [Security](security-credentials.md#credential-injection). |

### Shared TLS

The file paths in this block are directly usable in local configuration or a
custom Deployment that mounts them. For controller-managed device HTTPS,
`spec.tls.caSecretRef` projects a public CA bundle into both per-device worker
planes. Arbitrary local paths are not automatically mounted. Dedicated gNOI
trust remains separate: use `spec.gnoi.tls.secretRef` or IOS XE provisioning.

!!! info "Managed public-CA Secret introduced in v2026.11.1"
    `spec.tls.caSecretRef` requires the matching November CRD, admission
    contract, manager and worker image. Upgrade those components together.
    For installations staying on October `v2026.10.0`, use a system-trusted
    device certificate or an explicitly mounted CA file in a custom Deployment. The local `caFile`
    field alone does not arrange that mount in a controller-managed worker.

```yaml
tls:
  enabled: true
  insecureSkipVerify: false
  certFile: /path/to/client.crt
  keyFile: /path/to/client.key
  caFile:  /path/to/ca.crt
```

| Field | Type | Default | Notes |
|---|---|---|---|
| `tls.enabled` | bool | `false` | Enable HTTPS to the device |
| `tls.insecureSkipVerify` | bool | `false` | Skip certificate verification |
| `tls.certFile` | string | — | Local/custom-Deployment client certificate path; must be configured together with `tls.keyFile`. |
| `tls.keyFile` | string | — | Local/custom-Deployment client key path; must be configured together with `tls.certFile`. |
| `tls.caFile` | string | — | Local/custom-Deployment CA bundle path. |
| `tls.caSecretRef.name` | string | — | Same-namespace Secret containing `ca.crt`; per-device workers only. Requires verified TLS and excludes `caFile`. Only the public CA key is projected. |

An incomplete shared client-certificate pair now fails startup consistently
for configdriver, telemetry, gNOI, and NX-API consumers. Before upgrading,
remove any obsolete lone `certFile` or `keyFile`, or configure both paths.

For a CiscoDevice managed by the controller:

```yaml
spec:
  tls:
    enabled: true
    insecureSkipVerify: false
    caSecretRef:
      name: switch-https-public-ca
```

Create that Secret from the independently trusted CA bundle, with key `ca.crt`.
The HTTPS certificate must match the device address (IP SAN for an IP address).
Prefer a dedicated public-CA-only Secret. The controller validates its complete
`ca.crt` as public CA certificates and copies those public bytes into
`device-ca.crt` in the existing managed ConfigMap. Workers mount only that
validated snapshot, **not the mutable source Secret**. A later malformed or
key-containing Secret update therefore cannot be refreshed directly into a
running worker by kubelet. No `tls.key`, `ca.key`, unrelated key or invalid
bundle is copied. Public certificates in this ConfigMap are intentionally
readable to principals with ConfigMap-read access. This does not
change existing Kubernetes Secret-read permissions or replace RBAC isolation.
It does not provision/replace a certificate on the switch.

The controller binds the CA revision and SHA-256 into each worker template.
Workers verify the actual mounted bytes before opening clients. Rotation,
deletion or recreation triggers a fenced `Recreate` rollout; missing/malformed
CA material removes the public snapshot and leaves replacement workers unready
rather than falling back to insecure TLS. Revision/claim fencing precedes
replacement; convergence is asynchronous, not instantaneous connection revocation.
Managed software claims additionally re-read the current Secret revision, and
preparation receipts bind that revision so later trust changes block reuse.
Keep old receipts for audit; do not rewrite them after CA rotation.

Upgrade the CRD, native admission contract, manager and workers before enabling
this opt-in field. The manager attests the native public-CA-only projection
policy (including rejection of direct source-Secret projections); an older
manager must fail that changed contract at startup. The
controller-owned startup flag also makes older worker binaries reject the
configuration before startup. No arbitrary rollback is supported
while the reference remains enabled. The aggregator and standalone file
configuration must continue to use an explicitly mounted `caFile`; they do
not resolve Kubernetes CA references. Existing configurations without the new
field retain their current behavior.

### gNOI

| Field | Type | Default | Notes |
|---|---|---|---|
| `gnoi.transportSecurity` | enum | `auto` | `tls` forces TLS; `auto` follows `tls.enabled` and preserves legacy inference. |
| `gnoi.port` | int (1–65535) | mode-dependent | Overrides only the gNOI/gNXI endpoint port. Explicit TLS defaults to `9339`. Legacy `auto` inference uses `9339` for TLS, `50052` for plaintext, or preserves an existing nonstandard device port. |
| `gnoi.tls.secretRef.name` | string | — | Kubernetes only. Same-namespace Secret containing required `ca.crt` and, optionally, both `tls.crt` and `tls.key`. Requires `gnoi.transportSecurity: tls`. |
| `gnoi.tls.caFile` | string | — | Local config only. Required CA bundle path for dedicated verified gNOI TLS; rejected in a `CiscoDevice`. |
| `gnoi.tls.certFile`, `gnoi.tls.keyFile` | string | — | Local config only. Optional client certificate pair; configure both or neither. Rejected in a `CiscoDevice`. |
| `xe.gnoi.certificateProvisioning.certificateID` | string | — | IOS-XE only. Required for opt-in provisioning; 1–64 letters, digits, `.`, `_`, or `-`. |
| `xe.gnoi.certificateProvisioning.secretRef.name` | string | — | IOS-XE only. Required same-namespace Secret. `tls.crt` and `ca.crt` are required; `ca.key` enables the local `ProvisionCertificate` signer/action and should be removed after provisioning; `bootstrap.crt` is an optional exact leaf pin. |
| `xe.gnoi.certificateProvisioning.replaceTargetCABundle` | bool | — | IOS-XE only. Must be `true`; confirms that `ca.crt` is the complete desired replacement for IOS-XE's shared gNXI/gNMI CA bundle. |

For IOS-XE, explicit `spec.gnoi.transportSecurity: tls` selects its TLS-only
username/password metadata adapter. Verified trust comes from exactly one of:
the system root pool, verified shared `spec.tls`, dedicated `spec.gnoi.tls`, or
IOS-XE provisioning.
Dedicated gNOI TLS has no `enabled` or `insecureSkipVerify` controls. In a
`CiscoDevice`, it must reference a Secret; the controller validates and mounts
only its fixed keys read-only, then restarts an enabled per-device worker when
valid material changes. With global gNOI disablement, the existing worker omits
the trust projection and does not roll for Secret changes. Aggregated
config-only topology has no per-device worker.

```yaml
spec:
  gnoi:
    transportSecurity: tls
    port: 9339
    tls:
      secretRef:
        name: cat9000-1-gnoi-tls
```

For a direct local `cisco-vk run --config` file, use paths instead of a Secret
reference:

```yaml
device:
  gnoi:
    transportSecurity: tls
    tls:
      caFile: /run/cvk/gnoi/ca.crt
      # certFile and keyFile are an optional pair for mutual TLS.
```

IOS-XE certificate provisioning is intentionally scoped under `spec.xe.gnoi`.
Its Secret automatically supplies isolated bootstrap and steady-state gNOI
trust, so `spec.gnoi.tls` and `spec.xe.gnoi.certificateProvisioning` are
mutually exclusive. Top-level `spec.tls.insecureSkipVerify: true` is accepted
for an unrelated transport only when gNOI uses one of those dedicated verified
trust sources. Provisioning is performed only by the gated
`ProvisionCertificate` action; read-only `GNOIOSVerify` never installs a
certificate.
See the [secure authentication and provisioning workflow](gnoi-software-lifecycle.md#secure-ios-xe-gnxi)
and its [security guidance](security-tls.md#secure-ios-xe-gnoi). Environment
overrides remain documented in the [CLI reference](cisco-vk-cli.md#additional-environment-variables).

### Node and pod topology

| Field | Type | Default | Notes |
|---|---|---|---|
| `podCIDR` | string | — | IOS-XE static-address input when DHCP is off. The current implementation gives only the first container a fixed address and does not allocate unique addresses across Pods; see the limitation below. |
| `labels` | map[string]string | `{}` | Legacy extra Node labels. In managed topology, non-topology values remain compatible, but topology values must agree with protected `metadata.labels` and the administrator projection allowlist. |
| `taints` | []v1.Taint | `[]` | Extra Node taints. In managed topology the manager, not the worker, owns the projected/static taint set. |
| `maxPods` | int32 | `16` | Pod capacity advertised to Kubernetes; not discovered device app-hosting capacity. Managed topology requires `1–110`. Choose a value that fits the platform's actual capacity. |
| `region` | string | — | Legacy region source. In managed topology, authoritative `metadata.labels["topology.kubernetes.io/region"]` must be present and this value may only agree with it. |
| `zone` | string | — | Legacy zone source. In managed topology, authoritative `metadata.labels["topology.kubernetes.io/zone"]` must be present and this value may only agree with it. |

For scheduling and fleet rollouts, use protected `CiscoDevice.metadata.labels`
and the opt-in administrator policy described in
[Managed topology and topology-aware IOS-XE rollouts](topology-awareness.md).
Only region, zone, and allowlisted `topology.cisco.vk/*` keys reach Nodes;
`operations.cisco.vk/*` labels remain rollout-only risk data.

!!! warning "Static addressing is not IP address management"
    With DHCP disabled, IOS-XE derives the first container's IPv4 address from
    the `podCIDR` network address by adding `10` to its last octet. It does not
    reserve addresses across Pods, so separate Pods reuse that address;
    subsequent containers receive no static address from this calculation.
    Use DHCP for multiple independent workloads.

### Resource limits

These fields configure device app profiles. Despite their `default` names,
configured `defaultCPU` and `defaultMemory` override the corresponding
container requests; IOS-XE also applies `defaultStorage` this way. They do not
set Node capacity or allocatable resources. Node capacity comes from the
driver's capacity reporting and `maxPods`.

```yaml
resourceLimits:
  defaultCPU: "500m"
  defaultMemory: "512Mi"
  defaultStorage: "500Mi"  # IOS-XE only; omit for NX-OS
```

| Field | Type | Notes |
|---|---|---|
| `resourceLimits.defaultCPU` | string | Device-wide app-profile CPU override; replaces the container CPU request when set. |
| `resourceLimits.defaultMemory` | string | Device-wide app-profile memory override; replaces the container memory request when set. |
| `resourceLimits.defaultStorage` | string | IOS-XE app-profile disk override; replaces the ephemeral-storage request when set. NX-OS rejects this setting and explicit ephemeral-storage requests. |
| `resourceLimits.maxCPU` | string | Reserved field; currently not enforced by the drivers. |
| `resourceLimits.maxMemory` | string | Reserved field; currently not enforced by the drivers. |
| `resourceLimits.maxStorage` | string | Reserved field; currently not enforced by the drivers. |
| `resourceLimits.others` | map[string]string | Driver-specific settings. For NX-OS, `maxApps` overrides the conservative app-hosting slot guard. These are not automatically advertised as Kubernetes extended resources. |

Without a request or a device override, both app-profile implementations start
with `1000m` CPU, `512Mi` memory, `1024Mi` disk and one vCPU. IOS-XE rounds CPU
limits up to a vCPU count; NX-OS rejects CPU limits above `1000m`. Memory limits
are not directly read by the profile
conversion. Kubernetes admission may populate requests before the Pod reaches
CVK. Do not use the reserved `max*` fields as resource-enforcement controls.

NX-OS maps each Kubernetes container to one NX-OS app-hosting app. CVK defaults
the NX-OS app-slot guard to `4`, matching the observed Nexus 9300v lab ceiling,
and rejects oversized pods before sending config. Raise `resourceLimits.others.maxApps`
only after validating a higher platform-specific limit. NX-OS app-resource
profile values are bounded to the platform's 16-bit CLI fields; CPU milli-units
or memory MiB above `65535` are rejected before any app-hosting configuration is
sent.

### Logging

```yaml
logLevel: info   # debug | info | warn | error
```

The `logLevel` field is passed to the VK pod as the `--log-level` flag on the container.

### App packaging

| Field | Type | Default | Notes |
|---|---|---|---|
| `allowUnsignedApps` | bool | `false` | When `true`, CVK performs two actions: **(1)** on connect it writes the persistent IOS-XE `sign-verification: false` control and invokes the app-hosting runtime verification-disable RPC; **(2)** the reconciler treats `iox-pkg-policy-invalid` during `INSTALLING` as a transient signal rather than a fatal error. Both device operations must be accepted before unsigned installs can work. Enable only for unsigned custom or test packages; production packages should remain signed. If the platform refuses the runtime change, CVK logs a warning and unsigned installs remain blocked even when the configuration datastore reads `false`. See [Troubleshooting → PackagePolicyInvalid](troubleshooting.md#packagepolicyinvalid-false-positives). |

### OpenTelemetry topology

```yaml
otel:
  enabled: true
  endpoint: "otel-collector.observability.svc:4317"
  insecure: true
  serviceName: "cisco-network"
  intervalSecs: 60
```

| Field | Type | Default | Notes |
|---|---|---|---|
| `otel.enabled` | bool | `false` | Toggle topology trace emission |
| `otel.endpoint` | string | — | OTLP gRPC collector endpoint. **Required** when `enabled: true`. |
| `otel.insecure` | bool | `true` | Skip TLS on the gRPC connection |
| `otel.serviceName` | string | `"cisco-network"` | Base service name. The device hostname is appended → `"cisco-network.<hostname>"`. |
| `otel.intervalSecs` | int (min 10) | `60` | Interval between trace emissions |

OTEL export only happens when the driver implements `TopologyProvider` (the IOS-XE driver does). See [Observability → OpenTelemetry](observability.md#opentelemetry-topology-export).

### XEConfig — IOS-XE networking

Required when `driver: XE`. The `type` field selects which mode is in use; exactly one of the mode-specific blocks must be set to match.

```yaml
xe:
  networking:
    interface:
      type: VirtualPortGroup      # | AppGigabitEthernet | Management
      virtualPortGroup: { ... }
      appGigabitEthernet: { ... }
      management: { ... }
```

| `type` | Typical platform | Details |
|---|---|---|
| `VirtualPortGroup` | Catalyst 8000V | [configuration-cat8000v.md](configuration-cat8000v.md) |
| `AppGigabitEthernet` | Catalyst 9000 | [configuration-cat9000.md](configuration-cat9000.md) |
| `Management` | Either (containers on management network) | [Below](#management-interface-both-platforms) |

For AppGigabitEthernet, top-level `appGigabitEthernet.dhcp` applies only to
access mode with VLAN `0`. Other access and trunk configurations use
`appGigabitEthernet.vlanIf.dhcp`.

## Management interface (both platforms)

The Management interface mode places containers on the device's management network rather than on a dedicated App Hosting interface. It is supported on both Catalyst 8000V and Catalyst 9000.

```yaml
xe:
  networking:
    interface:
      type: Management
      management:
        dhcp: true
        guestInterface: 0
```

| Field | Type | Default | Notes |
|---|---|---|---|
| `dhcp` | bool | `false` | DHCP on the management interface. If `false`, use the limited static `podCIDR` calculation described above. |
| `guestInterface` | uint8 (0–3) | `0` | Container-side interface index (0 = eth0). |

Note that putting containers on the management network exposes them directly to management traffic and any ACLs in place there. For workload isolation, prefer VirtualPortGroup (on Catalyst 8000V) or AppGigabitEthernet (on Catalyst 9000).

## Example pod manifest

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: hello-app
  namespace: default
spec:
  nodeName: cat9000-1
  tolerations:
  - key: virtual-kubelet.io/provider
    operator: Exists
  containers:
  - name: hello
    image: flash:/hello-app.iosxe.tar
    resources:
      requests:
        memory: "256Mi"
        cpu: "500m"
      limits:
        memory: "512Mi"
        cpu: "1000m"
```

!!! note
    The container image reference can be either:

    - **A flash path** (`flash:/...`, `bootflash:/...`) — image tar must be pre-loaded on the device.
    - **An HTTP(S) URL** — the VK requests a device-side copy and confirms completion before installing from flash (see [Image delivery](#image-delivery) below).

    A registry reference such as `nginx:latest` is not accepted. To serve registry images to devices, see [Image Distribution](image-distribution.md).

    Package policy (signed vs unsigned) can be managed via `spec.allowUnsignedApps: true` in the `CiscoDevice` spec — CVK configures the device and adjusts reconciler behaviour automatically. The equivalent IOS-XE CLI is `no app-hosting signed-verification`.

## Image delivery

Standard remains the default and uses the existing Pod image reference. It
requires no user-supplied artifact descriptors, installation journal or additional
device configuration. For remote package URLs, CVK first asks the device to
download to an explicit flash path using the existing synchronous RESTCONF `copy` RPC. CVK
requires its qualified completion response before configuring the app, installing
from that local path, activating or starting it. A failed or ambiguous copy stops
this flow; CVK does not retry installation from an unchecked cache filename.

This ordering addresses IOS-XE reporting `DEPLOYED` after a failed URL download
while reusing older package data. App operational state alone cannot prove that
the requested package was downloaded. Device-local package references retain
their preloaded workflow. Remote delivery therefore requires device permission
for the existing copy RPC and writable flash space. Existing apps are not
automatically replaced when a worker is upgraded. Roll out a new Pod to replace
an affected installation. Copy completion does not provide a package digest or
signature check; select optional [Verified artifact delivery](verified-artifact-preflight.md)
when package identity and durable installation evidence are required.

The synchronous copy response must contain `RPC request successful`. Empty,
malformed or unrecognized responses stop delivery, including HTTP 2xx replies.
This completion contract has historical IOS-XE 17.18 evidence; qualify the
extracted change on the target firmware before deployment.

To prepare registry images from Docker Hub, GHCR, or a private registry for delivery, see [Image Distribution](image-distribution.md).

### `imagePullPolicy`

| Value | Behaviour for Standard app packages |
|---|---|
| `Always` | A new remote installation must successfully copy the URL to flash before installation. |
| `IfNotPresent` (default) | Existing apps can continue through lifecycle reconciliation. A new remote installation must successfully copy; a filename alone does not establish a reusable cache entry. |
| `Never` | Reference a package already present on the device. Remote URLs are rejected before installation. |

For a new remote app, `IfNotPresent` therefore performs the same transfer as
`Always`. Offline deployment uses a preloaded device-local path with `Never`.
These package policies are separate from the Kubernetes image pull policy used
to launch the CVK worker itself. Normal device mutation guards remain in effect
after errors and worker restarts; do not clear their Leases to accelerate retries.

### Updating Standard app images

Changing a container's image reference replaces only that container's app when
CVK can establish which image is installed. For newly recorded installations,
CVK compares the exact source reference with a device-persisted binding to the
native installed package path. An unchanged reference leaves a healthy app
running. Changing the bytes served at an unchanged URL is not detected; use
immutable, versioned references for updates.

The binding reserves one of the device's 30 RunOpts lines and contains SHA-256
digests of the source reference and installation path. It stores no raw URL or
credentials and does not verify package contents. CVK checks the binding against
native package information before using it, including after a worker restart.
Missing, inconsistent or unsettled observations return an error and preserve
the existing app instead of guessing its image. A failed inventory read
leaves running apps untouched. For partial inventory, CVK can install only the
containers confirmed absent from both device inventories.

For a remote image replacement, CVK stages all replacement packages before it
stops any app. It then replaces apps one at a time. Before moving to the next app, CVK re-reads the
device configuration and the native package path. If the binding or RUNNING
state remains unconfirmed after three observations, replacement pauses.
If flash space or transfer fails during staging, the installed apps keep running. Remove the
`cisco.io/apphost-package-dest` annotation for in-place remote replacement so
CVK can use an isolated staging path. Initial installs can still use an
explicit destination. If installation fails after teardown, restore the prior
immutable image reference through Kubernetes once the device operation is
settled.

For offline replacement, use a qualified device path such as
`flash:/packages/app-v2.tar`. CVK checks for a regular file before staging
and again before stopping the serving app. Missing files, ambiguous partitions
and unsupported filesystem queries leave that app running. Verify that the
worker can read the device's exact file inventory before an offline rollout.
File presence alone does not establish package integrity.

On startup, CVK matches device app IDs to live Pod UIDs even when the first
configuration inventory is empty. A change to an unrelated label or annotation
can proceed during replacement. Changes to lifecycle settings, managed device
identity, referenced environment values or workload eligibility still interrupt
a stale callback.

The `AppImageConverged` Pod condition describes whether the installed references
match the requested images. A running previous version can stay Ready while an
image change is pending. If conflicting source bindings share a native package
path, CVK reports the image as unconfirmed.

Immediately after an edit, Kubernetes can still show a positive condition
from the previous image. The preflight command reports that match as
`Unknown` if the names or images in `status.containerStatuses` differ from
`spec.containers`, the Pod is Pending, or the provider reports a failure.
Wait for the current spec to be reflected in status and verify the application
version independently before promoting a rollout.

Older remote installations may report only a local staging path or explicit
package destination, without a binding to the original source. CVK cannot safely
infer their source from that filename or from Pod status. If an update reports
that the legacy app has no source image identity, explicitly recreate the Pod
with the intended image; a worker upgrade alone does not replace the app.

!!! note "Device qualification required"
    Qualify image updates on the target IOS-XE firmware before deployment.
    Verify native package identity and binding persistence across unchanged-image
    updates, changed-image replacement, worker restarts and failed-install retries.
    Passing unit tests alone does not establish this device behavior.

### Standard staging cleanup

On a Catalyst 8000V (C8000V), a worker queues Standard installs for the
same router, even when Pods use different destination files. Allow time
for earlier copies and installs to finish. Status checks and deletion
can still run. If an install response is uncertain, CVK waits for device
evidence before allowing another install.

If a Pod is Ready but `AppImageConverged` is `Unknown`, check
`show app-hosting detail appid <app-id>` on the router. A running guest
with both **Path** and **URL Path** blank cannot confirm the installed
image. Keep the rollout on hold until the identity is confirmed. A file
checksum alone only identifies the archive.

Prefer automatic destinations for remote installs and recovery. With
`cisco.io/apphost-package-dest`, a single-container Pod uses the exact path.
For a multi-container Pod, CVK inserts the app ID before the final extension
of each remote package filename. For example, `flash:/bundle.tar` becomes
`flash:/bundle-<appID>.tar` for each app. The directory stays the same.
These files remain caller-owned. Provide separate destinations for different
Pods on the same device. CVK rejects an explicit copy if another app claims
the same destination or uses it as an offline source. It treats `flash:`
and `bootflash:` as potential aliases when checking for collisions.

For a new remote installation without `cisco.io/apphost-package-dest`, CVK uses a
fresh random `flash:/cvk-stage-<uuid>.tar` destination (on the Catalyst 8000V,
`bootflash:/cvk-stage-<uuid>.tar`). Qualified filesystem
observations must prove it absent before CVK records ownership. CVK automatically
removes the owned temporary file after native RUNNING or confirmed app teardown;
a definitive synchronous HTTP 4xx rejection also permits partial-download cleanup.
Each active transfer/install attempt protects its staging files through the
configuration and install handoff. Concurrent or delayed status observations
cannot authorize cleanup of a newer attempt's package.
Deletion uses the existing RESTCONF `delete` RPC and confirms exact-file absence.
Automatic cleanup requires permission for that RPC; a cleanup failure retains
the receipt/file and reports an error instead of assuming deletion succeeded.

On the **Catalyst 8000V**, IOS XE can return `bootflash:` for an installation
requested through `flash:`. CVK checks the chassis product ID and the device
partition inventory before accepting that alias. It requires a single primary
`bootflash:`, no separate `flash:`, and an exact case-sensitive path. The
worker reads the partition's names and types and checks the full path locally.
It stops automatic staging when the partition or file inventory is ambiguous,
unavailable or exceeds the response limit. Verify the running app and
`show file systems` before retrying. An alias alone never grants permission to
delete a file.

If a Pod reports `ProviderFailed`, its previous conditions can still appear
while Kubernetes catches up. The preflight command treats stale positive
conditions as unknown. Check the actual service and wait for a fresh observation
before proceeding.

Historical [C9K staging qualification](evidence/standard-iosxe-2026-11-06-staging-cleanup/README.md)
documents earlier upgrade, rollback and cleanup behavior. It does not qualify
the image-binding changes described above on a target firmware.

Local/preloaded paths and explicit package destinations remain caller-owned and
are retained, including filenames that resemble CVK temporary files. An explicit
destination or local path that aliases an actively owned or deleting staging
file is rejected; it cannot overwrite or adopt another in-flight installation.
CVK never sweeps a directory or adopts legacy files by prefix. Normal device mutation
guards also cover cleanup. Copy/delete uncertainty and unconsumed installs retain
the file; cleanup failures are logged and preserve normal safety fences.
Ownership receipts exist only in the live worker: a replacement worker preserves
unreceipted files for operator inspection. On other platforms, if ownership cannot be established
because qualified filesystem observations are unavailable, ordinary copy-first
delivery proceeds to a unique unowned destination, logs a warning and retains it.
No additional staging configuration is required.

Installed apps and temporary tars have separate lifecycles: the tar can be
removed while the app runs. Deployment-history rollback makes a new copy from
the prior image URL, so keep immutable versioned packages available at stable
URLs, or retain an explicit/preloaded local package. Automatic cleanup is not a
persistent rollback cache, cryptographic identity check or crash-orphan sweeper.

### `imagePullSecrets`

When the image is served from a registry that requires authentication, provide credentials via a Kubernetes `Secret` and reference it from `spec.imagePullSecrets`. The VK embeds the credentials as HTTP basic auth in the copy RPC URL.

```yaml
spec:
  imagePullSecrets:
  - name: registry-credentials
```

The referenced Secret should be of type `kubernetes.io/dockerconfigjson` or contain a `token` key. The VK tries the following fields in priority order: `token` key → `.dockerconfigjson` `identitytoken` → `.dockerconfigjson` `registrytoken` → `.dockerconfigjson` `username`/`password` → `.dockerconfigjson` `auth` (base64 `user:pass`).

Secret and ConfigMap references are resolved only in the Pod's namespace, including
image updates and recovery after a worker restart. Docker config credentials must
match the package URL's host and port; a credential entry with a path applies only
within that path. An entry for another host is never attached to the download URL.
If no entry matches, delivery proceeds without injected credentials. Explicit URL
credentials retain their existing behavior. Use HTTPS for authenticated downloads:
HTTP remains supported, but does not protect credentials or package contents in
transit. Token credentials cannot be applied because the copy RPC has no header
field; use a supported basic-auth endpoint instead.

!!! note
    Authentication is applied to the copy RPC, where the device initiates the download. Namespace/credential resolution errors stop an image update before removing the existing app. Transfer failures can still occur after teardown.

### Pod annotations for the copy path

Two optional annotations tune the delivery path; neither is required for Standard:

| Annotation | Default | Description |
|---|---|---|
| `cisco.io/apphost-package-dest` | Automatic unique stage under `flash:` or C8000V `bootflash:` | Explicit destinations are retained. Multi-container Pods add the app ID to each remote filename as described under [Standard staging cleanup](#standard-staging-cleanup). The automatic path requires no directory creation and is eligible for ownership-safe cleanup; custom parent directories must already exist. Must use an IOS-XE filesystem prefix (`flash:`, `bootflash:`, `harddisk:`, `usb:`, `nvram:`); each path segment may contain only ASCII letters, digits, `-`, `.`, `_`, or `~`. |
| `cisco.io/apphost-package-timeout` | `180s` (3 min) | Per-status wait limit for each app-hosting lifecycle transition (for example, `DEPLOYED`, `ACTIVATED`, then `RUNNING`); a multi-stage install can therefore take more than this value overall. Accepts Go duration strings (`3m`, `300s`) or bare seconds (`180`). Clamped to [10s, 30m]. |

```yaml
metadata:
  annotations:
    cisco.io/apphost-package-dest:    "flash:/virtual-kubelet/my-app.tar"
    cisco.io/apphost-package-timeout: "5m"
```

### Kubernetes pod events

During image delivery the VK emits pod events visible in `kubectl describe pod`:

| Event | Reason | When |
|---|---|---|
| Normal | `Pulling` | Device copy of the remote package started; URL credentials and query parameters are omitted |
| Normal | `Pulled` | The copy RPC confirmed completion at the device-local destination |

## See also

- [Catalyst 8000V](configuration-cat8000v.md) — VirtualPortGroup install walkthrough
- [Catalyst 9000](configuration-cat9000.md) — AppGigabitEthernet install walkthrough
- [Examples](https://github.com/cisco-open/cisco-virtual-kubelet/tree/v2027.1.0/examples/configs) — full working configs for every interface mode
- [Security](security.md) — credential injection via Secrets
- [Observability](observability.md) — OTEL and metrics configuration in detail
- [Troubleshooting](troubleshooting.md) — common configuration issues
