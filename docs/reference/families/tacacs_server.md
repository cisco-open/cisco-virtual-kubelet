# tacacs_server

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `servers`
- Depends on: [aaa](aaa.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/tacacs_server/](https://netascode.cisco.com/docs/data_models/iosxe/device/tacacs_server/)

## Example manifest

Set a timeout for a named TACACS+ server. Supply the address and credentials through your approved AAA process.

Save this as `tacacs-server.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-tacacs-server
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - tacacs_server
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      tacacs_server:
        servers:
          - name: LAB-AAA
            timeout: 5
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f tacacs-server.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/tacacs/server`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `address`
- `key`
- `port`
- `single-connection`
- `timeout`
