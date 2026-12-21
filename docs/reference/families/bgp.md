# bgp

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- Depends on: [vrf](vrf.md), [interface_ethernet](interface_ethernet.md), [interface_loopback](interface_loopback.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/bgp/](https://netascode.cisco.com/docs/data_models/iosxe/device/bgp/)

## Example manifest

Describe a lab eBGP peer. Replace both AS numbers, the router ID and peer address before peering.

Save this as `bgp.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-bgp
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - bgp
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      bgp:
        id: "65000"
        bgp:
          router-id:
            ip-id: 10.255.255.1
          log-neighbor-changes: null
        neighbor:
          - id: 192.0.2.2
            remote-as: "65001"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f bgp.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/router/Cisco-IOS-XE-bgp:router-bgp`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `id`
- `bgp`
- `neighbor`
- `address-family`
- `redistribute`
