# eigrp

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `id`
- netascode inner key: `processes`
- Depends on: [vrf](vrf.md), [interface_ethernet](interface_ethernet.md), [interface_loopback](interface_loopback.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/eigrp/](https://netascode.cisco.com/docs/data_models/iosxe/device/eigrp/)

## Example manifest

Give a lab EIGRP process a unique router ID. Choose an autonomous system number that matches the planned domain.

Save this as `eigrp.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-eigrp
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - eigrp
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      eigrp:
        processes:
          - id: 100
            router-id: "192.0.2.1"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f eigrp.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/router/Cisco-IOS-XE-eigrp:router-eigrp`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `address-family`
- `network`
- `router-id`
- `metric`
- `eigrp-instance`
