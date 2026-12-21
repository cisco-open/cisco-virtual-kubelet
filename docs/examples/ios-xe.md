# Configure IOS XE with a manifest

This lab creates `Loopback701` with a /32 address. It uses native CVK intent,
so you can start with one file. Network as Code is [Beta](../status.md).

## Check your target

Use [Getting started](../getting-started.md) to create a credential Secret and
an XE CiscoDevice. For this example the worker needs RESTCONF read and write
access. You can skip the application Pod. Check the operational device and
look for configuration already managed by another object.

```bash
kubectl -n default get ciscodevice cat9000-1
kubectl -n default get iosxeconfigs
kubectl get node cat9000-1
```

On the device, check `show running-config interface Loopback701` and
`show ip interface brief`. Choose another number or address if either is in
use. Save the original configuration before changing anything. Confirm an
unused loopback will not be redistributed by your routing policy.

## Read the manifest

[Download interface-loopback.yaml](manifests/interface-loopback.yaml)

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

- `metadata.name` identifies the configuration in Kubernetes. `deviceRef.name`
  selects a CiscoDevice in the same namespace.
- `managedFamilies` declares what this object owns. Use the same key under
  `source.inline`. Here `interface_loopback` contains a list called `interfaces`.
  Quote the loopback number because the key is a string.
- `driftPolicy: report` reports later changes. **The initial apply writes to
  the device.** `writeStartup: false` skips the startup save. A later manual
  save could still persist the change.

## Preview and apply

From a matching source checkout with Go installed, preview the operations for an
**empty** device. Run these commands from the repository root with your edited
file in that directory. The offline preview makes no network calls to the device.

```bash
go run ./tools/cisco-vk-config-lint --offline --device-name cat9000-1 interface-loopback.yaml
kubectl apply --dry-run=server -f interface-loopback.yaml
```

Look for a Loopback operation with the intended interface, address and mask.
A preview against empty state cannot detect a conflict on the device. Stop if
the target, fields or scope differ from what you meant to change.

When you are ready for a live write, run the following. Stop the watch with
Ctrl+C once the phase settles.

```bash
kubectl apply -f interface-loopback.yaml
kubectl -n default get iosxeconfig lab-interface-loopback -w
kubectl -n default get iosxeconfig lab-interface-loopback -o yaml
```

Look for `status.phase: InSync` and an `observedGeneration` matching
`metadata.generation`. Confirm `show running-config interface Loopback701`
on IOS XE shows `description cvk-lab` and the expected host address. If it
doesn't, inspect `kubectl -n default describe iosxeconfig lab-interface-loopback`
and the worker events before trying again. Check family spelling, credentials,
certificate trust and firmware support first.

## Undo the lab change

For a loopback created only for this lab, delete its intent and confirm the
object is gone. Check the running configuration again. Deleting a resource
does not guarantee restoration of prior device settings.

```bash
kubectl -n default delete iosxeconfig lab-interface-loopback
```

If the lab-only interface remains, verify that it has no users and remove it
with `no interface Loopback701` in IOS XE configuration mode. Never remove an
interface that existed before this test. For a previously managed resource,
restore the saved intent and verify the device before retiring ownership.
See [drift, revisions and recovery](../netascode-config.md).

## Name a VLAN

On an IOS XE switch, run `show vlan brief` first. Choose a free VLAN outside
the management, native and app-hosting VLANs. This file names a VLAN without
assigning a port.

[Download vlan.yaml](manifests/vlan.yaml)

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-vlan
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - vlan
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      vlan:
        vlans:
          - id: 110
            name: LAB-USERS
```

```bash
kubectl apply --dry-run=server -f vlan.yaml
kubectl apply -f vlan.yaml
kubectl -n default get iosxeconfig lab-vlan -w
```

Verify `show vlan id 110` shows `LAB-USERS`. To retire the lab, delete the
configuration with `kubectl delete -f vlan.yaml` and check the VLAN database.
Remove only the lab VLAN if it remains and no ports or services use it.

## Add an NTP server

Replace the example address with an approved reachable time source. Check the
current associations first. Avoid changing time sources during a certificate
rollover or software upgrade.

[Download ntp.yaml](manifests/ntp.yaml)

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ntp
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ntp
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ntp:
        servers:
          - name: 192.0.2.1
```

```bash
kubectl apply --dry-run=server -f ntp.yaml
kubectl apply -f ntp.yaml
kubectl -n default get iosxeconfig lab-ntp -w
```

Check `show ntp associations` and `show ntp status`. Configuration can reach
`InSync` before the device synchronizes. For cleanup, delete the resource
with `kubectl delete -f ntp.yaml` and verify the original associations.
Restore the original server list if needed.

Continue with the [family reference](../reference/families/README.md) for
other complete examples, supported leaves and dependencies.
