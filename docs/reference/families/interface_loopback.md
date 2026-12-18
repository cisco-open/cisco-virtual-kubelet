# interface_loopback

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `interfaces`
- Depends on: [vrf](vrf.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/interface/loopback/](https://netascode.cisco.com/docs/data_models/iosxe/interface/loopback/)

## Example manifest

Create a numbered loopback with a host address. Choose an unused number and IP address on your lab device.

Save this as `interface-loopback.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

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

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f interface-loopback.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/interface/Loopback`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `ipv4_address`
- `ipv4_address_mask`
- `vrf`
- `shutdown`
