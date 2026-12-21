# Host an application

## IOS XE from flash

Start with a Ready [Catalyst 9000](../configuration-cat9000.md) Node. Verify
the signed IOx package is compatible with the platform and present with
`dir flash:/hello-app.iosxe.tar`. Check its digest against your trusted
source. Replace the filename and `nodeName` below. Use an unused app slot and
check the profile fits the device with `show app-hosting resource`.

[Download xe-hello.yaml](manifests/xe-hello.yaml)

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: hello-app
  namespace: default
spec:
  nodeName: cat9000-1
  automountServiceAccountToken: false
  enableServiceLinks: false
  tolerations:
  - key: virtual-kubelet.io/provider
    operator: Exists
  containers:
  - name: hello
    image: flash:/hello-app.iosxe.tar
    imagePullPolicy: Never
    resources:
      requests:
        memory: "512Mi"
        cpu: "500m"
      limits:
        memory: "1Gi"
        cpu: "1000m"
```

`Never` uses a file already on the device. For the [Catalyst 8000V](../configuration-cat8000v.md#check-the-package-before-deployment), check the package root filesystem and the native storage path first. The device operator owns that
file. To deliver a remote package, use the [image distribution guide](../image-distribution.md)
for your installed release.

```bash
kubectl apply --dry-run=server -f xe-hello.yaml
kubectl apply -f xe-hello.yaml
kubectl -n default wait --for=condition=Ready pod/hello-app --timeout=10m
kubectl -n default get pod hello-app -o wide
```

Check `show app-hosting list` for `RUNNING` and test the application's own
endpoint from a host on the guest network. If the Pod is Pending, inspect
`kubectl -n default describe pod hello-app` for scheduling and package events.
Delete the Pod with `kubectl delete -f xe-hello.yaml` and confirm its app ID
has gone from the device. Leave operator-managed files in place.

## Catalyst AP (Alpha)

[December v2026.12.0](../releases/v2026.12.0.md) introduced opt-in AP
hosting. Use the [AP enrollment guide](../configuration-ap.md#enroll-and-schedule)
to create `ap-01-credentials`, configure CAF trust and check model and
firmware support. Download the [AP CiscoDevice](manifests/ap-device.yaml),
replace the address and username, and wait for its Node.

```bash
kubectl apply --dry-run=server -f ap-device.yaml
kubectl apply -f ap-device.yaml
kubectl get nodes -w
```

Once `ap-01` is Ready, stop the watch. Replace the example URL with an
immutable, prebuilt IOx package for the AP's CPU. The worker must be able to
fetch it. The Pod selector and toleration match the AP manifest.

[Download ap-hello.yaml](manifests/ap-hello.yaml)

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: ap-hello
  namespace: default
spec:
  nodeSelector:
    kubernetes.io/hostname: ap-01
    platform: cisco-ap
  tolerations:
    - key: cisco.io/ap
      operator: Equal
      value: "true"
      effect: NoSchedule
  automountServiceAccountToken: false
  enableServiceLinks: false
  dnsPolicy: Default
  restartPolicy: Always
  containers:
    - name: hello
      image: https://artifacts.example.net/ap/hello-v1.tar
      imagePullPolicy: IfNotPresent
```

```bash
kubectl apply --dry-run=server -f ap-hello.yaml
kubectl apply -f ap-hello.yaml
kubectl -n default describe pod ap-hello
```

Confirm the app is running in CAF, then test its mapped service port.
APs advertise at most two slots and support one regular container per Pod.
Use `kubectl delete -f ap-hello.yaml` and confirm removal in CAF before
creating a new Pod for a different package. Keep the worker and Secret
available until cleanup completes. See [AP recovery and qualification](../configuration-ap.md#recovery-observation-and-qualification)
for limitations and the optional metrics exporter.
