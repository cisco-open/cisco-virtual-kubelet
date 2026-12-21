# interface_ethernet

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `type, name`
- netascode inner key: `interfaces`
- Depends on: [vrf](vrf.md), [access_list_extended](access_list_extended.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/interface/ethernet/](https://netascode.cisco.com/docs/data_models/iosxe/interface/ethernet/)

## Example manifest

Label an existing Ethernet port. Split the interface type from its number and copy the exact numbering from the device.

Save this as `interface-ethernet.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-interface-ethernet
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - interface_ethernet
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      interface_ethernet:
        interfaces:
          - name: "1"
            type: GigabitEthernet
            description: uplink
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f interface-ethernet.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/interface/GigabitEthernet`
- `/Cisco-IOS-XE-native:native/interface/TwoGigabitEthernet`
- `/Cisco-IOS-XE-native:native/interface/FiveGigabitEthernet`
- `/Cisco-IOS-XE-native:native/interface/TenGigabitEthernet`
- `/Cisco-IOS-XE-native:native/interface/TwentyFiveGigE`
- `/Cisco-IOS-XE-native:native/interface/FortyGigabitEthernet`
- `/Cisco-IOS-XE-native:native/interface/HundredGigE`
- `/Cisco-IOS-XE-native:native/interface/TwoHundredGigE`
- `/Cisco-IOS-XE-native:native/interface/FourHundredGigE`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `shutdown`
- `vrf`
- `ipv4_address`
- `ipv4_address_mask`
- `mtu`
- `ip_access_group_in`
- `ip_access_group_out`
- `ip_pim_sparse_mode`
