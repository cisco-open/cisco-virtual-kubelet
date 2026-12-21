# vlan

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `id`
- netascode inner key: `vlans`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/vlan/](https://netascode.cisco.com/docs/data_models/iosxe/device/vlan/)

## Example manifest

Name one unused VLAN on an IOS XE switch. Confirm the VLAN ID is free and the name fits your site policy.

Save this as `vlan.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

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

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f vlan.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/vlan/Cisco-IOS-XE-vlan:vlan-list`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `name`
- `shutdown`
