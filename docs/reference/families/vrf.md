# vrf

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `vrfs`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/vrf/](https://netascode.cisco.com/docs/data_models/iosxe/device/vrf/)

## Example manifest

Name a lab routing table and assign a route distinguisher. Coordinate this identifier with the routing design.

Save this as `vrf.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-vrf
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - vrf
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      vrf:
        vrfs:
          - name: LAB
            rd: "65000:110"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f vrf.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/vrf/definition`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `rd`
- `description`
- `address_family_ipv4`
- `address_family_ipv6`
