# crypto_ipsec_transform_set

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `tag`
- netascode inner key: `transform_sets`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_ipsec_transform_set/](https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_ipsec_transform_set/)

## Example manifest

Describe a tunnel transform set. Confirm algorithm support and policy on both peers.

Save this as `crypto-ipsec-transform-set.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-crypto-ipsec-transform-set
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - crypto_ipsec_transform_set
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      crypto_ipsec_transform_set:
        transform_sets:
          - tag: LAB-ESP
            esp:
              encryption: esp-aes
              hash: esp-sha256-hmac
            mode:
              tunnel: true
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f crypto-ipsec-transform-set.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/crypto/ipsec/transform-set`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `esp`
- `ah`
- `mode`
