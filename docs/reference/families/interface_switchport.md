# interface_switchport

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `type, name`
- netascode inner key: `interfaces`
- Depends on: [interface_ethernet](interface_ethernet.md), [vlan](vlan.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/interface/switchport/](https://netascode.cisco.com/docs/data_models/iosxe/interface/switchport/)

## Example manifest

Place a spare access port in VLAN 10. Verify the VLAN exists and that the port carries no management or trunk traffic.

Save this as `interface-switchport.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-interface-switchport
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - interface_switchport
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      interface_switchport:
        interfaces:
          - name: "1"
            type: GigabitEthernet
            mode: access
            access:
              vlan: 10
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f interface-switchport.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/interface/GigabitEthernet/switchport`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `mode`
- `access`
- `trunk`
