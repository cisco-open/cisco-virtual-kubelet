# crypto_pki_trustpoint

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `id`
- netascode inner key: `trustpoints`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_pki_trustpoint/](https://netascode.cisco.com/docs/data_models/iosxe/device/crypto_pki_trustpoint/)

## Example manifest

Describe a lab CA trustpoint. Confirm enrollment and revocation services before changing trust on a device.

Save this as `crypto-pki-trustpoint.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-crypto-pki-trustpoint
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - crypto_pki_trustpoint
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      crypto_pki_trustpoint:
        trustpoints:
          - id: LAB-CA
            enrollment: terminal
            revocation-check: crl
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f crypto-pki-trustpoint.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/crypto/pki/trustpoint`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `enrollment`
- `revocation-check`
- `rsakeypair`
- `subject-name`
- `fingerprint`
