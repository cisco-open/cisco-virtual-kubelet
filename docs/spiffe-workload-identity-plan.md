# Optional SPIFFE workload security plan

Status: device feasibility and protected enrollment design recorded;
agent/issuer integration assessed 7 December 2026; KGV qualification rechecked
8 December 2026. Product implementation remains gated for review.

The [KGV qualification follow-up](evidence/spiffe-feasibility-2026-12-08/kgv-qualification/README.md)
records fresh publisher/status and physical package checks. Publisher revocation
and a complete approved measurement policy remain outstanding; the unmatched
reference package is LNI. Runtime inventory does not provide an exclusion rule.
The [design and certificate assessment](evidence/spiffe-feasibility-2026-12-08/kgv-qualification/design-review.md)
clarifies that the catalog need not equal the measured set, and that unavailable
publisher revocation status does not mean the signing certificate is expired.

See the [agent/issuer findings](spiffe-agent-issuer-feasibility.md) for passing
CSR-binding and issuer-expiry component tests, the smallest upstream candidates
and remaining platform/protocol gaps.

The [protected enrollment and instance-binding design](spiffe-enrollment-design.md)
now specifies the proposed protocol, TAM/PCR checks, KGV revocation policy,
optional configuration, lifecycle and implementation gates. It refines the
initial architecture below using the native per-app-agent findings. Product
implementation remains gated on review.

See [feasibility findings](spiffe-feasibility-findings.md) for the IOS XE pilot,
NX-OS comparison and reference isolation results. Trusted CAF capability and
selected private-path controls and native SVID lifecycle checks now pass on
the pilot. The per-app-agent route is feasible within the tested scope; product
workload security remains gated on protected instance/enrollment binding,
lifecycle and authorization design and review.

The initial IOS XE `security-opt`/`cap-drop=ALL` rejections are preserved as
history. Trusted CAF discovery and actual measurements now qualify the named
`--cap-drop=net_admin` profile on this switch. Both physical apps pass private
marker/socket/recipient controls, native SVID issuance, three rotations and
registration-withdrawal checks, followed by complete cleanup. Other capabilities remain, and
fresh execs have neither platform NNP nor seccomp filtering; the probe's own
NNP guard is a process restriction, not a general workload security policy.

Introduce optional cryptographic identities for application containers deployed
by Cisco Virtual Kubelet onto Cisco devices. The first useful outcome is an
on-device application authenticating to an authorized service with mutual TLS,
with automatic credential rotation and a tested denial path for other
containers. Workload-to-workload and workload-to-platform authorization are the
primary scope; telemetry correlation is a supporting capability.

Start with a platform feasibility gate, then implement only the deployment
path that proves local workload identity and isolated credential delivery.
No current CVK driver provides that complete contract. No CVK runtime dependency or default security behavior has changed. Only
disposable feasibility fixtures have been deployed. Implementation follows
assessment of this plan and the qualification results.

The December telemetry patch remains in [PR 226](https://github.com/cisco-open/cisco-virtual-kubelet/pull/226)
and its prerequisite PRs. This planning branch starts from `main`, independently
of that stack. The code baseline assessed here is `e962dd0d`; the relevant
application deployment paths are unchanged in the telemetry branch.

## Outcomes and scope

An opted-in application should receive only its authorized workload identity,
use it to authenticate an outbound connection, and accept inbound peers only
under explicit policy. Identity should survive normal certificate rotation
without changing the application's logical service name. Replacing a Pod,
container, device enrollment or authorization profile must invalidate the old
issuance binding.

The initial pilot covers one qualified Cisco device/runtime and one
SPIFFE-aware application communicating with a controlled service endpoint.
A second application on the same device must fail to impersonate it. Later
qualification extends this to device-to-device traffic and applications that
need a local proxy. Keep these separate identities:

| Entity | Identity and purpose |
| --- | --- |
| Device execution environment | Authenticated agent enrollment; limits which workloads that agent can represent. |
| Application service | SPIFFE ID; the principal authorized by the receiving service. |
| Application instance | Cluster, Pod UID, container, runtime instance and approved artifact binding; controls issuance and cleanup. |
| CVK worker or manager | Kubernetes control-plane principal; may orchestrate deployment but is not the remote application's identity. |
| CiscoDevice and virtual Node | Inventory and scheduling objects; useful correlation, not cryptographic proof of a running process. |

This feature does not replace Cisco device-management credentials, gNOI server
certificate provisioning, Kubernetes RBAC, admission, container isolation or
network enforcement. It does not imply a service mesh, automatic sidecar
injection, universal Kubernetes volume support, or SPIRE installation on every
virtual Node. The existing worker metrics authentication can remain unchanged.

## Current implementation and platform constraints

CVK translates assigned Pods into remote application operations; its worker
runs on a real Kubernetes node. A virtual Node does not provide a local
kubelet, kernel or container-runtime socket for the applications it represents.
See [architecture](ARCHITECTURE.md) and [current feature maturity](status.md).

| Platform | Present behavior | Qualification required |
| --- | --- | --- |
| IOS XE IOx | Each ordinary Pod container becomes an independent app. CVK renders labels and environment into run options. | Supported agent location, process/cgroup visibility, runtime inspection, isolated socket delivery and persistence across app/device restart. Documented application data mounts alone do not prove these capabilities. |
| NX-OS app hosting | CVK uses NX-API app-hosting commands, not a native Docker API deployment backend. | Prove that a local agent can inspect the same runtime and processes as CVK-created applications. Nexus native Docker facilities make this a useful comparison to the IOS XE pilot, not an already supported integration. |
| Catalyst AP IOx | Restricted single-container package contract; no volumes, host namespaces or runtime security-context translation. | Defer until a separately supported credential-delivery and attestation path is demonstrated. |
| FAKE, XR and OPENCONFIG | Test implementation or unimplemented platform placeholders. | No device workload-security support claim. |

The [IOS XE 17.18 app-hosting guide](https://www.cisco.com/c/en/us/td/docs/ios-xml/ios/prog/configuration/1718/b-1718-programmability-cg/m_1717_prog_application_hosting.html)
describes application storage and runtime options, with platform restrictions.
Those features do not establish host process inspection or a shared socket
between independent applications.

The [Nexus 9000 NX-OS 10.6 Docker guide](https://www.cisco.com/c/en/us/td/docs/dcn/nx-os/nexus9000/106x/programmability/cisco-nexus-9000-series-nx-os-programmability-guide-106x/m-using-docker-with-cisco-nx-os.html)
documents host mounts, cgroups and persistence, with a 16 GB memory prerequisite
for its documented configuration. It also describes container restart during
switchover and cautions about host mounts. The separate
[app-hosting guide](https://www.cisco.com/c/en/us/td/docs/dcn/nx-os/nexus9000/106x/programmability/cisco-nexus-9000-series-nx-os-programmability-guide-106x/m-application-hosting.html)
describes globally disabling package-signature verification for non-Cisco
packages. Record the exact SKU, release, storage, signing policy and runtime
boundary before selecting a pilot. CVK must not silently change those device
security settings or introduce a different deployment backend.

### Gaps that affect the design

- `internal/drivers/iosxe/pod_transforms.go` and
  `internal/drivers/nxos/pod_transforms.go` create separate app definitions.
  They do not implement a Kubernetes CSI or hostPath socket contract, shared
  process namespaces, or normal sidecar semantics.
- `internal/drivers/ap/driver.go` explicitly rejects the runtime settings that
  a generic SPIRE sidecar recipe would need. Package-specific behavior is not
  evidence of Kubernetes support.
- Existing Secret environment inputs become static device run options, visible
  to a sufficiently privileged device administrator. They are unsuitable for
  renewable SVIDs, private keys or long-lived bootstrap tokens. See
  [hosted application credentials](security-credentials.md#hosted-application-credentials).
- `internal/drivers/common/naming.go` and application labels provide a useful
  Pod UID/container correlation. A label, app name or IP address is not proof
  of the process requesting credentials.
- `internal/drivers/iosxe/status_transforms.go` and
  `internal/drivers/nxos/status.go` copy the requested image string into
  `ContainerStatus.ImageID` and report synthetic application identifiers as
  `ContainerID`. These fields cannot establish a measured runtime image digest.
  Package digest, OCI digest and running process identity need distinct evidence.
- `internal/provider/provider.go` does not implement remote Pod exec. Identity
  installation and rotation must not depend on `kubectl exec` into device apps.

## Trust model

Protect against an ordinary application attempting to obtain another
application's credentials, an unauthorized Pod author requesting a privileged
SPIFFE ID, forged labels, stale bindings and replayed enrollment material.
Authenticate the issuer and peers as well as the workload. Keep registration
permissions separate from application deployment permissions.

The device host, local attestor and authorized device administrators remain
part of the trusted computing base. An attacker controlling the device runtime
can alter applications and steal their credentials; SPIFFE alone does not
repair that compromise. A CVK worker holding powerful device credentials is
also security-sensitive. Current app-hosting workers have a broad Kubernetes
Secret-read boundary, documented in [authorization](security-authorization.md)
and [topology authorization](topology-reference.md). This proposal must not
claim tenant isolation from a compromised worker merely by adding certificates.

`CiscoDevice.spec.physicalIdentity` is operator-declared inventory, not hardware
attestation. An agent's enrollment needs independently trusted evidence: a
qualified device-local key/certificate, supported hardware-backed attestation,
or a tightly controlled operator enrollment procedure. Do not infer identity
from a serial number, IP address, virtual Node name or telemetry resource label.

## IOS XE Trust Anchor Module enrollment candidate

The 6 December follow-up demonstrated signed SUDI and Boot Integrity Visibility
responses on the C9300-24UX/17.18.01 pilot. An offline verifier checked the
independently pinned Cisco issuers, certificate validity and supplied CRLs,
expected inventory identity, two distinct nonce-bound signatures, and replay
of the reported measurements into PCR0/PCR8. See the
[attestation evidence and limits](evidence/spiffe-feasibility-2026-12-06/attestation-followup/README.md).
All nine captured measurements also match the signed Cisco Known Good Values
bundle diagnostically. Its signature verifies, but the publishing issuer's CRL
is expired and OCSP was unavailable; reference-policy approval remains
outstanding. See the [KGV assessment](evidence/spiffe-feasibility-2026-12-06/attestation-followup/kgv.json).

This supports further assessment of a Cisco-specific enrollment verifier. It
does not establish compatibility with SPIRE's built-in `tpm_devid` attestor:
that plugin requires a locally accessible TPM 2.0 and provisioned LDevID key
blobs/certificate, and explicitly excludes manufacturer IDevIDs. No such TPM
interface or key provisioning path was established inside IOx. The IOS XE BIV
response is not a generic TPM quote or a container measurement.
[SPIRE 1.16 TPM DevID requirements](https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_agent_nodeattestor_tpm_devid.md).

Before implementing enrollment, assess this complete protocol:

1. A verifier creates an unpredictable, short-lived, single-use challenge and
   associates it with the expected device, requested agent key and enrollment
   attempt. Verify signed reference data before using KGV measurements.
2. Collect SUDI/BIV through the independently authenticated management channel;
   verify device identity, evidence signatures, boot policy and replay state.
   Define re-attestation, firmware-change handling and reference-data updates.
3. Prove how the agent's CSR/key and exact runtime instance are bound to that
   evidence. Merely including a CSR hash in the nonce permits an authorized
   intermediary to relay the request to another device; it does not prove that
   the key resides there. A protected provisioning/delivery mechanism or a
   supported device-local key proof must close this gap explicitly.
4. Restrict issuance to current, authorized Pod/container bindings and test
   sibling denial, replacement, rotation, expiry and compromise recovery.
   Device boot evidence cannot substitute for these workload checks.

Expose separate states for evidence authenticity, boot-policy approval,
enrollment binding and workload authorization. A single green "attested" flag
would hide materially different failures. Audit the KGV/policy revision and
challenge outcome without publishing raw certificates, serials or bootstrap
material. Device attestation can strengthen workload enrollment and explain
APM identity health, while telemetry labels remain correlation data.

## Preferred architecture

SPIFFE defines workload identity documents (SVIDs) and delivery interfaces;
SPIRE implements attestation and issuance.

Use an operator-managed SPIRE deployment, or a compatible SPIFFE issuer, and a
qualified local agent in the same execution environment as the application.
The agent needs trustworthy process/runtime visibility and a protected local
Workload API endpoint. CVK manages authorized workload bindings and lifecycle;
the issuer and device-local component manage credentials.

SPIRE distinguishes node enrollment from local workload attestation. Its
[Docker attestor](https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_agent_workloadattestor_docker.md)
uses process/runtime evidence; the
[Unix attestor](https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_agent_workloadattestor_unix.md)
uses local process properties. An agent inside the Kubernetes CVK worker cannot
inspect a process on a remote device through those mechanisms.

```mermaid
flowchart LR
    A[Authorized application intent] --> C[Identity binding reconciler]
    K[Kubernetes objects and approved policy] --> C
    C -->|Scoped registration| S[Operator managed SPIRE]
    C -->|Expected immutable binding| D[Qualified device local attestor]
    S <-->|Authenticated enrollment and renewal| D
    D -->|Local attestation and private Workload API| W[CVK deployed application]
    W <-->|Mutual TLS and peer authorization| P[Authorized service]
    D --> O[Sanitized lifecycle audit]
    P --> O
```

This is the candidate architecture to qualify, not current product behavior.
The application receives only the Workload API socket or a separately qualified
private delivery endpoint. It never receives the Docker API socket, host
inspection mounts, issuer signing key or another application's credentials.
Where a qualified host/guest agent exists, its installation should be
operator-controlled and independent of ordinary application Pod lifecycle.
The tested IOS XE route instead uses an operator-approved agent inside each
application; the [enrollment design](spiffe-enrollment-design.md) specifies that
narrower package and lifecycle contract. If IOx uses an application
VM, an agent inside that guest can attest processes in the same guest only;
an adjacent VM cannot attest another guest by forwarding process IDs.
[Cisco's IOx architecture description](https://www.cisco.com/c/en/us/td/docs/IIOT/routers/IR1800/software/b-cisco-ir1800-scg/m-iox-app-hosting.html)
illustrates why the execution boundary must be established per platform.

Before issuance, inspect the effective application mounts, capabilities,
namespaces and package-supplied run options. IOS XE merges package options
with generated options; an approved artifact alone does not establish safe
runtime privileges. The application must not acquire the agent's inspection
authority through those options.

### Alternative broker track

If a supported local Workload API cannot be delivered, assess an authenticated
broker separately. The current [SPIFFE Broker API](https://spiffe.io/docs/latest/spiffe-specs/spiffe_broker_api/)
and [Broker Endpoint](https://spiffe.io/docs/latest/spiffe-specs/spiffe_broker_endpoint/)
allow trusted intermediaries to request identity for a referenced workload.
Their specification status is incubating.
[SPIRE 1.16.0 implements an experimental broker endpoint](https://github.com/spiffe/spire/blob/v1.16.0/doc/spire_agent.md),
with [Kubernetes integration tests](https://github.com/spiffe/spire/blob/v1.16.0/test/integration/suites/broker-api-k8s/README.md).
This makes it a concrete assessment option, not a production support claim.
A Kubernetes object reference can establish control-plane existence and
entitlement; it does not prove which remote process receives the private key. A process ID reference is local to its
execution environment and cannot be forwarded as remote evidence.

A broker therefore needs independently authenticated device/instance delivery,
per-workload isolation, narrowly authorized references and tested cleanup.
The [broker implementation](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/broker/api/service.go)
returns private keys to the broker, which becomes part of the credential trust
boundary. Authenticate it separately, restrict reference scope and Kubernetes
impersonation authority, and keep it outside ordinary application permissions.
For SPIRE 1.16 Kubernetes object references, explicitly qualify cluster scope
for remote virtual-Node Pods; the default agent-node scope cannot establish
their placement through a local kubelet. Require enforced
`impersonate-via-spire` authorization (`access_policy = "enforced"`) on both
Unix and TCP broker endpoints, exact broker-ID and reference-type allowlists,
and the additional device/instance policy. Use namespace/name plus UID within
the correct cluster, with bounded Kubernetes reads; avoid UID-only cluster
searches. Test denials through both transports. These requirements follow the
[pinned broker configuration](https://github.com/spiffe/spire/blob/v1.16.0/doc/spire_agent.md#spiffe-broker-api).

The [Pod object attestor](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/plugin/workloadattestor/k8s/k8s.go#L902)
supplies Pod-level evidence, not the identity of an individual container. Restrict the initial broker pilot to single-container
Pods. Multiple containers require a protected per-container reference/binding
and trusted runtime mapping. Deliver only the exact authorized identity to the
bound recipient; never copy all identities returned for a Pod into every app.
Validate current object UID and policy throughout delivery: initial reference
attestation and an open subscription are not continuous proof that an app is
still entitled. Cancel stale streams and test credential withdrawal explicitly.

Do not proxy the ordinary Workload API across kernels. Wrapping that tunnel
in TLS authenticates the tunnel peer; it does not preserve the original
process attestation. Remote integration needs the separately qualified broker
and delivery protocol. Do not copy a shared SVID to every container or treat a
supplied Pod UID as attestation.
For file delivery, assess the incubating
[SPIFFE Filesystem Delivery contract](https://spiffe.io/docs/latest/spiffe-specs/spiffe_filesystem_delivery/):
protected per-instance paths, atomic updates, application reload and credential
removal. Prefer memory-backed storage where supported; account for device
persistence and backups explicitly. A file format does not supply recipient
authentication or make an arbitrary host mount safe.

If neither local attestation nor a supported trusted delivery path can be
proved, stop the device integration at the feasibility gate. An external
gateway authenticating as itself is useful infrastructure security, but does
not satisfy this application's identity requirement.

## Identity and authorization contract

Prefer one logical service identity per authorized application role and
container, for example
`spiffe://<operator-trust-domain>/cvk/cluster/<cluster-id>/ns/<namespace>/service/<service>/container/<container>`.
The security administrator owns the mapping, including the cluster identifier.
Cross-cluster sharing of a service identity requires an explicit policy
decision; identical namespace/service names must not share authority by
accident. Applications cannot request an arbitrary SPIFFE URI or add trusted selectors through annotations. Replicas may
share a service identity intentionally; the immutable issuance binding records
each instance. Use a distinct registration for each verified instance even
when its service SPIFFE ID is shared. SPIRE caches credential material per
[registration entry](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/manager/cache/x509_lru_cache.go);
matching one shared entry must not be presented as per-instance key isolation.
Test distinct keys across replicas and recreated Pod UIDs. Per-instance SPIFFE
IDs remain an option when peer policy needs to distinguish replicas, with
their policy-update cost made explicit.

For every issuance decision, bind the approved policy revision to:

- An operator-assigned cluster identity, namespace and current Pod UID.
- The authorized workload owner and ServiceAccount UID, where used by policy.
- Container name and an independently observed runtime instance/generation.
- CiscoDevice UID, authenticated device enrollment and current placement.
- Approved artifact provenance and its verified relationship to the running app.

Pod creator permissions must include authorization to use the chosen identity
profile. ServiceAccount selection or an owner-reference field alone is not
proof of authority. Names, labels and requested image strings may help locate
the binding but cannot substitute for its verified inputs. Recreating an
object with the same name must not inherit the previous instance's entitlement.

Receiving applications or proxies must validate the SPIFFE URI identity and
apply explicit peer and operation/port policy. Trusting a CA or trust domain
alone is insufficient.
Start with exact peer/service allowlists; add scoped policy integration only
when needed. Federation is a separate opt-in decision and must preserve the
association between each trust domain and its trust bundle.

Prefer native application mTLS for the first pilot. A local Envoy/SDS proxy is
an alternative only after proving how it is deployed, which application it
represents, and how plaintext or direct-IP paths cannot bypass it. A remote
shared proxy authenticates the proxy unless it has a separately justified
per-workload delegation mechanism. Kubernetes NetworkPolicy must not be
assumed to control the device's application network.

## Optional configuration and failure behavior

Proposed API names are design placeholders. Assess a security-admin-owned
`WorkloadIdentityProfile`, referenced by an application, plus a protected
per-instance binding record. The profile should select an issuer/trust domain,
authorized service identity, approved workloads/artifacts, eligible qualified
devices, delivery method and peer-policy reference. Keep private keys and
bootstrap secrets out of both objects. Use separate, scoped permissions for
profile administration, profile use, registration and binding status.

Treat the registration reconciler and its issuer API credentials as privileged
security infrastructure. Ordinary CVK workers must not receive issuer
administration or unrestricted delegation credentials. Verify the selected
issuer's actual authorization granularity; do not assume Kubernetes
namespace-scoped RBAC automatically scopes its registration API. A protected
mediator or separate issuer boundary must enforce any missing restriction.

A global feature gate defaults off. Devices additionally require qualified
identity capability/enrollment, and applications must explicitly select an
authorized profile. Disabled installations retain existing behavior and gain
no agent, mount, privilege, registration or credential request. An explicit
identity request on an unsupported runtime fails before remote application
installation; it must not silently run without protection.

Keep device deployment/reconciliation targeting and existing lease keys intact.
Use dedicated identity state and locks where needed. Identity readiness must
not be reported from ordinary app `RUNNING` state alone. An opted-in workload
needs an observed valid binding and the required authentication/enforcement
path before it is reported identity-ready. Protected business listeners and
connections must remain unavailable until identity and peer policy are loaded.
A readiness condition alone does not prevent an already running device app
from accepting unprotected traffic.

An issuer outage stops new identity issuance. Existing valid credentials may
serve only within the configured validity and session policy. Expired identity
must fail closed; an outage must not restart unrelated applications, stop
network-management controllers or switch protected traffic to plaintext.
Disabling the feature or changing profiles requires an explicit cleanup and
traffic policy transition, not automatic removal of authentication.

Activate profiles only with compatible managers, workers and enforcement
components. Fence incompatible or stale workers from redeploying a protected
application without identity, including during downgrade. A version/readiness
label by itself is insufficient if an old process can still issue device
commands. Qualify Standard and Managed ownership separately. Rollback must
retain enforcement or explicitly retire the protected workloads first.

## Credential and workload lifecycle

Use short-lived X.509-SVIDs with automatic key/certificate and trust-bundle
updates. Choose credential TTL, renewal margin, connection lifetime and outage
budget after measuring the pilot's resource and network constraints. A
Kubernetes ServiceAccount token is not a JWT-SVID; JWT support would need its
own issuer, audience, delivery and replay analysis.

Enrollment must pin authenticated server trust. For a lab join-token bootstrap,
use a unique, short-lived, single-use token with a controlled delivery path;
never bake it into an image or ordinary run-option environment. Production
enrollment must define key persistence, loss/re-enrollment, device replacement,
agent updates and compromise response before support is claimed.

Create registrations only for an authorized, current binding. Reconcile
partial deployment, rescheduling and replacement without granting both an old
and unrelated new instance the same entitlement accidentally. On Pod deletion,
policy revocation or runtime replacement, stop renewal, remove registration,
clean device-local credential material and terminate affected sessions under
the chosen policy. Device unreachability needs a bounded quarantine/cleanup
record; it must not justify deleting unrelated applications.

Removing registration does not retroactively invalidate every issued X.509
certificate or existing TLS connection. Bound remaining exposure through
credential expiry, peer-policy updates and tested connection termination or
maximum session lifetime. Test rotation of issuer trust as well as leaf
certificates, including removal of old trust after an overlap interval. A
shared service SPIFFE ID cannot by itself support immediate peer-side denial
of one replica; require instance-specific identity or supported certificate
policy if that is an operational requirement.

## Observability and audit

Record issuance, renewal, attestation rejection, peer-authorization rejection,
expiry, registration cleanup and recovery. Use bounded metrics by platform,
operation and reason, with latency and aggregate expiry health. Put instance
identifiers in access-controlled audit events rather than every metric series.
Never log private keys, SVID PEM, bearer tokens or enrollment material.

Join audit events with Pod UID, container, runtime instance, CiscoDevice UID,
virtual Node, policy revision and the authenticated workload principal. Keep
a peer identity observed by the TLS endpoint separate from a producer-supplied
telemetry attribute. For shared service IDs, use issuance audit to associate
certificate instances with workloads; do not pretend the SPIFFE ID itself
uniquely identifies a Pod.

The APM resource identity and discovery work remains useful for correlation.
A Collector authenticating its own export connection does not attest every
original producer. Native CVK worker OTLP/SPIFFE transport and SPIFFE worker
scrape authentication are separate future integrations, not substitutes for
security of device-hosted application traffic.

## Delivery sequence and assessment gates

| Stage | Focused deliverable | Exit evidence |
| --- | --- | --- |
| 0 Platform feasibility | A disposable Linux reference, then an isolated IOS XE pilot and an NX-OS capability comparison. No production enablement. | A real CVK-created app obtains an SVID and a sibling app is denied; same-runtime observation, verified instance/artifact mapping, protected delivery, effective privileges, resource budget and reboot behavior are demonstrated. Stop if these cannot be supported. |
| 1 Contract and admission | Separate implementation PR for the opt-in profile, protected binding, capability validation and scoped authorization. | Disabled behavior unchanged; unauthorized profile use and unsupported requests rejected before device operations; no arbitrary URI or cross-tenant registration. |
| 2 Issuance and delivery | A qualified local-agent adapter and scoped registration controller, or a separately reviewed broker implementation. | One CVK-deployed app obtains only its own identity, survives renewal and cannot access another app's credentials. No key material in Kubernetes status, device run options or logs. |
| 3 Application enforcement | A native mTLS example and peer policy, then a proxy option if independently qualified. | Authorized application traffic succeeds; wrong identity, wrong trust domain and bypass paths fail on the actual device network. |
| 4 Lifecycle and operations | Cleanup, revocation bounds, upgrade/restart recovery, health and audit integration. | Automated negative/lifecycle tests and physical qualification pass; operator runbooks define enrollment, outage, compromise, rollback and opt-out. |
| 5 Additional platforms | Separate IOS XE or AP implementation/qualification PRs. | Each platform meets the same attestation and isolation contract; no support inferred from another driver. |

Approval of the proposal should select the feasibility target and trust model.
Phase 0 results then determine the implementation architecture and API review.
Do not bundle these stages into the December telemetry patch. No delivery date
or cross-platform support commitment follows from the planning branch.

## Validation required before feature readiness

1. **Compatibility and admission:** feature off; profile absent; unavailable
   capability; forged profile use; Pod creator choosing another ServiceAccount;
   stale/recreated policy, Pod or CiscoDevice; direct API and field mutation;
   mixed-version upgrade/downgrade and stale-worker device-access fencing.
2. **Attestation and isolation:** different container on the same device; copied
   labels/app ID; substituted artifact; runtime restart with reused name;
   another device/cluster; distinct instance keys; stolen/replayed enrollment material; attempts to
   access another application's socket, files or runtime API.
3. **Traffic policy:** authorized client/server, same-domain unauthorized peer,
   foreign trust domain, wrong URI, expired SVID, plaintext/direct-IP bypass,
   proxy substitution, pre-readiness listener behavior and incorrect
   federated-bundle selection.
4. **Lifecycle:** at least three successive SVID rotations and an issuer trust
   rollover/removal; Pod replacement/deletion; policy revocation; agent and
   worker restarts; device reboot/switchover; rescheduling; stale discovery;
   bounded reconnect behavior for long-lived TLS sessions.
5. **Failure and recovery:** unavailable SPIRE, disconnected device, missing
   socket, corrupt persisted state, clock skew and expired credentials. Verify
   recovery and cleanup without interrupting unrelated device control.
6. **Evidence and scale:** sanitized audit events, no leaked key/token material,
   bounded registration cardinality and CPU/memory/storage use. Mock and
   container tests exercise contracts; they do not replace physical device
   proof of process visibility and network enforcement.

## Decisions for assessment

- Confirm device-hosted application mTLS and peer authorization as the first
  outcome, with native application integration before generic proxy injection.
- Use the selected IOS XE pilot and identify an available Nexus SKU/release
  for comparison; approve only supported privilege, mount and
  signing configurations.
- Identify the operator responsible for SPIRE, trust domains, enrollment,
  authorization profiles and incident response.
- Decide whether logical service IDs are sufficient or peer authorization
  requires individual instance IDs.
- Accept the stop condition when a platform cannot provide trustworthy
  attestation and private delivery; assess any broker alternative separately.
- Review the feasibility evidence and proposed API before implementation PRs.
