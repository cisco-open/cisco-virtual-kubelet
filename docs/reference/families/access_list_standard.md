# access_list_standard

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `standard`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/access_list/](https://netascode.cisco.com/docs/data_models/iosxe/device/access_list/)

## Example manifest

Match an IPv4 source subnet. The mask is a wildcard mask, so zero bits must match.

Save this as `access-list-standard.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-access-list-standard
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - access_list_standard
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      access_list_standard:
        standard:
          - name: ACL-MGMT
            rule:
              - sequence: 10
                action: permit
                std-ace:
                  ipv4-prefix: "10.0.0.0"
                  mask: "0.0.0.255"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f access-list-standard.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/access-list/standard`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `rules`
