# ip_http

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/ip_http/](https://netascode.cisco.com/docs/data_models/iosxe/device/ip_http/)

## Example manifest

Use HTTPS for the management endpoint. Verify certificate trust and an alternate management path before changing access.

Save this as `ip-http.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-ip-http
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - ip_http
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      ip_http:
        server: false
        secure-server: true
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f ip-http.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/ip/http`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `server`
- `secure-server`
- `authentication`
- `max-connections`
- `timeout-policy`
- `client`
