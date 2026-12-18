# crypto_ikev2_profile

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `profiles`
- Depends on: [crypto_pki_trustpoint](crypto_pki_trustpoint.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_ikev2_profile/](https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_ikev2_profile/)

## Example manifest

Identify a test IKEv2 profile. Review identity matching, peer authentication and trust with the VPN operator before deployment.

Save this as `crypto-ikev2-profile.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-crypto-ikev2-profile
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - crypto_ikev2_profile
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      crypto_ikev2_profile:
        profiles:
          - name: LAB-IKE
            match:
              identity:
                remote:
                  address: 192.0.2.2
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f crypto-ikev2-profile.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/crypto/ikev2/profile`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `authentication`
- `identity`
- `keyring`
- `match`
- `pki`
- `lifetime`
