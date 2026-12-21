# username

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `users`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/username/](https://netascode.cisco.com/docs/data_models/iosxe/device/username/)

## Example manifest

Update the description on an existing lab account. Check the account first and keep credentials in a Secret.

Save this as `username.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-username
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - username
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      username:
        users:
          - name: lab-operator
            description: Lab operator
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f username.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/username`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `privilege`
- `secret`
- `password`
- `description`
- `view`
