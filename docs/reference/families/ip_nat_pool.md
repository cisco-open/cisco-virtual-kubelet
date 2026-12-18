# ip_nat_pool

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `id`
- netascode inner key: `pools`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/ip_nat/](https://netascode.cisco.com/docs/data_models/iosxe/device/ip_nat/)

## Example manifest

Reserve a translation range. Replace the example addresses with a pool assigned to your lab.

Save this as `ip-nat-pool.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ip-nat-pool
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ip_nat_pool
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ip_nat_pool:
        pools:
          - id: NAT-POOL
            start-address: "203.0.113.1"
            end-address: "203.0.113.10"
            prefix-length: 24
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ip-nat-pool.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/nat/pool`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `start-address`
- `end-address`
- `netmask`
- `prefix-length`
- `type`
