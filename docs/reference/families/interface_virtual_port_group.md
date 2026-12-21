# interface_virtual_port_group

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `id`
- netascode inner key: `interfaces`
- Depends on: [vrf](vrf.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/interface/virtual_port_group/](https://netascode.cisco.com/docs/data_models/iosxe/interface/virtual_port_group/)

## Example manifest

Address a VirtualPortGroup for hosted applications. Check that the subnet does not overlap another interface.

Save this as `interface-virtual-port-group.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-interface-virtual-port-group
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - interface_virtual_port_group
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      interface_virtual_port_group:
        interfaces:
          - id: "0"
            description: app-hosting
            ipv4_address: "192.168.1.1"
            ipv4_address_mask: "255.255.255.0"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f interface-virtual-port-group.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/interface/VirtualPortGroup`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `ipv4_address`
- `ipv4_address_mask`
- `shutdown`
- `ip_helper_address`
