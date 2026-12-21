# aaa

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/aaa/](https://netascode.cisco.com/docs/data_models/iosxe/device/aaa/)

## Example manifest

Define a named login method for a lab line. Keep console recovery access and leave the default method untouched.

Save this as `aaa.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-aaa
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - aaa
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      aaa:
        authentication:
          login:
            - name: LAB-CONSOLE
              a1:
                local: [null]
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f aaa.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/aaa`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `new-model`
- `session-id`
- `authentication`
- `authorization`
- `accounting`
- `group`
