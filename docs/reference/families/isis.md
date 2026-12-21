# isis

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `tag`
- netascode inner key: `processes`
- Depends on: [interface_ethernet](interface_ethernet.md), [interface_loopback](interface_loopback.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/isis/](https://netascode.cisco.com/docs/data_models/iosxe/device/isis/)

## Example manifest

Identify a level 2 IS-IS process. Allocate a unique network entity title for this device.

Save this as `isis.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-isis
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - isis
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      isis:
        processes:
          - tag: "1"
            net:
              - "49.0000.0000.0001.00"
            is-type: level-2-only
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f isis.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/router/Cisco-IOS-XE-isis:router-isis`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `net`
- `is-type`
- `metric-style`
- `log-adjacency-changes`
- `passive-interface`
- `address-family`
