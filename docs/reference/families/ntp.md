# ntp

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode inner key: `servers`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/ntp/](https://netascode.cisco.com/docs/data_models/iosxe/device/ntp/)

## Example manifest

Add a time source. Replace the documentation address with an approved reachable server.

Save this as `ntp.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ntp
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ntp
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ntp:
        servers:
          - name: 192.0.2.1
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ntp.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ntp`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `prefer`
- `source`
- `key`
- `version`
