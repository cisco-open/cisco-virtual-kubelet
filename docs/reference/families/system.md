# system

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/system/](https://netascode.cisco.com/docs/data_models/iosxe/device/system/)

## Example manifest

Set a lab hostname. Check dependencies on device identity, certificates and monitoring.

Save this as `system.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-system
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - system
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      system:
        hostname: router1
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f system.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `hostname`
