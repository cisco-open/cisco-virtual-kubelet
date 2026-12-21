# Catalyst Access Point app hosting

The `AP` driver is an **opt-in Alpha feature** introduced in `v2026.12.0`.
It connects directly to the AP's native IOx CAF HTTPS API to install, activate,
start, inspect, stop, deactivate, and uninstall prebuilt application packages.
The worker connects to each access point directly. November images predate this driver.

## Prepare the AP

Enable IOx/app hosting using the supported procedure for your AP and controller
software. Verify the exact AP model, CPU architecture, firmware, available IOx
resources, and CAF reachability before deploying. The
[Cisco prerequisites](https://developer.cisco.com/docs/app-hosting-ap/device-prerequisites/)
list model-specific requirements. CVK does not configure the WLC, enable IOx,
provision AP certificates, or build IOx packages.

The worker needs access to the AP's HTTPS API (default TCP `8443`) and to the
package server. The AP needs whatever network access the packaged application
requires. Network policies for dynamic device workers must permit those paths;
the chart's manager policy does not select these workers.

Use a certificate trusted by the worker and matching the AP address. For a
private CA, use `spec.tls.caSecretRef` as described in the
[TLS guide](security-tls.md); a local worker can instead use `tls.caFile`.
AP traffic always uses HTTPS. Disabling the shared `tls.enabled` flag does not
select plaintext. `insecureSkipVerify` is only suitable for an isolated lab.

## Enroll and schedule

Use the matching CRD, manager and workers from
[December v2026.12.0](releases/v2026.12.0.md) or later. When moving from a
November install, [upgrade the CRDs and chart](installation-maintenance.md)
first. Check `kubectl explain ciscodevice.spec.driver` for `AP`.

Create a protected file containing only the CAF password, with no trailing
newline. Keep the file outside the repository.

```bash
kubectl -n default create secret generic ap-01-credentials \
  --from-file=password=/secure/path/ap-password
```

Replace the hostname and user, and configure your CA if needed.

[Download ap-device.yaml](examples/manifests/ap-device.yaml)

```yaml
apiVersion: cisco.vk/v1alpha1
kind: CiscoDevice
metadata:
  name: ap-01
  namespace: default
spec:
  driver: AP
  address: ap-01.example.net
  username: cvk-operator
  credentialSecretRef:
    name: ap-01-credentials
  tls:
    enabled: true
  maxPods: 2
  taints:
    - key: cisco.io/ap
      value: "true"
      effect: NoSchedule
```

```bash
kubectl apply --dry-run=server -f ap-device.yaml
kubectl apply -f ap-device.yaml
kubectl -n default get ciscodevice ap-01
kubectl get nodes -l platform=cisco-ap
```

Wait for `ap-01` to be Ready. If it is missing, check the worker events,
the credential Secret, the CAF port and the certificate name.

The initial and refreshed Node advertise at most **two Pods**, with one regular
container per Pod. Set `maxPods: 1` to reserve an application slot. Values above
two, including the shared CRD default of 16, are capped at two. CPU, memory and
storage quotas are not invented from model assumptions. Account for applications
installed outside CVK and for the resources requested by each package; two
slots do not guarantee that two arbitrary packages fit.

Use a standalone or compatibility worker for APs. A managed-topology fleet
selector that matches an AP reports `WorkerTopologyUnsupported` and holds
enrollment. The node platform label for an AP worker is `platform: cisco-ap`.

Replace the package URL. If you renamed the device, update the hostname
selector to match.

[Download ap-hello.yaml](examples/manifests/ap-hello.yaml)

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

The explicit token, service-link, and DNS settings prevent Kubernetes admission
defaults from requesting behavior IOx cannot implement. Do not add resource
requests or limits, volumes, environment variables or `envFrom`, probes,
commands, security contexts, init containers, sidecars, or an alternative runtime
class. Admission policies that inject these settings make the Pod ineligible.
IOx packages define their own runtime identity, resources, files and environment.
Use IOx network mappings to access the app; this driver does not assign a CNI Pod
IP or provide Kubernetes Service networking, exec, or application log streaming.

## Verify and remove the app

```bash
kubectl apply --dry-run=server -f ap-hello.yaml
kubectl apply -f ap-hello.yaml
kubectl -n default get pod ap-hello -w
```

Stop the watch after startup. Check `kubectl -n default describe pod ap-hello`,
match its UID to the CAF inventory and test a service through the IOx port
mapping. If it stays Pending, compare the live Pod with the supported settings
above and check free slots, package architecture and the worker's access to
the download URL.

When finished, run `kubectl delete -f ap-hello.yaml`. Confirm the application
has disappeared from CAF before removing the worker. If the device and Secret
belong only to this lab and no other Pod uses them, delete `ap-device.yaml`
with `kubectl delete -f ap-device.yaml`, wait for the worker to terminate,
then run `kubectl -n default delete secret ap-01-credentials`.

## Package and activation contract

`image` must be an HTTP(S) URL ending in `.tar` or `.tar.gz` serving a prebuilt
IOx archive with a `package.yaml` descriptor. OCI references, authenticated
artifact servers and redirects are not supported. Use trusted, immutable,
versioned HTTPS URLs: this driver does not verify a package signature or a
user-specified content digest, and AP trust does not configure artifact-server
trust. The final upload is limited to 20,000,000 bytes.

Cisco also describes an approximately 80 MB budget for the package plus the
expanded root filesystem. CVK's archive checks do not prove that the app fits
that on-device budget or has the correct architecture. See the
[Cisco hosting FAQ](https://developer.cisco.com/docs/app-hosting-ap/faqs/).

The default activation connects package interface `eth0` to `iox-nat0` using
`1to1` port mapping. To replace the activation body, set
`cisco.io/ap-activation-payload` to a JSON object with a nonempty `resources`
object. Network names and resource values must match the AP and package.
The annotation is trusted deployment configuration with the authority of the
worker's device credentials; restrict who may schedule to AP nodes.

Create a new Pod (new UID) to change a package or activation configuration.
In-place image replacement and activation changes are not supported. CAF does
not retain the original package URL or Kubernetes metadata, so these changes
cannot always be detected after a restart; use immutable workload templates.

## Recovery, observation and qualification

CVK-generated app IDs encode Pod UID and container index. The worker resolves
inventory against Kubernetes by UID after a restart; it does not adopt an app
by matching a Pod name. Reconciliation retries incomplete lifecycle operations
and restarts stopped applications under the existing mutation guard. A CAF
`RUNNING` state means that the container started, not that its service is healthy;
application readiness must be verified separately. API errors remain errors,
not empty inventory. Do not rename CVK app IDs on the AP.

The optional exporter under `examples/ap-metrics` collects device metrics by
SSH from inside an ARM64 IOx application. It is independent of the driver's
readiness check and consumes one of the two application slots. Its credentials,
SSH host key, CPU architecture, license bundle, network exposure and output
formats need validation for the target AP. The driver does not provision SSH
secrets into the application; use authenticated IOx configuration provisioning
for credential-free distributable packages. Do not put real credentials in
packages served by a shared artifact server. Follow the
[exporter packaging instructions](https://github.com/cisco-open/cisco-virtual-kubelet/tree/v2026.12.0/examples/ap-metrics).
For this package, check the mapped `/readyz` and `/metrics` on port `9100`
from a permitted management host. Confirm `ap_exporter_scrape_success` is
`1` and the last successful timestamp advances. A healthy process can still
fail to collect data if the pinned SSH host key or credentials are wrong.

The [December AP assessment](releases/2026-12-ap-readiness.md) records code changes,
offline checks and the remaining live tests. Passing mock tests does not qualify
all AP models or establish a published release.
