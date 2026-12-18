# CRD Reference

Cisco Virtual Kubelet is operated primarily through Kubernetes custom
resources. This page maps the CRDs shipped by the chart to their purpose,
controller boundary, and common operator workflow.

Looking for YAML? [Choose a complete manifest](examples/index.md), including
[IOSXEConfig](examples/ios-xe.md), [NXOSConfig](examples/nx-os.md),
[DeviceOperation and IOSXETelemetry](examples/observe.md), or a
[Catalyst AP CiscoDevice and Pod](configuration-ap.md#enroll-and-schedule).

## CRDs At A Glance

```bash
$ kubectl api-resources | grep -E 'cisco|iosxe|nxos|deviceoperations'
NAME                         SHORTNAMES      APIVERSION                  NAMESPACED   KIND
ciscodevices                 cvk             cisco.vk/v1alpha1          true         CiscoDevice
networkcontrollers           netctrl         cisco.vk/v1alpha1          true         NetworkController
networkcontrollerconfigs     nccfg           config.cisco.vk/v1alpha1   true         NetworkControllerConfig
iosxeconfigs                 iosxecfg        config.cisco.vk/v1alpha1   true         IOSXEConfig
nxosconfigs                  nxoscfg         config.cisco.vk/v1alpha1   true         NXOSConfig
iosxeconfigdefaults          iosxedefaults   config.cisco.vk/v1alpha1   false        IOSXEConfigDefaults
iosxedevicegroupconfigs      iosxegroup      config.cisco.vk/v1alpha1   true         IOSXEDeviceGroupConfig
iosxeinterfacegroupconfigs   iosxeifgroup    config.cisco.vk/v1alpha1   true         IOSXEInterfaceGroupConfig
iosxetemplates               iosxetpl        config.cisco.vk/v1alpha1   true         IOSXETemplate
iosxeconfigbundles           iosxebundle     config.cisco.vk/v1alpha1   true         IOSXEConfigBundle
iosxeconfigrevisions         iosxerev        config.cisco.vk/v1alpha1   true         IOSXEConfigRevision
iosxeconfigapplylogs         iosxelog        config.cisco.vk/v1alpha1   true         IOSXEConfigApplyLog
iosxediagnostics             iosxediag       config.cisco.vk/v1alpha1   true         IOSXEDiagnostic
iosxetelemetries             iosxetel        config.cisco.vk/v1alpha1   true         IOSXETelemetry
deviceoperations             devop           ops.cisco.vk/v1alpha1      true         DeviceOperation
iosxeoperationalactions      xeop            ops.cisco.vk/v1alpha1      true         IOSXEOperationalAction
iosxesoftwareupgrades        xeupgrade       ops.cisco.vk/v1alpha1      true         IOSXESoftwareUpgrade
iosxesoftwarerollouts        xerollout       ops.cisco.vk/v1alpha1      true         IOSXESoftwareRollout
```

!!! warning "CRD maturity"
    All CRDs are currently versioned `v1alpha1`. CRDs marked **Beta** below
    cover feature areas that are functional and tested but whose schemas and
    behaviours are still stabilising. Evaluate them in non-production
    environments before broader rollout. CRDs marked **Stable** cover the
    core pod-hosting and device-management surface that has been in service
    across multiple releases. CRDs marked **Alpha** define a tested generic
    extension boundary with two adapters of limited, documented scope:
    Catalyst SD-WAN Manager (fixture-qualified) and Nexus Dashboard.
    **Experimental** marks opt-in, controlled-evaluation workflows whose
    qualification limits must be reviewed before use.

| Kind | Scope | Maturity | Primary use |
|---|---:|---|---|
| `CiscoDevice` | Namespaced | **Stable** | Declares one managed device and drives the per-device VK deployment. |
| `NetworkController` | Namespaced | **Alpha** | Declares one external controller endpoint and its isolated worker contract. Adapter types: `sdwan` and `nexus-dashboard`; a type with no adapter creates no worker. `nexus-dashboard` can also adopt its switches as `CiscoDevice` objects through the opt-in `spec.deviceAdoption`. |
| `NetworkControllerConfig` | Namespaced | **Alpha** | Carries resolved, versioned controller-centric Network as Code intent. Consumed by the `sdwan` adapter, which can apply to SD-WAN Manager when `spec.mode: apply` is selected; `Retain` is the only deletion policy, so remote pruning and deletion are not implemented. The `nexus-dashboard` adapter does not consume it. |
| `IOSXEConfigDefaults` | Cluster | **Beta** | Fleet-wide baseline configuration merged into device intent. |
| `IOSXEDeviceGroupConfig` | Namespaced | **Beta** | Shared configuration for selected devices. |
| `IOSXEInterfaceGroupConfig` | Namespaced | **Beta** | Shared configuration for selected interfaces on selected devices. |
| `IOSXETemplate` | Namespaced | **Beta** | Reusable parameterized configuration fragments. |
| `IOSXEConfig` | Namespaced | **Beta** | Per-device Network as Code intent, drift detection, apply, and rollback. |
| `NXOSConfig` | Namespaced | **Beta** | Per-device NX-OS Network as Code intent over NX-API REST/DME for `system`, `feature`, `feature_set`, `vlan`, and `interface_ethernet`. |
| `IOSXEConfigBundle` | Namespaced | **Beta** | Fans one config template out across selected devices. |
| `IOSXEConfigRevision` | Namespaced | **Beta** | Immutable resolved-intent history used for rollback and audit. |
| `IOSXEConfigApplyLog` | Namespaced | **Beta** | Per-apply audit entries with family and diff metadata. |
| `IOSXEDiagnostic` | Namespaced | **Beta** | Read-only command capture, one-shot or scheduled. |
| `IOSXETelemetry` | Namespaced | **Beta** | gNMI subscriptions mapped to OpenTelemetry signals. |
| `DeviceOperation` | Namespaced | **Beta** | Auditable read-only operational requests, including gNOI probes. |
| `IOSXEOperationalAction` | Namespaced | **Beta** | One-shot write-class gNOI actions with confirmation and events. Requires `--enable-write-class-gnoi`. |
| `IOSXESoftwareUpgrade` | Namespaced | **Beta** | Multi-phase gNOI software install, activate, verify, and rollback. Requires `--enable-iosxesoftwareupgrade`. |
| `IOSXESoftwareRollout` | Namespaced | **Experimental** | Manager-owned, topology-aware software campaigns that create per-device `IOSXESoftwareUpgrade` objects. Disabled by default; requires managed topology and the software-upgrade gate. |

## CiscoDevice

`CiscoDevice` is the inventory and lifecycle root. The manager watches it,
creates or updates a per-device VK deployment, and that VK registers a virtual
node that can host Kubernetes pods through device App-Hosting.

Use it when you want Kubernetes to see a Cisco device as a schedulable node.
Important fields include `spec.driver`, `spec.address`,
`spec.credentialSecretRef`, `spec.transport`, `spec.gnoi`, `spec.xe.gnoi`,
`spec.configPrereqs`, and `spec.opsPolicy`.

```yaml
apiVersion: cisco.vk/v1alpha1
kind: CiscoDevice
metadata:
  name: cat9300-4
  labels:
    site: lab
    role: access
spec:
  driver: XE
  address: 198.51.100.104
  port: 443
  username: cisco
  credentialSecretRef:
    name: cat9300-4-credentials
  transport: restconf
  maxPods: 16
  xe:
    networking:
      interface:
        type: AppGigabitEthernet
        appGigabitEthernet:
          mode: trunk
          vlanIf:
            dhcp: true
            vlan: 300
            guestInterface: 0
```

For secure gNOI transport and opt-in certificate provisioning, see the
[configuration reference](CONFIGURATION.md#gnoi) and the
[secure gNOI workflow](gnoi-software-lifecycle.md#secure-ios-xe-gnxi).
Kubernetes-specific gNOI trust uses a same-namespace
`spec.gnoi.tls.secretRef`; local certificate paths are rejected by admission.
Choose either that generic trust source or
`spec.xe.gnoi.certificateProvisioning`, not both.

```bash
$ kubectl get cvk
NAME        DRIVER   ADDRESS          PHASE   AGE
cat9300-4   XE       198.51.100.104   Ready   42m

$ kubectl get nodes -l cisco.io/device=cat9300-4
NAME        STATUS   ROLES   AGE   VERSION
cat9300-4   Ready    agent   41m   v1.30.0-vk
```

## Network controller scaffold (Alpha)

`NetworkController` (`cisco.vk/v1alpha1`) defines an HTTPS controller endpoint,
credential and trust references, neutral connection limits, and an open
adapter type. `NetworkControllerConfig`
(`config.cisco.vk/v1alpha1`) targets that endpoint with resolved, explicitly
versioned controller-centric Network as Code intent and section ownership.
The controller `type` and `endpoint` form an immutable stable identity;
credentials and TLS trust may rotate in place. Moving to a replacement
endpoint requires a new `NetworkController` and explicit config retargeting so
asynchronous task and ownership state cannot be replayed against another
controller.

These CRDs are a generic extension API, not a claim of built-in support for
Catalyst Center or any other controller. Two adapters are registered:

- `sdwan` ([Catalyst SD-WAN](controllers/sdwan.md)) is a fixture-qualified
  increment, not full NetAsCode parity. It applies intent to SD-WAN Manager
  only when `spec.mode: apply` is selected; remote pruning and deletion are
  not implemented (`Retain`).
- `nexus-dashboard` ([Nexus Dashboard](controllers/nexus-dashboard.md))
  reports health, ND version and switch inventory. With the opt-in
  `spec.deviceAdoption`, it creates standalone `CiscoDevice` objects for
  reachable NX-OS switches; it never changes ND configuration and has no
  `NetworkControllerConfig` support yet.

A `spec.type` with no registered adapter fails closed and creates no worker.
Duplicate fencing compares the exact stored endpoint
string only within one namespace, which remains the Kubernetes trust and RBAC
boundary. See the
[Network Controller Extension Guide](controller-extension-guide.md) for the
registration, isolation, lifecycle, and security contracts.

## Configuration CRDs

!!! warning "Beta"
    The device configuration CRDs below are **Beta** (`v1alpha1`). Their
    schemas, managed families, and drift-detection behaviour are still
    expanding.
    Evaluate in non-production environments before broader rollout.

The IOS-XE configuration CRDs work together. Defaults, groups, interface groups,
templates, and per-device source are resolved into canonical intent. The config
driver plans the change, applies managed families, verifies drift, and records
history. `NXOSConfig` uses the same common reconciliation contract for
per-device NX-OS intent, but starts with a narrower family set over NX-API
REST/DME.

Typical flow:

```text
IOSXEConfigDefaults
  + IOSXEDeviceGroupConfig
  + IOSXEInterfaceGroupConfig
  + IOSXETemplate
  + IOSXEConfig / IOSXEConfigBundle
  -> resolved intent
  -> managed family writers
  -> RESTCONF, NETCONF, or gNMI transport
  -> IOS-XE running config
  -> status, revision, and apply log

NXOSConfig
  -> managed family writers
  -> NX-API transport
  -> NX-OS running config
  -> status and verify result
```

### IOSXEConfigDefaults

`IOSXEConfigDefaults` is cluster-scoped baseline intent. Use it for fleet-wide
configuration that should apply before namespace or device-specific overrides.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfigDefaults
metadata:
  name: enterprise-baseline
spec:
  configuration:
    ntp:
      servers:
        - address: 192.0.2.10
    aaa:
      new_model: true
```

### IOSXEDeviceGroupConfig

`IOSXEDeviceGroupConfig` selects devices by explicit references or labels and
contributes shared intent. Use it for site, role, or platform configuration.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEDeviceGroupConfig
metadata:
  name: lab-access
spec:
  deviceSelector:
    matchLabels:
      site: lab
      role: access
  configuration:
    logging:
      hosts:
        - 192.0.2.30
```

### IOSXEInterfaceGroupConfig

`IOSXEInterfaceGroupConfig` applies shared intent to matching interfaces on
matching devices. Use it for repeated switchport, VLAN, trunk, or management
patterns.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEInterfaceGroupConfig
metadata:
  name: app-hosting-uplinks
spec:
  deviceSelector:
    matchLabels:
      role: access
  interfaceSelector:
    - type: GigabitEthernet
      namePattern: "1/0/[1-4]"
  configuration:
    interface_ethernet:
      interfaces:
        - description: "Kubernetes app-hosting access"
          enabled: true
```

### IOSXETemplate

`IOSXETemplate` stores reusable fragments. Templates keep common intent in one
place and let `IOSXEConfig` inject values from the target device or namespace.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXETemplate
metadata:
  name: snmp-site-template
spec:
  parameters:
    - name: site
      type: string
      required: true
  configuration:
    snmp_server:
      location: "{{ .site }}"
```

### IOSXEConfig

`IOSXEConfig` is the main per-device declarative configuration CRD. Use it for
managed YANG families, drift detection, dry-run style planning, transaction
mode, source version selection, and rollback.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: cat9300-4-network
spec:
  deviceRef:
    name: cat9300-4
  managedFamilies:
    - dhcp
    - vlan
  driftPolicy: report
  writeStartup: true
  source:
    inline:
      vlan:
        vlans:
          - id: 300
            name: APP_HOSTING
      dhcp:
        pools:
          - name: app-hosting
            network: 10.30.0.0
            mask: 255.255.255.0
            default_router: 10.30.0.1
```

```bash
$ kubectl get iosxecfg
NAME                 DEVICE      PHASE    DRIFT   AGE
cat9300-4-network    cat9300-4   InSync   none    17m
```

Full status when in sync:

```bash
$ kubectl describe iosxeconfig cat9300-4-network
...
Status:
  Conditions:
    Last Transition Time:  2026-05-30T10:00:42Z
    Message:               all managed families in sync
    Reason:                InSync
    Status:                True
    Type:                  Ready
  Family Statuses:
    - Family:   dhcp
      Phase:    InSync
    - Family:   vlan
      Phase:    InSync
  Phase:        InSync
  Revision Ref:
    Name:  cat9300-4-network-v4
Events:
  Type    Reason   Age   Message
  ----    ------   ----  -------
  Normal  Applied  17m   families [dhcp vlan] applied in 1.2s, 0 drift
```

When drift is detected with `driftPolicy: report`:

```bash
$ kubectl get iosxecfg
NAME                 DEVICE      PHASE    DRIFT     AGE
cat9300-4-network    cat9300-4   Drifted  [vlan]    23m

$ kubectl describe iosxeconfig cat9300-4-network
...
Status:
  Family Statuses:
    - Family:  dhcp
      Phase:   InSync
    - Family:  vlan
      Phase:   Drifted
      Drift Summary: |
        observed vlan 300 name: "changed-externally"
        desired  vlan 300 name: "APP_HOSTING"
  Phase:  Drifted
Events:
  Type     Reason   Age  Message
  ----     ------   ---  -------
  Warning  Drifted  2m   family vlan: 1 leaf divergence detected (driftPolicy=report, no patch sent)
```

`IOSXEConfigApplyLog` records each apply attempt for audit:

```bash
$ kubectl get iosxelog -l config.cisco.vk/config=cat9300-4-network
NAME                         DEVICE      FAMILIES   RESULT    AGE
cat9300-4-network-20260530   cat9300-4   dhcp,vlan   Applied   17m

$ kubectl describe iosxeconfigapplylog cat9300-4-network-20260530
...
Spec:
  Config Ref:  cat9300-4-network
  Device Ref:  cat9300-4
  Families:    [dhcp, vlan]
Status:
  Applied At:  2026-05-30T10:00:42Z
  Duration:    1.2s
  Op Count:    3
  Result:      Applied
  Revision Ref:
    Name:  cat9300-4-network-v4
```

### NXOSConfig

`NXOSConfig` is the per-device declarative configuration CRD for NX-OS. It uses
the common config runtime, fetches observed state through NX-API, applies
managed families, and verifies the post-apply state before reporting `InSync`.
The first supported families are `system`, `feature`, `feature_set`, `vlan`,
and `interface_ethernet`.
The strict imported source is a flattened per-device canonical family map. A
full `nxos:` envelope is accepted only for native CVK-authored compatibility
sources that omit `modelSource`; it must not be labelled `resolved: true`.
Unsupported fields inside implemented families fail closed at writer diff time.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: NXOSConfig
metadata:
  name: nexus9300v-network
spec:
  deviceRef:
    name: nexus9300v-01
  managedFamilies:
    - system
    - vlan
    - interface_ethernet
  driftPolicy: report
  modelSource:
    format: netascode-nxos
    modelVersion: 0.3.0
    schemaDigest: sha256:5d5482679fb28e751d34cdc49342f8434914a7714966ba8244923b95d678698d
    resolved: true
    exporter: example-customer-exporter@0123456789abcdef0123456789abcdef01234567
    sourceRevision: 0123456789abcdef0123456789abcdef01234567
  source:
    inline:
      system:
        hostname: nexus9300v-01
      vlan:
        vlans:
          - id: 3903
            name: CVK_LAB
      interfaces:
        ethernets:
          - id: 1/1
            description: CVK uplink
            shutdown: false
            mtu: 9216
```

```bash
$ kubectl get nxoscfg
NAME                  DEVICE          PHASE    DRIFT    AGE
nexus9300v-network    nexus9300v-01   InSync   report   2m
```

### IOSXEConfigBundle, Revision, and ApplyLog

`IOSXEConfigBundle` fans one `IOSXEConfig` template out across selected
devices. `IOSXEConfigRevision` records resolved-intent history for rollback and
audit. `IOSXEConfigApplyLog` records apply attempts, family outcomes, and diff
metadata without making the main status object unbounded.

Use the generated family reference when building configuration payloads:
[Family Reference](reference/families/README.md).

## Diagnostics and Telemetry

!!! warning "Beta"
    `IOSXEDiagnostic` and `IOSXETelemetry` are **Beta** (`v1alpha1`).
    Diagnostic command output and telemetry subscription schemas may
    change between releases.

`IOSXEDiagnostic` runs read-only IOS-XE commands. It can run once, on a
schedule, or inside a maintenance window. Output can stay inline or spill to
ConfigMaps for larger captures.

`IOSXETelemetry` declares gNMI Subscribe streams and maps notifications into
OpenTelemetry metrics and logs. Use it for streaming MDT from a device through
the per-device VK. See [Telemetry](telemetry.md) and
[Telemetry Cardinality](telemetry-cardinality.md).

## Operation CRDs

!!! warning "Beta"
    All operation CRDs are **Beta** (`v1alpha1`). `DeviceOperation` is the
    most mature surface. `IOSXEOperationalAction` and `IOSXESoftwareUpgrade`
    require explicit runtime gates and carry higher operational risk.
    See [gNOI and Software Lifecycle](gnoi-software-lifecycle.md) for
    prerequisites and safety guidance.

Operation CRDs are separated by trust level. `DeviceOperation` and
`IOSXEDiagnostic` are read-only. `IOSXEOperationalAction` and
`IOSXESoftwareUpgrade` require explicit runtime enablement and should receive
separate RBAC grants.

| Trust level | CRDs | Notes |
|---|---|---|
| Read-only | `DeviceOperation`, `IOSXEDiagnostic` | Safe for diagnostics and lower-trust automation when namespace RBAC is scoped appropriately. |
| Upgrade | `IOSXESoftwareUpgrade` | Requires `gnoi.enableSoftwareUpgrade` or `CISCO_VK_ENABLE_IOSXE_SOFTWARE_UPGRADE`. |
| Break-glass/write-class | `IOSXEOperationalAction` | Requires `gnoi.enableWriteClass` or `CISCO_VK_ENABLE_WRITE_CLASS_GNOI`. |

### DeviceOperation

`DeviceOperation` is the auditable asynchronous path for read-only operations.
Supported kinds are `ShowCommand`, `ConfigDiff`, `PacketCapture`, `GNOIPing`,
`GNOITraceroute`, `GNOITime`, `GNOIFileGet`, `GNOIFileStat`, `GNOICertGet`,
`GNOICanGenerateCSR`, `GNOIRebootStatus`, and `GNOIOSVerify`.

```yaml
apiVersion: ops.cisco.vk/v1alpha1
kind: DeviceOperation
metadata:
  name: cat9300-4-gnoi-time
spec:
  deviceRef:
    name: cat9300-4
  operation:
    kind: GNOITime
  ttlSecondsAfterFinished: 600
```

Use `GNOICertGet` to test TLS and authentication before provisioning.
`GNOIOSVerify` succeeds only after IOS-XE reports its gNXI state as
`Provisioned`; before that, the exact not-provisioned response is a safe,
read-only signal that authentication reached the OS service. System RPCs such
as `GNOITime` are not implemented on every platform.

### IOSXEOperationalAction

`IOSXEOperationalAction` is for write-class one-shot gNOI actions. It supports
`Reboot`, `CancelReboot`, `KillProcess`, `FilePut`, `FileRemove`, and
`FactoryReset`, plus `ProvisionCertificate` for the explicit secure-gNOI
bootstrap.

Every action requires `spec.confirm` to equal the target device name, the spec
is immutable after creation, and a `Running` action is not dispatched a second
time after controller restart. Actions and software upgrades share one
platform-neutral disruptive-mutation Lease for the target device; ambiguous
post-invocation outcomes are quarantined rather than overlapped.

`ProvisionCertificate` requires a `provisionCertificate` args block with the
configured certificate ID and the lowercase SHA-256 of the exact `tls.crt`
bytes followed by the exact `ca.crt` bytes. The worker rejects a stale intent
before device access. It is gated, create-only, and separate from the read-only
`GNOIOSVerify` operation. See the
[canonical provisioning workflow](gnoi-software-lifecycle.md#provisioning-the-ios-xe-gnoi-os-service)
for its prerequisites and cleanup steps.

```yaml
apiVersion: ops.cisco.vk/v1alpha1
kind: IOSXEOperationalAction
metadata:
  name: cat9300-4-reload
spec:
  deviceRef:
    name: cat9300-4
  confirm: cat9300-4
  action:
    kind: Reboot
    reboot:
      method: COLD
      delaySeconds: 0
      message: "maintenance reload"
```

### IOSXESoftwareUpgrade

`IOSXESoftwareUpgrade` drives the gNOI software-upgrade lifecycle. Select
exactly one source intent:

- `url` with `sha256`, or `configMapRef`: CVK resolves and hashes the content,
  then streams its bytes with gNOI `OS.Install`.
- `preinstalled: {}`: activate one exact, activatable native inventory version
  without transferring or registering content.
- `deviceFile` with `path` and `sha256`: verify an IOS-XE-resident file through
  gNOI `File.Get`, register it with the IOS-XE RESTCONF install RPC, and then
  activate its exact inventory version.
- `localPath` with optional `localPathSHA256`: deprecated inventory-only form.
  It never registers the path; use `deviceFile` for that workflow.

Device-file registration is IOS-XE and RESTCONF only, with no CLI fallback.
Unsupported capabilities, ambiguous versions, and non-activatable inventory
states fail closed. `ISSU` is currently rejected because CVK cannot yet verify
that IOS-XE selected a non-disruptive path. `NoReboot` normally terminates as
`StagedForNextBoot` while the old version remains active; it does not claim a
completed upgrade. `PrepareOnly` never calls `OS.Activate`; after exact native
inventory and unchanged-running-version verification it terminates as
`Prepared` with an immutable `status.preparedReceipt`. The provider queue
blocks direct upgrades for the same device, while the rollout manager also
blocks competing campaigns for the same Device UID. A completed PrepareOnly
rollout may receive one append-only `spec.activationApproval` naming the exact
plan, every target receipt, approver and UTC claim window. The manager then
creates separate preinstalled activation leaves under fresh reservations; the
prepared leaves remain immutable. IOS-XE individual-supervisor upgrades install active then
standby and activate standby then active, with durable milestones and no
automatic rollback when a safe per-supervisor rollback sequence cannot be
proven.

```yaml
apiVersion: ops.cisco.vk/v1alpha1
kind: IOSXESoftwareUpgrade
metadata:
  name: cat9300-4-to-17-18
spec:
  deviceRef:
    name: cat9300-4
  targetVersion: 17.18.02
  strategy: Reload
  rollbackOnFailure: true
  imageSource:
    deviceFile:
      path: flash:cat9k_iosxe.17.18.02.SPA.bin
      sha256: 8f1b9e2d1d9b6d0e000000000000000000000000000000000000000000000000
  installTimeoutSeconds: 3600
  rebootTimeoutSeconds: 1800
```

Staging, activation, and rollback requests are recorded before their
device-mutating RPCs and are not replayed after an ambiguous result. This
at-most-once policy can require operator inspection when the controller cannot
determine whether IOS-XE received a recorded request.

`status.executionModel: AtMostOnceV1` identifies objects managed under this
safety contract. On controller upgrade, unmarked `Pending` and `Resolving`
objects are adopted; later unmarked phases fail closed with
`LegacyStateOutcomeUnknown`. Deprecated `resumePolicy`, `maxRetries`, and
`retryCount` fields remain on the wire for compatibility but are ignored by
the current reconciler; admission retains the old `Retry` and `3` defaults for
controller rollback compatibility.
`Cancelled` remains a recognized terminal phase for stored objects.
Unknown non-empty execution-model values remain storable for downgrade safety;
an older controller preserves that status, fences the device, and issues no
device RPC.
Any future controller that introduces a mutation-capable phase must also bump
the execution-model value so older controllers can fence the unfamiliar state.
For one release, the shared mutation guard lists both upgrade and operational
action CRDs before either controller claims a device Lease, deterministically
fencing legacy in-flight or recently invoked work even if its controller is
disabled. Scan/RBAC failures block mutation, and the fixed IOS-XE compatibility
window is independent of other drivers' Lease settings.

For the full operational model, see
[gNOI and Software Lifecycle](gnoi-software-lifecycle.md) and the
[Operations Runbook](operations.md).

### IOSXESoftwareRollout

`IOSXESoftwareRollout` coordinates a campaign across selected IOS-XE devices.
The manager freezes the plan, checks approval and policy, reserves device and
topology-domain capacity, and creates immutable per-device
`IOSXESoftwareUpgrade` leaves. Workers execute those leaves; the manager does
not open device sessions.

The controller is enabled only when managed topology and the software-upgrade
mutation gate are enabled and gNOI is not globally disabled. Managed topology
also requires leader election, the administrator policy ConfigMap and the
native admission/RBAC contract. This is a controlled-evaluation workflow:
drain, staged activation, recovery and rollback have additional qualification
limits. Installing the CRD alone does not authorize software mutation.

Use the [managed-topology setup](topology-enable.md#configure-and-enable)
and [software campaign workflow](topology-campaigns.md#topology-aware-ios-xe-software-campaigns)
for prerequisites, a complete manifest, plan approval and the documented
scope. Staged activation, network-evidence and recovery extensions are
introduced in `v2026.11.1`; upgrade October `v2026.10.0` installations with the
matching CRDs, admission policies, chart, manager and workers before using them.

## Safety and RBAC Notes

Keep the read and write surfaces distinct:

- Grant `DeviceOperation` and `IOSXEDiagnostic` to read-only automation.
- Grant `IOSXESoftwareUpgrade` only to upgrade operators.
- Grant `IOSXEOperationalAction` only to break-glass or tightly controlled
  maintenance namespaces.
- Keep `gnoi.enableWriteClass` and `gnoi.enableSoftwareUpgrade` disabled by
  default in Helm values until the device, RBAC, and maintenance workflow are
  ready.

For live debugging, start with:

```bash
kubectl get cvk,iosxecfg,devop,xeop,xeupgrade -A
kubectl describe cvk <device-name>
kubectl logs deploy/<device-name>-vk --tail=200
kubectl get events --sort-by=.lastTimestamp
```
