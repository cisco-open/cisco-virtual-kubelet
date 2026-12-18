# cdp

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/cdp/](https://netascode.cisco.com/docs/data_models/iosxe/device/cdp/)

## Example manifest

Enable Cisco Discovery Protocol on a trusted lab network. Check what device information the link should expose.

Save this as `cdp.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-cdp
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - cdp
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      cdp:
        run: null
        advertise_v2: null
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f cdp.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/cdp`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `run`
- `advertise_v2`
