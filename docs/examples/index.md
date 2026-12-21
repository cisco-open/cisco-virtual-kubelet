# Choose a manifest

Already have a Ready CiscoDevice? Start with **Show the software version** to check
communication without changing the device. For a first installation, follow
[Getting started](../getting-started.md) through enrollment first.

| I want to… | Example | What changes |
| --- | --- | --- |
| [Show the software version](observe.md#show-the-software-version) | [DeviceOperation](manifests/show-version.yaml) | A single read-only command |
| [Configure an IOS XE loopback](ios-xe.md) | [IOSXEConfig](manifests/interface-loopback.yaml) | The device's running configuration |
| [Name an IOS XE VLAN](ios-xe.md#name-a-vlan) | [VLAN 110](manifests/vlan.yaml) | The VLAN database on a switch |
| [Add an NTP server](ios-xe.md#add-an-ntp-server) | [NTP](manifests/ntp.yaml) | Time synchronisation settings |
| [Configure a Nexus VLAN](nx-os.md) | [NXOSConfig](manifests/nxos-vlan.yaml) | A VLAN through NX-API REST |
| [Collect interface counters](observe.md#collect-interface-counters) | [IOSXETelemetry](manifests/interface-counters.yaml) | A streaming subscription |
| [Run an app from flash](apps.md) | [IOS XE Pod](manifests/xe-hello.yaml) | A local app-hosting installation |
| [Host a package on a Catalyst AP](apps.md#catalyst-ap-alpha) | [CiscoDevice](manifests/ap-device.yaml) and [Pod](manifests/ap-hello.yaml) | A new AP worker and one IOx slot |

For the next step, try an [HTTPS package](../image-distribution.md#try-an-https-package),
[site-based scheduling](../topology-scheduling.md#try-one-site) or
[worker metrics](../worker-metrics-discovery.md#opentelemetry-collector).

## Before you apply anything

1. Check the context with `kubectl config current-context` and list targets with
   `kubectl get ciscodevices -A`. The examples use `default`. Change the
   namespace in the file and commands together.
2. Save **one** example, replace the device name, and choose unused identifiers
   on a lab device. Never apply the entire directory. Each file describes an
   independent task.
3. Run `kubectl apply --dry-run=server -f FILE.yaml`. This checks admission
   against installed APIs. It cannot confirm device support, available capacity
   or connectivity. Review the walkthrough before applying live.

For other tasks, open a family in the [IOS XE reference](../reference/families/README.md)
for a complete manifest. For controller-managed networks start with
[Catalyst SD-WAN](../controllers/sdwan.md) or
[Nexus Dashboard](../controllers/nexus-dashboard.md). Before changing device
software, follow the [upgrade runbook](../gnoi-iosxe-upgrade-runbook.md).
