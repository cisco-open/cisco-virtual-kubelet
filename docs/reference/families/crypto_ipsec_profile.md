# crypto_ipsec_profile

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `profiles`
- Depends on: [crypto_ipsec_transform_set](crypto_ipsec_transform_set.md), [crypto_ikev2_profile](crypto_ikev2_profile.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_ipsec_profile/](https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_ipsec_profile/)

## Example manifest

Bind a profile to an existing transform set. Replace the set name with your approved proposal.

Save this as `crypto-ipsec-profile.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-crypto-ipsec-profile
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - crypto_ipsec_profile
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      crypto_ipsec_profile:
        profiles:
          - name: LAB-IPSEC
            set:
              transform-set: [LAB-ESP]
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f crypto-ipsec-profile.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/crypto/ipsec/profile`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `set`
- `match`
- `responder-only`
