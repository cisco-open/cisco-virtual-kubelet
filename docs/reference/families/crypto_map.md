# crypto_map

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `maps`
- Depends on: [crypto_ipsec_transform_set](crypto_ipsec_transform_set.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_map/](https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_map/)

## Example manifest

Identify a static crypto map sequence. A working tunnel also needs an approved peer, proposal and traffic selector.

Save this as `crypto-map.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-crypto-map
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - crypto_map
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      crypto_map:
        maps:
          - name: CMAP1
            sequences:
              - seq: 10
                type: ipsec-isakmp
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f crypto-map.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/crypto/map`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `sequences`
- `local-address`
