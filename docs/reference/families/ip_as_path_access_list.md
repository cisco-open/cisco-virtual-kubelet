# ip_as_path_access_list

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `as_path_access_lists`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/as_path_access_list/](https://netascode.cisco.com/docs/data_models/iosxe/device/as_path_access_list/)

## Example manifest

Match a route whose AS path begins with the lab AS. Check the expression before using it in route policy.

Save this as `ip-as-path-access-list.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ip-as-path-access-list
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ip_as_path_access_list
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ip_as_path_access_list:
        as_path_access_lists:
          - name: "1"
            action-list:
              - seq_num: 10
                action: permit
                as-path: "^65001_"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ip-as-path-access-list.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/as-path/access-list`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `action-list`
- `as-path-access-list-entry`
