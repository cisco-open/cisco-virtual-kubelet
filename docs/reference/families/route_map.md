# route_map

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `route_maps`
- Depends on: [prefix_list](prefix_list.md), [access_list_standard](access_list_standard.md), [access_list_extended](access_list_extended.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/route_map/](https://netascode.cisco.com/docs/data_models/iosxe/device/route_map/)

## Example manifest

Describe one permit sequence. Add reviewed match conditions before attaching this policy to routing.

Save this as `route-map.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-route-map
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - route_map
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      route_map:
        route_maps:
          - name: RM-TEST
            sequence:
              - sequence: 10
                operation: permit
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f route-map.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/route-map`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `entries`
- `route-map-without-order-seq`
