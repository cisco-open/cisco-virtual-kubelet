# static_route

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `prefix`
- netascode inner key: `routes`
- Depends on: [vrf](vrf.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/static_route/](https://netascode.cisco.com/docs/data_models/iosxe/device/static_route/)

## Example manifest

Route a documentation subnet through a reachable next hop. Check existing routes before making a change.

Save this as `static-route.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-static-route
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - static_route
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      static_route:
        routes:
          - prefix: "198.51.100.0"
            mask: "255.255.255.0"
            fwd-list: ["192.0.2.1"]
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f static-route.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/route`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `mask`
- `fwd-list`
- `distance`
- `tag`
- `description`
