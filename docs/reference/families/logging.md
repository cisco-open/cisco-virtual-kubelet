# logging

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/logging/](https://netascode.cisco.com/docs/data_models/iosxe/device/logging/)

## Example manifest

Set the local log buffer and severity threshold. Adjust the size for the device memory budget.

Save this as `logging.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-logging
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - logging
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      logging:
        buffered:
          size: 16384
          severity: informational
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f logging.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/logging`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `buffered`
- `host`
- `facility`
- `trap`
- `source-interface`
- `origin-id`
