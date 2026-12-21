# clock

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/clock/](https://netascode.cisco.com/docs/data_models/iosxe/device/clock/)

## Example manifest

Set the display time zone to UTC. This controls the offset independently of time synchronization.

Save this as `clock.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-clock
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - clock
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      clock:
        timezone:
          zone: UTC
          offset: 0
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f clock.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/clock`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `timezone`
- `summer-time`
