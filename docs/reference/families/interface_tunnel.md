# interface_tunnel

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `keyed_list`
- Key field(s): `name`
- netascode inner key: `interfaces`
- Depends on: [vrf](vrf.md), [crypto_ipsec_profile](crypto_ipsec_profile.md)
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/interface/tunnel/](https://netascode.cisco.com/docs/data_models/iosxe/interface/tunnel/)

## Example manifest

Give a tunnel interface a description. Supply the correct tunnel number for the lab.

Save this as `interface-tunnel.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-interface-tunnel
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - interface_tunnel
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      interface_tunnel:
        interfaces:
          - name: "0"
            description: mgmt-tunnel
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f interface-tunnel.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/interface/Tunnel`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `description`
- `ipv4_address`
- `ipv4_address_mask`
- `vrf`
- `shutdown`
- `tunnel`
