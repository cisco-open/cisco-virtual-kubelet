# track

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `tracks`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/track/](https://netascode.cisco.com/docs/data_models/iosxe/device/track/)

## Example manifest

Track routing state on a named interface. Verify that the object number is free before linking it to failover.

Save this as `track.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-track
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - track
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      track:
        tracks:
          - name: "1"
            interface:
              name: GigabitEthernet1
              protocol:
                routing: {}
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f track.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/track`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `interface`
- `ip`
- `route`
- `list`
- `stub-object`
