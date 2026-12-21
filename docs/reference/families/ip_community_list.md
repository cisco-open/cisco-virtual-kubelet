# ip_community_list

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/community_list/](https://netascode.cisco.com/docs/data_models/iosxe/device/community_list/)

## Example manifest

Define a standard community list. Use the same community values as the peer policy.

Save this as `ip-community-list.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ip-community-list
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ip_community_list
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ip_community_list:
        standard:
          - name: CL-ACCEPT
            community-list-entry:
              - action: permit
                community: "65001:100"
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ip-community-list.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/community-list`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `standard`
- `expanded`
- `no-advertise`
