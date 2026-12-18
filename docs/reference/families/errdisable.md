# errdisable

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/errdisable/](https://netascode.cisco.com/docs/data_models/iosxe/device/errdisable/)

## Example manifest

Set a recovery timer for selected causes. Investigate the original port fault before permitting automatic recovery.

Save this as `errdisable.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-errdisable
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - errdisable
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      errdisable:
        recovery:
          cause:
            - name: bpduguard
              interval: 30
            - name: udld
              interval: 30
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f errdisable.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/errdisable`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `recovery`
- `detect`
