# line

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode inner key: `vty`
- Depends on: [aaa](aaa.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/line/](https://netascode.cisco.com/docs/data_models/iosxe/device/line/)

## Example manifest

Limit a lab VTY range to SSH. Verify local login and retain console access before changing terminal lines.

Save this as `line.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-line
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - line
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      line:
        vty:
          - first: 0
            last: 4
            login:
              local: null
            transport:
              input:
                ssh: null
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f line.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/line`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `last`
- `transport`
- `exec-timeout`
- `login`
- `password`
