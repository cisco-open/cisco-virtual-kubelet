# class_map

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `class_maps`
- Depends on: [access_list_extended](access_list_extended.md), [access_list_standard](access_list_standard.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/class_map/](https://netascode.cisco.com/docs/data_models/iosxe/device/class_map/)

## Example manifest

Match expedited forwarding traffic for a QoS policy. Define the class before referencing it in a policy map.

Save this as `class-map.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-class-map
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - class_map
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      class_map:
        class_maps:
          - name: MATCH-DSCP-EF
            match-type: match-all
            match:
              dscp:
                - ef
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f class-map.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/policy/Cisco-IOS-XE-policy:class-map`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `prematch`
- `match`
- `match-type`
