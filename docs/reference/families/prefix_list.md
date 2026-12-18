# prefix_list

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `prefixes`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/prefix_list/](https://netascode.cisco.com/docs/data_models/iosxe/device/prefix_list/)

## Example manifest

Permit one documentation prefix. The quoted sequence key keeps YAML 1.1 readers from treating it as a Boolean.

Save this as `prefix-list.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-prefix-list
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - prefix_list
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      prefix_list:
        prefixes:
          - name: PL-TEST
            sequences:
              - "no": 10
                action: permit
                ip: "192.0.2.0/24"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f prefix-list.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/prefix-list`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `sequences`
