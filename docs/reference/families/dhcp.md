# dhcp

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode inner key: `pools`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/dhcp/](https://netascode.cisco.com/docs/data_models/iosxe/device/dhcp/)

## Example manifest

Define an example DHCP pool. Check exclusions, address ownership and existing servers on the segment first.

Save this as `dhcp.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-dhcp
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - dhcp
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      dhcp:
        pools:
          - name: MGMT
            network:
              number: "10.0.0.0"
              mask: "255.255.255.0"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f dhcp.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/dhcp`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `network`
- `prefix_length`
- `default_router`
