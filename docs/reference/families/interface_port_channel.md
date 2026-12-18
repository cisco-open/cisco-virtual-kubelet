# interface_port_channel

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `interfaces`
- Depends on: [vrf](vrf.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/interface/port_channel/](https://netascode.cisco.com/docs/data_models/iosxe/interface/port_channel/)

## Example manifest

Label a port channel. Confirm the bundle ID and member configuration with the switch operator.

Save this as `interface-port-channel.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-interface-port-channel
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - interface_port_channel
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      interface_port_channel:
        interfaces:
          - name: "1"
            description: bond0
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f interface-port-channel.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/interface/Port-channel`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `ipv4_address`
- `ipv4_address_mask`
- `vrf`
- `shutdown`
- `mtu`
- `switchport`
