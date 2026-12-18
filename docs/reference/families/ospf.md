# ospf

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `id`
- netascode inner key: `processes`
- Depends on: [vrf](vrf.md), [interface_ethernet](interface_ethernet.md), [interface_loopback](interface_loopback.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/ospf/](https://netascode.cisco.com/docs/data_models/iosxe/device/ospf/)

## Example manifest

Put one lab network in area zero. Check the process ID, wildcard mask and router ID before forming adjacencies.

Save this as `ospf.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ospf
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ospf
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ospf:
        processes:
          - id: 1
            router-id: "10.0.0.1"
            network:
              - ip: "10.0.0.0"
                mask: "0.0.0.255"
                area: 0
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ospf.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/router/Cisco-IOS-XE-ospf:router-ospf`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `router-id`
- `network`
- `redistribute`
- `area`
- `auto-cost`
- `passive-interface`
