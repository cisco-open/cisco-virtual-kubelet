# ipv6_prefix_list

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `prefixes`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/prefix_list/](https://netascode.cisco.com/docs/data_models/iosxe/device/prefix_list/)

## Example manifest

Permit an IPv6 prefix in a named list. Quote the sequence key to preserve it in YAML readers.

Save this as `ipv6-prefix-list.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ipv6-prefix-list
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ipv6_prefix_list
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ipv6_prefix_list:
        prefixes:
          - name: PL6-TEST
            sequences:
              - "no": 10
                action: permit
                ipv6-prefix: "2001:db8::/32"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ipv6-prefix-list.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ipv6/prefix-list/prefixes`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `sequences`
