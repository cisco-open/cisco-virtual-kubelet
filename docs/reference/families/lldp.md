# lldp

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/lldp/](https://netascode.cisco.com/docs/data_models/iosxe/device/lldp/)

## Example manifest

Advertise link information with a 30-second timer. Review the links on which discovery is permitted.

Save this as `lldp.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-lldp
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - lldp
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      lldp:
        run: true
        timer: 30
        holdtime: 120
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f lldp.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/lldp`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `run`
- `timer`
- `holdtime`
