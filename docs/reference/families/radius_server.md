# radius_server

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `id`
- netascode inner key: `servers`
- Depends on: [aaa](aaa.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/radius_server/](https://netascode.cisco.com/docs/data_models/iosxe/device/radius_server/)

## Example manifest

Describe the server address and timeout. Provide credentials through a protected family secret before use.

Save this as `radius-server.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-radius-server
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - radius_server
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      radius_server:
        servers:
          - id: LAB-RADIUS
            address:
              ipv4: "192.0.2.50"
            timeout: 5
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f radius-server.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/radius/server`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `address`
- `key`
- `timeout`
- `retransmit`
- `deadtime`
