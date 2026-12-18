# ip_ssh

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/ip_ssh/](https://netascode.cisco.com/docs/data_models/iosxe/device/ip_ssh/)

## Example manifest

Set SSH version and login limits. Keep an independent console session available during management changes.

Save this as `ip-ssh.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ip-ssh
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ip_ssh
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ip_ssh:
        version: 2
        time-out: 60
        authentication-retries: 3
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ip-ssh.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/ssh`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `version`
- `time-out`
- `authentication-retries`
- `source-interface`
- `bulk-mode`
- `rsa`
- `server`
