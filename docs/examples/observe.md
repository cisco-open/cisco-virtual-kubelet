# Inspect and monitor a device

These examples use `default/cat9000-1` from [Getting started](../getting-started.md).
You can run either one on its own. Both require the matching CRD and a worker
with access to the named device.

## Show the software version

Use a one-off `DeviceOperation` to check software before planning a change.
The operation and its CiscoDevice must share a namespace. Keep write and
upgrade permissions disabled for this read-only check.

[Download show-version.yaml](manifests/show-version.yaml)

```yaml
apiVersion: ops.cisco.vk/v1alpha1
kind: DeviceOperation
metadata:
  name: show-version
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  operation:
    kind: ShowCommand
    commands:
      - show version
  ttlSecondsAfterFinished: 300
```

```bash
kubectl apply --dry-run=server -f show-version.yaml
kubectl apply -f show-version.yaml
kubectl -n default get deviceoperation show-version -w
```

Stop the watch when the operation finishes. Use
`kubectl -n default get deviceoperation show-version -o yaml` to inspect
the result and compare the reported version with the device. Protect any
identifying data in the output. The completed object expires after five
minutes. Use a new name to run the check again. For failures, inspect events
and the [diagnostic output guide](../device-diagnostics.md).

## Collect interface counters

Follow the [telemetry prerequisites](../telemetry.md#prerequisites) to enable
gNMI and configure an OTLP destination with the correct trust and routing.
Confirm the device advertises this native path. The example samples statistics
every 30 seconds. `preservePathPrefix` keeps the IOS XE module name on the
path. This subscription can cover many interfaces, so check the
[cardinality guide](../telemetry-cardinality.md) before scaling up.

[Download interface-counters.yaml](manifests/interface-counters.yaml)

```yaml
apiVersion: config.cisco.vk/v1alpha1
kind: IOSXETelemetry
metadata:
  name: lab-counters
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  subscriptions:
    - name: interface-counters
      enabled: true
      paths:
        - /Cisco-IOS-XE-interfaces-oper:interfaces/interface/statistics
      mode: STREAM
      streamMode: SAMPLE
      sampleInterval: 30s
      encoding: PROTO
      preservePathPrefix: true
  output:
    signal: [metrics]
```

```bash
kubectl apply --dry-run=server -f interface-counters.yaml
kubectl apply -f interface-counters.yaml
kubectl -n default get iosxetelemetry lab-counters -w
```

Look for `Active`, then check for fresh interface statistics in the collector
after at least two sample intervals. If the subscription is active but no data
arrives, check the device path, OTLP destination and worker egress.
Delete just this subscription with `kubectl delete -f interface-counters.yaml`.

For the worker's own resource metrics, follow
[worker discovery](../worker-metrics-discovery.md). The January migration
requires [authenticated worker access](../worker-endpoint-access.md).
