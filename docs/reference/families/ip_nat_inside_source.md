# ip_nat_inside_source

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- Depends on: [access_list_extended](access_list_extended.md), [ip_nat_pool](ip_nat_pool.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/ip_nat/](https://netascode.cisco.com/docs/data_models/iosxe/device/ip_nat/)

## Example manifest

Translate addresses selected by an existing access list. Check the inside and outside interfaces before use.

Save this as `ip-nat-inside-source.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ip-nat-inside-source
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ip_nat_inside_source
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ip_nat_inside_source:
        list:
          - id: "1"
            interface:
              name: GigabitEthernet1
              overload: true
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ip-nat-inside-source.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/nat/inside/source`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `list`
- `static`
- `route-map`
