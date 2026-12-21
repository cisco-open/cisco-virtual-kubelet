# policy_map

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `policy_maps`
- Depends on: [class_map](class_map.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/policy_map/](https://netascode.cisco.com/docs/data_models/iosxe/device/policy_map/)

## Example manifest

Reference an existing traffic class in a QoS policy. Confirm the class exists before scheduling traffic.

Save this as `policy-map.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-policy-map
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - policy_map
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      policy_map:
        policy_maps:
          - name: POLICY1
            class:
              - name: MATCH-DSCP-EF
                actions:
                  priority:
                    level: 1
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f policy-map.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/policy/Cisco-IOS-XE-policy:policy-map`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `class`
- `type`
