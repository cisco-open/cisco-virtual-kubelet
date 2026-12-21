# ip_name_server

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/ip_name_server/](https://netascode.cisco.com/docs/data_models/iosxe/device/ip_name_server/)

## Example manifest

List DNS resolvers in the global routing table. Replace the documentation addresses with reachable resolvers.

Save this as `ip-name-server.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ip-name-server
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ip_name_server
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ip_name_server:
        no-vrf:
          - "192.0.2.53"
          - "192.0.2.54"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ip-name-server.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/name-server`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `no-vrf`
- `vrf`
