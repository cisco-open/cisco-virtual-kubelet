# snmp_server

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/snmp_server/](https://netascode.cisco.com/docs/data_models/iosxe/device/snmp_server/)

## Example manifest

Set a location string for inventory. Keep authentication material out of this manifest.

Save this as `snmp-server.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-snmp-server
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - snmp_server
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      snmp_server:
        location: lab-rack-1
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f snmp-server.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/snmp-server`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `community`
- `community-config`
- `Cisco-IOS-XE-snmp:community-config`
- `location`
- `contact`
- `Cisco-IOS-XE-snmp:contact`
- `Cisco-IOS-XE-snmp:location`
- `trap-source`
- `host`
