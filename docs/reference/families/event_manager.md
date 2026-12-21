# event_manager

Status: **implemented** — CVK compares the requested fields with device state during reconciliation.

- Shape: `singleton`
- netascode portal: [https://netascode.cisco.com/docs/data_models/iosxe/device/event_manager/](https://netascode.cisco.com/docs/data_models/iosxe/device/event_manager/)

## Example manifest

Describe the trigger for an Embedded Event Manager applet. Review the event and actions in a sandbox before enabling automation.

Save this as `event-manager.yaml`. Replace `cat9000-1` with a CiscoDevice in the same namespace.
Use an isolated lab and check platform support and existing configuration first.

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-event-manager
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - event_manager
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      event_manager:
        applet:
          - name: LAB-COUNTER
            event:
              snmp:
                oid: "1.3.6.1.2.1.1.3.0"
                oid-type: counter
                entry-op: gt
                entry-val: 0
```

Validate against the installed CRD without creating the object.

```bash
kubectl apply --dry-run=server -f event-manager.yaml
```

The API server checks the resource structure. The inline configuration also needs driver validation. A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`. See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery.

## YANG paths

- `/Cisco-IOS-XE-native:native/event/manager`


## Managed leaves

The writer manages these fields. The example uses the default additive merge.

- `applet`
- `environment`
- `session`
