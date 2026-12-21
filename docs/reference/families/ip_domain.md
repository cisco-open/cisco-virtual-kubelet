# ip_domain

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/ip_domain/](https://netascode.cisco.com/docs/data_models/iosxe/device/ip_domain/)

## Example manifest

Set the DNS suffix for a lab router. Confirm the change will preserve access and certificate naming.

Save this as `ip-domain.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ip-domain
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ip_domain
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ip_domain:
        name: lab.example.net
        lookup: true
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ip-domain.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/domain`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `name`
- `lookup`
- `list`
