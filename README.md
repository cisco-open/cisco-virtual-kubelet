# Cisco Virtual Kubelet Provider

[![Go Version](https://img.shields.io/badge/Go-1.26.12%2B-blue.svg)](https://go.dev/)
[![Project code license](https://img.shields.io/badge/Project%20code-Apache%202.0-blue.svg)](LICENSE)

A [Virtual Kubelet](https://github.com/virtual-kubelet/virtual-kubelet) provider that enables [Kubernetes](https://kubernetes.io/docs/home/) to schedule container workloads on **Cisco Catalyst** series switches and other **IOS-XE devices** — with Beta support for Cisco Nexus (NX-OS) switches — that offer [App-Hosting](https://developer.cisco.com/docs/app-hosting/) capabilities.

## Overview

**January release candidate · v2027.1.0** — Safer IOS-XE application updates
and authenticated worker metrics. Before upgrading, read the
[January migration notes](docs/releases/v2027.1.0.md#upgrade-from-december).
Until the [release and its assets](https://github.com/cisco-open/cisco-virtual-kubelet/releases)
are public, use the signed [December release](docs/releases/v2026.12.0.md).
The rejected November `v2026.11.0` artifacts remain unsuitable for installation.
See the [release records](docs/releases/index.md).

This provider allows Kubernetes pods to be deployed as containers directly on Cisco devices, enabling edge computing scenarios where compute workloads run on network infrastructure. The provider communicates with Cisco devices over their native management APIs — RESTCONF on IOS-XE, NX-API (CLI and REST/DME) on NX-OS, and CAF over HTTPS for AP app hosting — to manage the full container and device lifecycle.

### Key Features

| Feature | Status | Description |
| ------- | ------ | ----------- |
| **Native Kubernetes Integration** | GA | Deploy containers to Cisco devices using standard `kubectl` commands |
| **Driver-Based Architecture** | GA | Extensible driver pattern supporting IOS-XE devices, with Beta support for NX-OS |
| **Full App-Hosting Lifecycle** | GA | Create, monitor, and delete containers via RESTCONF (IOS-XE) or NX-API CLI (NX-OS) |
| **Network as Code** | Beta | Declare device settings with [IOSXEConfig](docs/examples/ios-xe.md) or [NXOSConfig](docs/examples/nx-os.md), then monitor drift and verify changes |
| **Health Monitoring**| GA | Continuous node health checks, kubelet metrics (`/stats/summary`, `/metrics/resource`), and device annotations |
| **Resource Management** | GA | CPU, memory, and storage allocation per container |
| **Flexible Networking** | GA | DHCP via Virtual Port Groups or AppGigabitEthernet; automatic IP discovery from device operational data |
| **NX-OS Support** | Beta | App-hosting lifecycle over NX-API CLI and declarative `NXOSConfig` over NX-API REST/DME; covers the `system`, `feature`, `feature_set`, `vlan`, and `interface_ethernet` families |
| **Catalyst AP app hosting** | Alpha / opt-in | Install and manage prebuilt IOx packages over CAF. Standalone/compatibility workers advertise at most two single-container Pods. Physical qualification is pending. |
| **Software Lifecycle** | Beta | Stream verified images with gNOI or register IOS-XE device files through RESTCONF, then activate and verify through the `IOSXESoftwareUpgrade` CRD |
| **Device Operations** | Beta | Run auditable `show` commands and read-only gNOI probes from Kubernetes via `DeviceOperation` CRD |
| **Secure IOS-XE gNOI** | Beta | Verified TLS, IOS-XE secure-password metadata, and opt-in CSR-based OS-service certificate provisioning |
| **IOS-XE Telemetry**| Beta | Declare MDT-over-gNMI subscriptions and emit OpenTelemetry metrics, logs, and state-transition traces |
| **Topology Observability** | Beta | Emit CDP/OSPF topology and hosted-app traces to any OTLP-compatible backend |
| **Managed Topology and Fleet Rollouts** | Opt-in | **This is disabled by default**. Project protected inventory labels for native kube-scheduler affinity/spread and admit bounded IOS-XE campaigns across failure domains |
| **Network Controller Extension API**| Alpha | Generic `NetworkController` and `NetworkControllerConfig` contracts with two controller adapters: Catalyst SD-WAN Manager (fixture-qualified, not full NetAsCode parity) and Nexus Dashboard (health, inventory and opt-in `CiscoDevice` adoption; no ND configuration management) |
| **Topology-Aware Image Distribution** | Preview | Freeze each target's image URL, digest and Secret identity from topology-scoped sources in an approved `IOSXESoftwareRollout` plan |
| **PDB-Aware Workload Drain** | Dev Preview | Kubernetes Eviction for the documented eligible workload subset before a device upgrade; not general-purpose evacuation or a zero-downtime guarantee |

### Supported Devices

- **Cisco Catalyst 8000V virtual routers**
- **Cisco Catalyst 9000 switches**
- **Cisco Nexus switches (NX-OS)** *(Beta)*
- **Cisco Catalyst APs with IOx CAF** *(opt-in Alpha, model and firmware qualification pending)*

See [Production Readiness](docs/production-readiness.md) for the current NX-OS runtime-parity scope and hardening roadmap.
See [Managed Topology and Rollouts](docs/topology-awareness.md) before enabling
the Kubernetes 1.35+ manager-owned Node and IOS-XE campaign trust boundary.
November `v2026.11.1` extended that foundation with staged IOS-XE
activation, accepted network evidence, diagnostic graphs, bounded drain/recovery
hardening, managed public-CA trust and the Alpha SD-WAN/Nexus Dashboard adapters.
See [PR #197 scope and future work](docs/topology-merge-scope.md) for the tested
topology cohort, opt-in safeguards and remaining qualification. These additions
are not part of the historical October feature table below.
December retains those capabilities and their existing qualification limits.
See the [December release notes](docs/releases/v2026.12.0.md) for AP app hosting, security
updates and release reliability, and the
[November release notes](docs/releases/v2026.11.1.md) for the feature introductions
and migration from October.

<details>
<summary><strong>October 2026 release overview (historical)</strong></summary>

Compared with the published September release, October adds secure gNOI
OS-service provisioning and topology-aware software campaigns alongside
native workload placement:

| Operator task | October capability | Boundary |
| --- | --- | --- |
| Place app-hosted Pods | Protected Node labels with Kubernetes affinity and topology spread | The native scheduler places Pods; it does not assess network forwarding safety |
| Upgrade or downgrade IOS-XE devices | Approved `IOSXESoftwareRollout` plans, canaries, domain budgets, pause/cancel and recovery | Combined transfer/activation/verification; no independently approved durable staging |
| Select an image endpoint | Topology-scoped source selection frozen per target | Endpoint selection, not a persistent distributed cache |
| Prepare secure gNOI | Verified TLS, secure-password metadata and opt-in CSR-based certificate provisioning | Isolated gNOI trust; read-only Verify does not install certificates |
| Relocate eligible workloads | Opt-in PDB-aware Eviction and device-clean evidence | Development preview with outstanding qualification; unsupported placement/packages block |
| Separate permissions | Shared app-hosting and network-management ServiceAccounts with RO/RW role options | Managed mode only; native admission and exact worker binding remain required |

> **NOTE**
>
> An operator can declare sites and failure domains, place apps using native
> scheduling constraints, and limit a software campaign's disruption per declared
> domain while selecting a site-specific image server. CVK does not infer
> redundant paths, available link headroom or critical-service availability from
> those labels. Validate those conditions operationally. Kubernetes 1.35+ is the
> managed-mode floor; optional 1.37 TAS conformance is experimental, not a
> requirement or proof of the complete physical group lifecycle.

Read the [topology guide](docs/topology-awareness.md) and
[gNOI upgrade/downgrade runbook](docs/gnoi-iosxe-upgrade-runbook.md) before opting
in. The [October readiness ledger](docs/releases/v2026.10.0-readiness.md)
preserves the checks and publication gates recorded during that release's
preparation; it does not establish January candidate readiness.

</details>

## Architecture

```
┌────────────────────────────────────────────────────────────────┐
│                     Kubernetes Cluster                         │
│  ┌──────────────────────────────────────────────────────────┐  │
│  │                   Kubernetes API Server                  │  │
│  └──────────────────────────────────────────────────────────┘  │
│                              │                                 │
│              ┌───────────────┼───────────────┐                 │
│              ▼               ▼               ▼                 │
│  ┌─────────────────┐ ┌─────────────────┐ ┌─────────────────┐   │
│  │  VK Provider    │ │  VK Provider    │ │  VK Provider    │   │
│  │  (Device 1)     │ │  (Device 2)     │ │  (Device N)     │   │
│  └────────┬────────┘ └────────┬────────┘ └────────┬────────┘   │
└───────────┼───────────────────┼───────────────────┼────────────┘
            │ RESTCONF          │ RESTCONF          │ RESTCONF
            ▼                   ▼                   ▼
    ┌───────────────┐   ┌───────────────┐   ┌───────────────┐
    │  Cisco IOS-XE │   │  Cisco IOS-XE │   │  Cisco IOS-XE │
    │  ┌─────────┐  │   │  ┌─────────┐  │   │  ┌─────────┐  │
    │  │Container│  │   │  │Container│  │   │  │Container│  │
    │  └─────────┘  │   │  └─────────┘  │   │  └─────────┘  │
    └───────────────┘   └───────────────┘   └───────────────┘
```

## Quick Start

Explore the [Getting Started](https://cisco-open.github.io/cisco-virtual-kubelet/docs/getting-started/) documentation for the full installation details.

**Start with a manifest.** [Browse the examples](docs/examples/index.md) or
[run a read-only command](docs/examples/observe.md). The
[December release](docs/releases/v2026.12.0.md) introduced opt-in
[Catalyst AP hosting](docs/configuration-ap.md) (Alpha) over CAF HTTPS.
Use its [AP enrollment](docs/examples/manifests/ap-device.yaml) and
[one-container Pod](docs/examples/manifests/ap-hello.yaml) together.
The IOS XE steps below target a Catalyst 9000.

**Prerequisites**

- A Kubernetes cluster
- Helm 3.21+ or 4.2+
- Cisco IOS-XE device with:
  - IOx enabled (`iox` configuration)
  - RESTCONF enabled
  - App-hosting support
  - Container image (tar file) on device flash

### Controller Deployment

The controller is deployed on a Kubernetes cluster and watches `CiscoDevice` Custom Resources (CRs). It automatically creates a Virtual Kubelet (VK) pod per device. Use the Helm chart installation.

#### Step 1: Install the published chart (Recommended)

The examples target January `v2027.1.0`. Run them only after that version and
its artifacts appear on the public
[Releases page](https://github.com/cisco-open/cisco-virtual-kubelet/releases).
Until then, use the published December `2026.12.0` chart and its matching
documentation. Keep the selected chart, CRDs and runtime image together.

The chart and its container image are published to GitHub Container Registry with every release — no clone or custom build required:

```bash
helm install cvk oci://ghcr.io/cisco-open/charts/cisco-virtual-kubelet \
  --version 2027.1.0 \
  --namespace cvk-system --create-namespace
```

**NOTE:** This deploys the signed `ghcr.io/cisco-open/cisco-virtual-kubelet` image by default — no `--set image.*` needed. The chart `--version` matches the release's SemVer-compatible CalVer without the leading `v` (for example, `v2027.1.0` → `2027.1.0`); see [Releases](https://github.com/cisco-open/cisco-virtual-kubelet/releases) for the current version.

**Optionally:** Verify the chart signature before installing.

```bash
cosign verify ghcr.io/cisco-open/charts/cisco-virtual-kubelet:2027.1.0 \
  --certificate-identity-regexp "https://github.com/cisco-open/cisco-virtual-kubelet/.github/workflows/release.yml@refs/tags/v.*" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

<details>
<summary><strong>Upgrade From Earlier Releases</strong></summary>

Helm does not upgrade files under `crds/`. Pull the new chart and apply its
CRDs **before** `helm upgrade`. January adds `CiscoDevice.spec.appArtifacts`. Prepare
[worker TLS and scraper access](docs/worker-endpoint-access.md#upgrade-and-verification)
before rolling the workers. December added `AP` to
the allowed values of `CiscoDevice.spec.driver`. Apply the updated CRD and
upgrade the controller before enrolling an AP.
For installations upgrading from October, November refreshed 18 existing CRD
manifests, with substantive schema changes in four and no new kinds; apply the
complete selected chart's CRDs. Back up the live definitions and custom resources,
preserve reviewed Helm values, and review the server-side diff before the
explicit ownership handoff from Helm:

```bash
helm pull oci://ghcr.io/cisco-open/charts/cisco-virtual-kubelet \
  --version 2027.1.0 --untar
kubectl get customresourcedefinitions.apiextensions.k8s.io -o yaml \
  > cvk-crds-before-upgrade.yaml
kubectl diff --server-side --force-conflicts \
  --field-manager=cvk-crd-upgrade -f cisco-virtual-kubelet/crds/
kubectl apply --server-side --force-conflicts \
  --field-manager=cvk-crd-upgrade -f cisco-virtual-kubelet/crds/
kubectl wait --for=condition=Established --timeout=60s \
  -f cisco-virtual-kubelet/crds/
helm upgrade cvk oci://ghcr.io/cisco-open/charts/cisco-virtual-kubelet \
  --version 2027.1.0 --namespace cvk-system
```

`kubectl diff` returns status 1 when differences exist. The force flag applies
only to the exact reviewed CVK CRD files; see the operations runbook before
using it in production.

See [installation maintenance](docs/installation-maintenance.md#upgrade-the-crds-and-chart).
When migrating an older installation whose controller CRDs are absent, CVK
preserves existing device reconcilers but leaves the Alpha controller scaffold
disabled until the CRDs are applied and the manager Deployment is restarted.

</details>

<details>
<summary><strong>(Optional) Install kubectl Plugin</strong></summary>

The client-side `kubectl-ciscovk` plugin is not required to run the controller.
It adds read-only, ad-hoc IOS-XE commands and manager-accepted topology graph
diagnostics for operators. The topology output is observational and cannot
grant rollout authority. Optional administrator-declared peer mappings and
links come from a separate `graph.json` key in the admission-protected
topology-policy ConfigMap and are included in output provenance, not campaign
approval hashes. The plugin is available from the public Krew index,
so install and upgrade it without building from source:

```bash
kubectl krew update
kubectl krew install cisco-vk
kubectl cisco-vk version

# Later releases
kubectl krew upgrade cisco-vk
```

Historical note: `v2026.08.0` predates the plugin assets, and `v2026.8.1` was
the first plugin-bearing release. See the
[CLI & Plugin Reference](docs/cisco-vk-cli.md) for Krew, signed-archive, and
source-build installation paths.

</details>

<details>
<summary><strong>(Optional) Build and Push Custom Image</strong></summary>

```bash
# Build
docker build -t <your-registry>/cisco-vk:latest .

# Push
docker push <your-registry>/cisco-vk:latest
```

#### Install From Source with Custom Image

For development, or to run your own build instead of the published image, install the chart from the source tree and point it at your registry:

```bash
# Install CRDs and the controller into the cvk-system namespace
helm install cvk ./charts/cisco-virtual-kubelet \
  --namespace cvk-system --create-namespace \
  --set image.repository=<your-registry>/cisco-vk \
  --set image.tag=latest
```

Both the controller pod and the VK pods it spawns use the same image by default. To use different images:

```bash
helm install cvk ./charts/cisco-virtual-kubelet \
  --namespace cvk-system --create-namespace \
  --set controllerImage.repository=<your-registry>/cisco-vk-controller \
  --set controllerImage.tag=latest \
  --set vkImage.repository=<your-registry>/cisco-vk \
  --set vkImage.tag=latest
```

</details>

#### Step 2: Create Device Credentials

Create a protected file outside the repository containing only the device
password, without a trailing newline. Replace the path below.

```bash
kubectl -n default create secret generic cat9000-1-creds \
  --from-file=password=/secure/path/device-password
```

#### Step 3: Create CiscoDevice CR

Save this as `ciscodevice.yaml` and adjust the address, username, trunk and
DHCP VLAN for your [Catalyst 9000](docs/configuration-cat9000.md).
The certificate must match the address and chain to a trusted CA. For private
CAs see [TLS setup](docs/security-tls.md). Catalyst 8000V uses a
[VirtualPortGroup](docs/configuration-cat8000v.md) instead.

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
    name: cat9000-1-creds
  tls:
    enabled: true
    insecureSkipVerify: false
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

```bash
kubectl apply --dry-run=server -f ciscodevice.yaml
kubectl apply -f ciscodevice.yaml
kubectl -n default get ciscodevice cat9000-1
kubectl get nodes -w
```

Stop the watch when `cat9000-1` is Ready.

The controller creates a VK Deployment and a matching Kubernetes virtual node.
Pods scheduled to that node are deployed to the device via App-Hosting. The
minimal example above leaves gNOI in backward-compatible `auto` mode; before
using a gNOI operation, configure
[explicit verified gNOI TLS](docs/gnoi-software-lifecycle.md#secure-ios-xe-gnxi).
For IOS-XE image changes, follow the complete
[gNOI upgrade and downgrade runbook](docs/gnoi-iosxe-upgrade-runbook.md).

#### Step 4: Run an application

Verify your compatible signed package is on the device. Edit the Node name and
path in [xe-hello.yaml](docs/examples/manifests/xe-hello.yaml), then run the
following from the repository root.

```bash
kubectl apply --dry-run=server -f docs/examples/manifests/xe-hello.yaml
kubectl apply -f docs/examples/manifests/xe-hello.yaml
kubectl -n default get pod hello-app -o wide
```

Confirm the app is `RUNNING` with `show app-hosting list` and test its service
from the guest network. See [verification and cleanup](docs/examples/apps.md).

#### Configure IOS XE (Beta)

This independent example uses the same CiscoDevice and needs no application Pod.
Save [interface-loopback.yaml](docs/examples/manifests/interface-loopback.yaml).
Check the interface number, address and routing policy on an isolated lab device.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-interface-loopback
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - interface_loopback
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      interface_loopback:
        interfaces:
          - name: "701"
            description: cvk-lab
            ipv4_address: "192.0.2.71"
            ipv4_address_mask: "255.255.255.255"
```

```bash
kubectl apply --dry-run=server -f interface-loopback.yaml
```

The dry run checks admission. A live apply writes running configuration even
with `driftPolicy: report`. Follow the [IOS XE walkthrough](docs/examples/ios-xe.md)
to preview the operations, apply the file, check `InSync` and clean up.
The [family reference](docs/reference/families/README.md) includes complete
manifests for the other supported settings.

## Documentation

- [Getting Started](https://cisco-open.github.io/cisco-virtual-kubelet/docs/getting-started/) — Installation, first device, and first pod
- [Architecture](https://cisco-open.github.io/cisco-virtual-kubelet/docs/ARCHITECTURE/) — Technical architecture and component deep-dive
- [Configuration Reference](https://cisco-open.github.io/cisco-virtual-kubelet/docs/CONFIGURATION/) — `CiscoDevice` spec options and device setup
- [CRD Reference](https://cisco-open.github.io/cisco-virtual-kubelet/docs/crds/) — All custom resource definitions
- [Security](https://cisco-open.github.io/cisco-virtual-kubelet/docs/security/) — TLS, RBAC, and credential management
- [Troubleshooting](https://cisco-open.github.io/cisco-virtual-kubelet/docs/troubleshooting/) — Common issues and debug techniques

## Development

For local development and testing, the VK provider can be run directly against a cluster without deploying it to Kubernetes.

### Prerequisites

- [Go](https://go.dev/doc/devel/release) 1.26.12+ on the 1.26 line, or 1.27.5+
  on the 1.27 line

### Build and run locally

```bash
make build

cisco-vk run \
  --config dev/deviceConfig.yaml \
  --kubeconfig ~/.kube/config \
  --nodename my-test-node
```

The device config file follows the same schema as the `CiscoDevice` CR `spec`. See [examples](examples/configs/device-configs.yaml) for interface/networking options.

**Runtime flags:**

| Flag | Env Var | Default | Description |
|------|---------|---------|-------------|
| `--nodename` | `VKUBELET_NODE_NAME` | `cisco-vk-<device-address>` | Kubernetes virtual node name; falls back to `cisco-virtual-kubelet` without an address |
| `--config` / `-c` | — | `/etc/virtual-kubelet/config.yaml` | Path to device config YAML |
| `--kubeconfig` | `KUBECONFIG` | in-cluster | Path to kubeconfig file |
| `--log-level` | `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |

See [CLI Reference](docs/cisco-vk-cli.md) for the full flag and environment variable reference.

### Regenerate RBAC and CRDs

```bash
# Regenerates CRDs → config/crd, RBAC → chart templates, syncs CRDs into chart
make generate
```

## Contact and Community

[![Slack](https://img.shields.io/badge/Slack-Join%20Us-4A154B?logo=slack&logoColor=white)](https://cloud-native.slack.com/archives/C0AN1AGDFRS)

Contributions are always welcome — report bugs, improve docs, or submit code via [GitHub Issues](https://github.com/cisco-open/cisco-virtual-kubelet/issues). Read the [Contributing Guide](CONTRIBUTING.md) for details on our code of conduct and the process for submitting pull requests.

## License

Cisco-authored project code is licensed under the [Apache License 2.0](LICENSE).
Third-party code, generated material, fonts, and documentation tooling retain
their applicable upstream terms; the release artifacts and documentation sites
carry generated license and notice bundles.

## Support

- **GitHub Issues:** For bug reports and feature requests
- **Cisco DevNet:** [developer.cisco.com](https://developer.cisco.com)

## Acknowledgments

- [Virtual Kubelet](https://github.com/virtual-kubelet/virtual-kubelet) project
- Cisco IOS-XE and IOx teams
