# ipv6_access_list_extended

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `acls`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/access_list/](https://netascode.cisco.com/docs/data_models/iosxe/device/access_list/)

## Example manifest

Define a named IPv6 traffic rule. Review the complete ruleset and implicit deny before attachment.

Save this as `ipv6-access-list-extended.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ipv6-access-list-extended
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ipv6_access_list_extended
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ipv6_access_list_extended:
        acls:
          - name: IPV6-ACL-IN
            rule:
              - sequence: 10
                action: permit
                protocol: ipv6
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ipv6-access-list-extended.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ipv6/access-list`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `rules`
