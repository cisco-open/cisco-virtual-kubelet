# spanning_tree

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/spanning_tree/](https://netascode.cisco.com/docs/data_models/iosxe/device/spanning_tree/)

## Example manifest

Select Rapid PVST in an isolated switching lab. Coordinate the mode with neighboring switches to avoid topology changes.

Save this as `spanning-tree.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-spanning-tree
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - spanning_tree
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      spanning_tree:
        mode: rapid-pvst
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f spanning-tree.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/spanning-tree`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `mode`
- `extend`
- `portfast`
- `vlan`
- `mst`
