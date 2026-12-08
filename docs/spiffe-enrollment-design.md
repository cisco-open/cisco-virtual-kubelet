# Protected SPIFFE enrollment and instance binding

Status: proposed for review, 6 December 2026; agent/issuer findings incorporated
7 December. **Product implementation remains gated for review.** This develops the
[optional workload-security plan](spiffe-workload-identity-plan.md) using the
[retained feasibility results](spiffe-feasibility-findings.md). The assessed
CVK runtime baseline is `e962dd0d`; evidence and harnesses are at `4e8fc6c1`.
The separate December telemetry changes remain independent.

The [agent/issuer feasibility assessment](spiffe-agent-issuer-feasibility.md)
now demonstrates component-level key binding and absolute expiry enforcement.
Its isolated patches are experiments, not CVK or deployable SPIRE features.

The [upstream SPIRE proposal](spire-bounded-attestation-proposal.md) now defines
the candidate required contract and compatibility tests. Its bounded-certificate
approach does not provide immediate policy shortening or atomic generation
exclusion; adoption requires review against this design's stronger lifecycle
requirements. CVK implementation remains gated.

## Recommendation and outstanding gates

Use a security-admin-operated enrollment service, a Cisco SUDI/BIV verifier,
and one SPIRE agent per qualified IOx application. Bind enrollment to an
immutable Kubernetes Pod/container placement and a freshly observed application
incarnation. Obtain the agent public key through the authenticated device
management path, then require proof of its private key at the issuer. Keep
application keys on the device. TAM/PCR verification approves the device's
measured boot state; it does not attest the container or make its key
hardware-resident.

There are three blocking design-to-implementation gates:

1. **Agent and issuer key binding.** SPIRE 1.16's server NodeAttestor interface receives
   the attestation payload and challenge responses, not the actual node CSR.
   That NodeAttestor alone cannot compare its asserted key with the key the server
   signs. Its agent also needs a qualified path to expose the actual node key's
   public data and prove possession. Require reviewed integrations on both sides;
   do not promote the successful bearer join-token experiment into production.
   A companion CredentialComposer can perform the server-side SPKI comparison;
   the new findings refine the smallest upstream changes needed for the full
   protocol and mandatory expiry.
2. **Approved boot reference.** The captured Cisco KGV signature is valid but
   its publisher revocation status is unqualified. The strict policy below
   cannot authorize the pilot from that bundle today. Complete package coverage
   and acceptable SUDI-chain revocation freshness also need explicit approval.
   The [8 December recheck](evidence/spiffe-feasibility-2026-12-08/kgv-qualification/README.md)
   confirms the same expired publisher CRL and unavailable leaf OCSP. LNI is
   present but not boot-measured; WLC is boot-measured but not reported running.
   Neither optional-package metadata nor current runtime inventory qualifies
   the missing measurement's exclusion.
   The [design review](evidence/spiffe-feasibility-2026-12-08/kgv-qualification/design-review.md)
   distinguishes these proposed CVK assurance requirements from Cisco's
   published KGV matching workflow; catalog-count inequality alone is not a
   failed KGV match, and the still-valid publisher leaf need not be renewed
   merely because its issuer's CRL is expired.
3. **Runtime lifecycle and enforcement.** Prove the artifact-to-running-app
   mapping, fresh incarnation detection, management fencing, and peer mTLS
   enforcement with a real CVK-created application. The disposable agent tests
   did not establish these properties.

These are exit criteria, not reasons to weaken the policy. NX-OS remains a
separate qualification track; no hardware result exists for it.

## Optional scope and trust boundaries

Enable only when all three choices are present: the installation feature gate,
an operator-enrolled device with a qualified platform profile, and an authorized
workload identity profile selected by the application. The gate defaults off.
No selection means no identity controller dependency, remote agent, mount,
device operation, issuer request or additional privilege. An explicit request
that cannot be satisfied is rejected before deploying the business workload;
it must never fall back to unprotected traffic.

The first supported shape would be a single-container Pod represented by one
IOx application, with a reviewed package containing the agent, guarded launcher
and SPIFFE-aware application. This is a new, explicit package contract, not
automatic sidecar injection or support for arbitrary images. One agent may
represent only this application's one authorized principal. Multi-container
Pods, generic proxies, AP devices, remote Workload API forwarding and federation
remain outside the first implementation. Standard and Managed workers must
each pass qualification before their mode is enabled.

| Component | Authority and boundary |
| --- | --- |
| Security administrator | Owns trust domains, device inventory pins, approved artifacts, boot/reference policies, profile use and emergency denial. |
| Binding controller | Reads Kubernetes intent; creates immutable instance records and requests enrollment. It cannot manufacture device evidence or accept application-supplied SPIFFE IDs. |
| Device verifier/provisioner | Holds narrowly scoped management credentials and independently pinned SSH/CAF identities. Collects boot and runtime evidence directly, and addresses only the bound app. |
| Issuer adapter | Validates grants against the actual CSR, current authorization and expiry; owns scoped registration and node authorization. Ordinary workers get no issuer-admin API credentials. |
| App-local agent/launcher | Generates keys, restricts the local Workload API, gates application startup and authenticates the issuer. No sibling socket, Docker API or host PID mount. |
| Receiving service | Validates the correct trust bundle, exact allowed SPIFFE identities and operation policy, and enforces certificate/session deadlines. |

Separate process identities and credentials for these roles. Where SPIRE's
administration API cannot enforce the required resource scope, place it behind
the privileged adapter or use a dedicated issuer boundary. Kubernetes RBAC
alone does not scope an external issuer's API.

Do not store issuer-admin credentials, enrollment signing keys or usable access
credentials for those keys in ordinary Kubernetes Secrets accessible to the
current app workers. Their cluster-wide Secret reads cross namespace boundaries;
a separate namespace is not secret isolation. Use an externally isolated
enrollment/issuer security boundary initially, or first qualify narrower worker
RBAC and admission that also blocks impersonation, token minting and exec/Pod
mutation against security services. A KMS key behind a worker-readable credential
does not solve this problem. Trust bundles and signed public policy may remain
in the cluster.

The device OS/runtime, CAF/SSH administrators, approved application package,
provisioner and issuer remain trusted. Current app-hosting workers can read
Secrets broadly and hold powerful device credentials; splitting controllers
does not remove that existing boundary. A compromised worker or device admin
could replace the app or steal a software key. Do not claim resistance to that
attacker until device credentials and runtime mutation are independently
restricted. See [current authorization boundaries](security-authorization.md).

The intended protection is against sibling applications, unauthorized Pod
authors, copied metadata, stale placement, replay, and accidental enrollment
of the wrong device or incarnation. There is no claim that a signed boot
response proves a container's code, live host integrity, or key residency.

## Identity records and authorization

The following are proposed API concepts, not existing CRDs or configuration.
Prefer three small records with explicit owners over identity fields added to
ordinary deployment status:

| Proposed record | Owner and contents |
| --- | --- |
| `WorkloadIdentityProfile` | Security-admin-controlled policy: issuer/trust domain, exact service-ID mapping, authorized namespace UIDs/callers/ServiceAccounts, approved artifact and platform profiles, device eligibility, boot assurance, peer policy and validity limits. |
| `DeviceIdentityEnrollment` | Protected record: CiscoDevice namespace/UID, inventory assertion, pinned SUDI public identity, independently pinned management endpoints, enrollment epoch, accepted platform/reference policy and current verification deadlines. |
| `WorkloadIdentityBinding` | Protected record: immutable tuple below, issuer entry/agent references, authorization lease and lifecycle conditions. Only dedicated controllers may create or change it. |

Keep these records in the operator's protected identity namespace. Use explicit
namespace/name/UID references to workloads and devices; cross-namespace owner
references cannot supply garbage collection. Dedicated UID-aware reconciliation
and tombstones must survive workload namespace deletion. Tenant controllers
cannot create bindings, approve profiles or write verification status.
Enforce reserved controller writers, immutable fields and deletion transitions
with fail-closed admission as well as RBAC, including status, finalizers and
owner references. Namespace administrators cannot change this authority through
wildcard grants or copied annotations. Cluster security administrators remain
trusted. Removing a protected record is a revocation event, not permission to
forget its issuer state.

Keep signed reference snapshots in an operator-controlled immutable artifact
store, addressed by digest and policy revision. Store private keys, management
credentials and sensitive raw evidence outside these records; never put them
in a ConfigMap, Pod annotation or status. Restrict binding reads because they
reveal placement. Dedicated transactional storage holds challenge consumption,
fencing counters and revocation tombstones; ordinary Kubernetes status updates
are not a substitute for atomic replay protection.

The canonical, versioned instance tuple and its enrollment generation are:

| Field | Source of authority |
| --- | --- |
| Cluster identity | Operator-provisioned immutable identifier, not a context name or URL; restore/clone requires an explicit identity decision. |
| Namespace UID, Pod UID, container name | Current API-server objects; names locate objects but never replace UID checks. |
| ServiceAccount UID and authorized owner UID where policy requires them | Admission authorization and current objects; choosing an SA or copying an owner reference does not grant profile use. |
| CiscoDevice namespace/UID and device enrollment epoch | Protected placement and enrollment records; independent inventory and pinned SUDI identity. |
| Virtual Node UID and placement revision | Controller-verified scheduling relation; correlation and placement, not hardware identity. |
| App locator, container index, activation epoch, runtime incarnation | Existing deterministic CVK app ID plus fresh protected lifecycle evidence; app ID alone is insufficient. |
| Artifact and runtime-policy digests | Approved source OCI manifest, exact transformed IOx archive, agent/launcher manifest and effective configuration, recorded separately. |
| Profile UID/revision and reference-policy digest | Immutable approved policy versions, including trust domain and exact authorized SPIFFE ID. |
| Enrollment generation: node key digest and binding epoch | SHA-256 of actual node CSR SPKI, protected readback and proof of possession; immutable generation record with atomic successor transition on rotation. |

Reserve intent before a key exists, but do not authorize an incomplete tuple.
Freeze the instance fields once runtime verification completes. Store each
enrollment/key generation as a separate immutable child record and use a fenced
active-generation pointer. Grants bind both instance and generation digests;
rotation never edits an old record or makes an old grant valid for a new key.

Hash a deterministic encoding of this tuple with domain separation and schema
version. Reject unknown versions, duplicate fields and ambiguous encodings.
Mutable labels, IP/DHCP addresses, device names, `physicalIdentity`, requested
image tags and telemetry attributes cannot satisfy any verification gate.

Admission authorizes the caller to use the exact profile and workload role,
including controller-created Pods through an approved workload template/owner
chain. Protect that decision from annotation copying and spec mutation; record
its policy and object UIDs. The binding controller revalidates current intent
and entitlement before enrollment and renewal. No caller-supplied selectors,
parent IDs or SPIFFE URI reach the registration API directly.

Authenticate any worker request with a short-lived, dedicated-audience,
Pod-bound Kubernetes token and validate it through TokenReview with that exact
audience. Independently resolve the current worker Pod UID, owner Deployment,
worker revision, CiscoDevice, virtual Node and workload assignment. Reject
terminating/replaced workers and stale ownership. Do not trust downward-API
values or request labels alone. Record worker Pod UID as renewable writer
authority, not the application's lifetime identity: worker replacement need
not replace an otherwise proven running application. Network-management and
controller-adapter workers receive no enrollment/issuer mutation authority.

Keep existing device reconciliation targets and lease keys unchanged. Identity
state uses its own binding/epoch keys and coordinates with existing disruptive
mutation ownership. Never replace `DeviceName`, the CiscoDevice target or an
operation lease key with a virtual Node name, SUDI identity or SPIFFE ID.
The telemetry identity correction is a separate integration prerequisite where
needed; this proposal does not rename its fields.

For protected device writes, the authorized CVK device-operation coordinator
holds the existing canonical device mutation Lease and passes a scoped operation
reference to the provisioner. The provisioner independently checks the live
holder, worker and operation revision before each write; it does not acquire a
second copy of that Lease. Keep and renew ownership through outcome verification,
release only on a definitive result, and preserve the existing quarantine rules
on ambiguity. A separate enrollment lock cannot bypass firmware/config/app
coordination. Ordinary reads should not monopolize this device mutation fence.

Retain the original plan's logical service SPIFFE ID by default, with a separate
registration and agent parent per binding. Replicas may share the service name
only by explicit policy, while their keys and instance records remain distinct.
If peers must revoke one replica immediately, select an instance-specific ID
in the profile from the start. A shared service ID alone cannot express that
denial. Keep raw device serials out of either URI form.

## Protected enrollment protocol

The protocol below is a proposed contract. Its issuer integration and runtime
observation steps still need qualification; it is not an available feature.

```mermaid
sequenceDiagram
    participant K as Binding controller
    participant V as Verifier and provisioner
    participant D as Pinned device management
    participant A as App-local agent
    participant I as Issuer adapter
    K->>V: Authorized immutable binding and fence
    V->>D: Fresh SUDI and BIV challenges
    D-->>V: Signed device and PCR evidence
    V->>V: Chain, revocation, PCR and reference policy
    V->>D: Observe exact app, artifact and incarnation
    A->>A: Generate volatile node key and public request
    V->>D: Read public request from exact app
    V->>I: Signed grant for binding, node key and deadline
    A->>I: Actual node CSR and grant reference
    I-->>A: Fresh challenge bound to CSR and binding
    A->>I: Proof with locally held node key
    I->>I: Recheck live authority and atomically consume grant
    I-->>A: Node SVID restricted to exact binding
    K->>I: Activate exact workload registration
    A->>A: Load workload SVID and peer policy, then start app
```

1. **Reserve intent.** Verify Pod/profile/device UIDs and authorized placement.
   Create a random binding attempt ID and monotonic fencing revision using
   compare-and-swap. No concurrent controller may enroll the same incarnation.
   Fail closed if maintenance owns the device or existing state is uncertain.
   Complete slow, authorized package preparation before the 120-second
   cryptographic attempt starts. If activation or verification outlasts that
   window, retain only the operation intent and start a fresh challenge attempt;
   never extend an existing nonce or grant.
2. **Qualify the device.** Read pinned management configuration from protected
   inventory, never from the requesting Pod. Generate fresh verifier-owned
   SUDI and BIV nonces; perform the checks below. Both responses must identify
   the same expected device and fit the same bounded collection window. BIV does
   not carry an independent signed identity: verify it with the exact enrolled
   SUDI leaf key authenticated by the paired SUDI response.
3. **Observe and provision the exact runtime.** Under exclusive authorized
   lifecycle ownership, verify the installed archive and effective privileges,
   mounts, launcher and isolation profile. Start only the enrollment component;
   the business listener stays closed. The qualified agent key manager creates
   a volatile node key and exposes a public request for this activation through
   the guarded helper, which the provisioner reads through
   authenticated CAF from the exact application. Check the observed incarnation
   again after readback and immediately before commit.
4. **Issue a key-bound grant.** The verifier signs a short-lived record containing
   issuer audience, protocol version, attempt/binding IDs, tuple digest, node
   SPKI digest, device/activation epochs, evidence and policy digests, validity
   and one-use grant ID. The issuer obtains it over authenticated service-to-
   service transport; the agent needs only a public reference or signed copy.
   A grant is not a bearer credential: possessing it without the bound private
   key must be useless. Use distinct signing keys for grant and SVID issuance.
5. **Prove and compare the issuing key.** Authenticate the issuer against a
   pinned trust bundle supplied in the approved package/protected configuration.
   The issuer verifies the *actual* CSR signature, SPKI and expected agent ID.
   Its fresh challenge covers the issuer audience, attempt, grant, binding
   digest, exact CSR digest and deadline. The local component signs only for its
   own current node key and binding; it offers no arbitrary signing API to
   applications. Verify this proof and compare the CSR SPKI to the protected
   readback. A different CSR, substituted issuer or forwarded challenge fails.
6. **Commit once.** Revalidate current Pod, placement, policy, device epoch,
   observation deadlines and revocation state. Atomically consume the grant and
   reserve the exact node/registration ownership before signing. Fence late
   requests. Reconcile only an exactly matching committed result after a lost
   response; if its outcome cannot be proven, deny and retire that attempt.
   Never retry enrollment with a different key under the same grant.
7. **Activate workload issuance.** Create the single exact workload entry under
   the new agent parent after enrollment acknowledgment. Verify the registration
   result and local SVID/peer-policy load before reporting identity-ready or
   opening protected traffic. No wildcards or shared all-device parent.

The node and workload SVID keys are separate. Bind the node CSR during
enrollment; bind subsequent workload issuance to that authenticated node and
its one current registration. Normal leaf-key rotation does not change the
Pod identity. Node-key rotation creates an immutable successor generation,
with a new tuple digest and grant. Require fresh protected public-key readback,
proof under both the current and new node keys, and current device/runtime/policy
deadlines. Both proofs cover the old/new generation and SPKI digests, instance
digest, issuer audience, fresh nonce, attempt and deadline. The issuer atomically
switches the authorized generation using
compare-and-swap; new signing under the old generation stops at that commit.
Already issued certificates remain subject to their existing deadlines; a
revocation applies to all generations of the binding. Loss of continuity
requires fresh management enrollment. Do not silently rotate a key while
retaining an immutable old SPKI binding. None of these software keys is claimed
to reside in TAM.

The public-key readback, trusted launcher and management ownership close the
ordinary sibling/remote grant-substitution path under the stated trust model.
They do **not** prevent a malicious device OS or privileged intermediary from
relaying evidence or copying keys. Putting a CSR hash into a TAM nonce alone
does not establish residence. A stronger hardware-key binding would require a
separately supported device-local key attestation interface, not a renamed
SUDI/BIV check.

### SPIRE integration gate

For pinned SPIRE 1.16, the server
[agent API](https://github.com/spiffe/spire/blob/v1.16.0/pkg/server/api/agent/v1/service.go)
passes payload/challenge data into the NodeAttestor and signs the CSR separately.
The [plugin adapter](https://github.com/spiffe/spire/blob/v1.16.0/pkg/server/plugin/nodeattestor/v1.go)
does not expose that CSR to the attestor. Consequently a custom attestor that
checks a public key supplied only in its payload would leave a substitution
gap. Peer IP is also unsuitable with DHCP, NAT or a relaying client.

The subsequent [component tests](spiffe-agent-issuer-feasibility.md) demonstrate
that a companion CredentialComposer can compare the actual signing key against
an approved SPKI using existing APIs. It does not see CSR bytes, cap X.509
validity or provide mandatory authorization semantics. This is a smaller
key-binding control than a new NodeAttestor CSR-context API, but not the complete
enrollment contract.

Review an attestor-returned approved SPKI and absolute expiry as the minimal
upstream candidate: core validates the actual CSR, compares the key and caps
node validity. Assess required reattestation and a workload validity cap based
on the authenticated node certificate, alongside the more general mandatory
per-sign authorizer alternative. The prototype proves a local CA cap and
post-sign check; it does not implement these proposed SDK fields, a durable
grant protocol or replica fencing. A registration controller polling by itself
cannot guarantee an issuance deadline during controller failure.

An agent-side integration is also mandatory: stock SPIRE creates its node key
inside KeyManager and builds the CSR separately from the NodeAttestor payload.
The [agent node attestation path](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/attestor/node/node.go)
does not automatically make a helper-generated key its node key. Qualify an
API/KeyManager path that exposes only the actual current/pending node SPKI and
permits context-constrained enrollment/rotation proofs using that same local
key. Never export its private bytes to the controller or introduce a general
signing service for the workload. Qualify agent restart, pending-key recovery
and rotation together with the server extension; a server-only patch leaves
the design incomplete.

If this cannot be implemented and maintained without an unacceptable SPIRE
fork, stop and return the design for review. Do not substitute stock join tokens,
payload-only key checks, `x509pop`, or an unreviewed CSR-terminating proxy and
claim equivalent protection. SPIRE's
[x509pop](https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_server_nodeattestor_x509pop.md)
is useful for externally provisioned certificate possession, but does not by
itself establish this CVK device/Pod/runtime contract. The
[tpm_devid plugin](https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_agent_nodeattestor_tpm_devid.md)
requires a locally accessible TPM and provisioned LDevID; that path is not
qualified inside the tested IOx runtime.

### Runtime and delivery qualification

Current CVK app naming preserves Pod/container correlation, but reported
`ImageID` and `cisco://<app-id>` status values do not prove a running digest or
incarnation. Require a trusted adapter observation: install archive digest,
verified transform provenance, runtime ID/start generation where supported,
fresh launcher epoch and key, and effective runtime-policy digest. Distinguish
observed installed bytes from measured running code. If the device cannot
establish that relationship under exclusive management ownership, it cannot
enter this profile. A self-reported digest from the workload is insufficient.

The launcher must generate a new volatile epoch/key on every app restart and
hold business startup until enrollment; persisted app data cannot restore old
authority. Observe device reboot, app restart/reinstall and management
discontinuity conservatively. Boot PCR values can remain identical across a
reboot, so they are not a boot counter. Loss of trustworthy continuity expires
the binding and requires a fresh epoch. Native restart behavior remains a test
gate.

Use pinned, authenticated CAF HTTPS, strict file ownership/modes, fixed
app-local paths, bounded formats, readback and no redirect/auth downgrade.
Normal deployments require a valid name-checked TLS certificate; the pilot's
independently obtained no-SAN leaf pin is an explicitly scoped legacy profile,
not general trust-on-first-use. Do not distribute secrets through package
archives, HTTP staging, flash, environment variables, CLI arguments or logs.
The proposed key-bound protocol needs no long-lived delivered bearer secret.

CAF listing-before-upload is not atomic against an administrator or app
replacement. Lifecycle fencing and before/after incarnation checks are
mandatory. Unknown mutation outcomes quarantine the attempt; refresh and retry
only explicitly safe reads. Use authenticated, atomic local installation for
public grant/config updates and clean only owned files. The pilot did not prove
atomic remote publication or secure erasure; qualify those requirements instead
of assuming them from successful private file delivery.

## TAM, SUDI and PCR verification policy

The first profile is limited to the captured C9300-24UX/IOS XE 17.18.01 format.
Pin supported evidence versions and algorithms; unknown models/releases or
formats need separate qualification. The
[Cisco BIV guide](https://www.cisco.com/c/en/us/td/docs/switches/lan/catalyst9300/software/release/17-18/configuration_guide/sys_mgmt/b_1718_sys_mgmt_9300_cg/boot_integrity_visibility.html)
and [pinned verifier reference](https://github.com/CiscoDevNet/verifybiv-tool/blob/9dc31dd166f150cd7ab129f98212a2c510fdba2d/VerifySignature.py)
describe the evidence format; the local
[verification record](evidence/spiffe-feasibility-2026-12-06/attestation-followup/README.md)
records what was actually checked.

The verifier must:

- Start from independently provisioned Cisco root/intermediate pins and
  inventory ownership; never trust a root embedded in the response. Validate
  the exact chain, certificate time, key usage/constraints, signature algorithms
  and every required revocation result. Match expected PID/serial privately and
  the enrolled SUDI public identity. Changing a CiscoDevice name is not RMA.
- Generate two independent unpredictable uint64 nonces supported by the CLI,
  with collision/reuse checks and a durable attempt record. An outer 256-bit
  transaction challenge binds the whole enrollment. Limit challenges per device;
  the 64-bit platform format is not a full-strength generic enrollment token.
- Accept a response only for its outstanding purpose, expected device and
  deadline. Consume the pair atomically, reject duplicates or cross-attempt
  mixing, and preserve replay state across leader failover. A valid archived
  signature is not fresh evidence.
- For this version-1 profile, verify RSA-2048/SHA256 signatures over the exact
  encoded nonce/version/certificate or PCR fields. Recompute PCR0 from Boot0
  then bootloader, and PCR8 from the ordered OS measurements using the qualified
  extend algorithm. Reject malformed, missing, duplicate, reordered or extra
  measurements. No SHA1 evidence-signature fallback or clock rollback.
  Verify the BIV signature using the exact enrolled SUDI leaf public key. PCR
  replay authenticates ordered measurement bytes, not the CLI's filenames,
  release strings or other unsigned descriptive labels.
- Match the complete measured layout against the approved SKU/release policy,
  including Boot0/bootloader compatibility and the exact expected package set.
  KGV is a measurement catalog, not by itself a complete boot manifest. Its
  eight OS package entries do not automatically require eight measurements;
  define required coverage in the separately approved platform profile. The
  pilot measures seven, with LNI's conditional inclusion still unqualified.
  Nine individual hash hits do not establish completeness. The
  [reference-matcher assessment](evidence/spiffe-feasibility-2026-12-08/kgv-qualification/design-review.md#lni-catalog-matching-is-not-a-complete-boot-policy)
  distinguishes the published matching contract from this stronger requirement.

Report separate `DeviceEvidenceAuthentic`, `DeviceRevocationValid`,
`BootReferenceQualified` and `BootPolicyApproved` conditions. A valid SUDI
chain proves an identity under its issuer; it does not prove operator ownership
without the protected inventory association. BIV verifies measured boot values,
not a generic TPM2 quote/event log, application package signature, runtime
container digest or absence of post-boot compromise.

## KGV trust, freshness and revocation

Keep three revocation domains separate: device SUDI/issuer certificates, KGV
publisher/issuer certificates, and CVK workload/agent authorization. A green
result in one does not satisfy the others. Pin each chain independently and
record the policy decision and exact evidence digests.

### Reference ingestion and software approval

Fetch only operator-approved Cisco publication/PKI locations over validated
transport, with bounded downloads/archive extraction and no execution of bundled
scripts. Verify the detached signature, exact publisher chain, allowed signing
purpose, validity and revocation before considering the JSON trusted. Retain the
original signed bytes, signature/certificate digests and validation results.
Cisco's [Trust Center downloads](https://www.cisco.com/c/en/us/about/trust-center/downloads.html)
and [PKI repository](https://www.cisco.com/security/pki/) are source locations,
not automatic enrollment authorization.

A separate security-admin approval creates a signed immutable release policy:
monotonic policy revision, predecessor digest, source bundle digest, approved
platform/release/boot chain, complete ordered measurement layout, validity,
revocation-status requirements and minimum permitted software revision.
Compare BIV measurements with `biv_hash`, not archive download checksums.
Membership in Cisco KGV establishes a known published value; vulnerability,
compatibility and rollout approval remain operator decisions.

Persist highest accepted policy revision and reference provenance outside
ordinary controller cache. Refuse rollback, same-revision/different-content,
unexpected signer changes and trust-root substitution. Do not infer a trusted
monotonic sequence from a download filename or wall-clock timestamp. A deliberate
rollback requires a newly signed *higher* policy revision and security review.
Restoring state from backup must recover these counters/tombstones before any
issuance. A new approved snapshot replaces a policy atomically; it never silently
widens all device eligibility.

### Revocation decisions and outage behavior

Accept a correctly scoped, signed, current CRL or an authorized signed OCSP
response for each required certificate. Check issuer/CertID, distribution scope,
responder authorization, `thisUpdate`, `nextUpdate` when present, and policy
maximum age; reject incomplete/unsupported delta or indirect CRLs. For OCSP with
no `nextUpdate`, require an explicit maximum age. A fresh HTTP fetch of the same
old CRL does not refresh its signed status time. These checks follow the status
and freshness model in [RFC 6960](https://www.rfc-editor.org/rfc/rfc6960.html)
and [RFC 5280](https://www.rfc-editor.org/rfc/rfc5280.html).

Track highest authenticated CRL number per issuer and distribution scope and
reject rollback; also reject signed-time regression or same-number/different-
content responses. Preserve newer authenticated revocations even when an older
still-time-valid good response is presented. Record `fetchedAt`, signed
`thisUpdate`/`nextUpdate` and effective expiry separately; OCSP `producedAt` is
not a replacement for the certificate status time.

| Observed state | Enrollment, renewal and reference action |
| --- | --- |
| Valid signature/chain and acceptable current status | Eligible for the remaining policy checks; not automatic software approval. |
| Endpoint unavailable, but previously validated status and approved reference remain within every deadline | Continue only within the pre-existing bounds, report degraded refresh health and retry with backoff. Do not extend validity from a failed fetch. |
| Unknown status, stale/expired status, no acceptable cache, or untrusted time | Deny new enrollment and renewal; existing credentials/sessions expire under the limits below. Mark unqualified, not revoked. |
| Authenticated revocation or emergency deny | Immediately invalidate affected grants/bindings, ban affected agents, withdraw registrations and notify peer enforcement. A cached good response cannot override a newer authenticated revocation. |
| Signature/chain failure, wrong signer, reference rollback or measurement mismatch | Deny and quarantine affected attempts; preserve evidence for review. No automatic fallback profile. |

For issuer/publisher revocation, index all approved snapshots and device/binding
records by signer and chain. Revocation of the KGV signer invalidates dependent
software approvals by default, including older downloads: no trusted signing
timestamp was established. Any historical-validation exception needs a separate
reviewed archival policy. Device SUDI revocation affects that device's bindings;
intermediate compromise affects the whole corresponding enrollment population.
Revocation of a workload policy affects only its bindings. Preserve tombstones
so a restart or restored cache cannot reauthorize them.

Root trust is managed by explicit pin removal/emergency policy; do not pretend
a root can establish its own non-revocation. Rotate intermediate/root pins using
a reviewed overlap, fresh policy revision and revalidation of dependents.
An operator emergency deny always wins over cached reference/status material.

### Proposed conservative defaults

These are reviewable policy choices, not measured availability guarantees or
current implementation. Resource, API rate and renewal tests may require a new
approved profile; implementations must not silently lengthen them.

| Control | Initial proposal |
| --- | --- |
| Enrollment attempt, SUDI/BIV collection and one-use grant | Maximum 120 seconds; grant cannot outlive its attempt or any evidence/policy deadline. |
| Accepted clock uncertainty | At most 30 seconds; shorten effective deadlines by the safety margin. Unknown/skewed time blocks issuance. |
| Device boot re-attestation | Every 15 minutes, plus before new enrollment and after any upgrade, reboot/continuity loss, inventory/pin or policy change. |
| Runtime/placement observation | Refresh within 30 seconds while active; unknown continuity immediately stops lease extension. |
| Authorization lease | At most five minutes, refresh every minute only with current placement/runtime and all device/reference deadlines; enforced by the issuer, not only a reconciler timer. |
| Node and workload X.509-SVIDs | Maximum five minutes, also capped by the current authorization/evidence deadlines; shorten validity by the clock safety margin. Capacity-test rotation against that effective lifetime. |
| Protected connection/session | Reauthenticate or close by the earlier of certificate expiry and five minutes; test server-side enforcement and resumed sessions. |
| Revocation retrieval | Refresh at least every hour and before uncached enrollment, with bounded jitter/backoff; cache never extends signed validity. |
| Signed status maximum age | OCSP: 24 hours; leaf/intermediate issuer CRL: seven days, capped by `nextUpdate`. No configured freshness policy means no authorization. |
| Approved reference policy | At most seven days before reapproval, with continuous signer-status validity and emergency withdrawal. No expiry extension during outage. |

The proposed CRL age is deliberately stricter than merely accepting a long
`nextUpdate`. The pilot's ACT2 CRL dated 2022 and the annual root-issued lists
do not establish this seven-day detection objective, even where their supplied
validity checks passed. Obtain a usable status service or explicitly review a
per-issuer publication-cadence profile and its longer revocation exposure before
enabling it. Do not report the stricter policy as passed by the existing tests.

The observed KGV publisher issuer CRL expired on **19 December 2018**; OCSP
returned HTTP 503. It has no qualifying cached-good status, so the proposed
strict profile rejects it now. That says nothing about whether the key is
actually revoked. See the [retained KGV assessment](evidence/spiffe-feasibility-2026-12-06/attestation-followup/kgv.json).

If the publisher cannot supply acceptable status, an **explicit, separate
operator-approved-reference profile** may be assessed. It requires independently
verified software provenance and an operator-signed exact measurement policy,
two-person approval, named devices/releases, audit reason, and a maximum
24-hour exception with no automatic renewal. Re-signing the same unqualified
Cisco JSON is not independent verification. Its status must say operator
approval with Cisco publisher revocation unknown, never Cisco-KGV-qualified.
It cannot override known revocation, bad signatures, device mismatch, incomplete
measurements, failed key binding or lack of private delivery. It is not enabled
by default and is not an automatic outage fallback.

Independent provenance must establish the mapping from the approved artifacts
to the exact BIV measurement values and layout, not merely the image download's
checksum. Never learn an allowlist from the device currently requesting
admission. If that independent mapping is unavailable, the operator-reference
route also remains blocked.

## Lifecycle, failure and recovery

Use explicit states: `Requested -> Authorized -> DeviceVerified ->
RuntimeVerified -> GrantIssued -> Enrolled -> Active`. Any failed or stale gate
leads to `Quarantined`; deletion/policy withdrawal leads to `Revoking -> Retired`.
`Active` requires all conditions and the issuer lease, not merely an app's
RUNNING status. All transitions carry observed object revisions and fencing
epochs. A Kubernetes Lease alone does not stop a stale process issuing remote
commands; protected device mutations must pass an enforcing provisioner boundary
or independently revoked/scoped credentials. Initial profiles must reject
deployments where this cannot be ensured.

| Event | Required action |
| --- | --- |
| Pod/namespace/SA/profile recreation or placement change | Revoke old binding and enrollment grant; new UIDs require new authorization. Never adopt by name. |
| App restart/reinstall, reused app ID, agent key loss | Close business traffic, create a new activation/key/binding epoch and re-observe through management. No persisted grant replay. |
| Device reboot, firmware change, management continuity loss | Suspend lease extensions; re-attest boot and re-observe every affected runtime before renewal. Same PCRs do not restore continuity. |
| RMA, SUDI key/certificate or management pin change | Retire the device enrollment epoch; independent inventory approval and new pins; re-enroll workloads. Respect existing write-once physical identity and managed Node UID constraints: RMA requires replacement records, not in-place identity rewriting. No automatic replacement based on matching hostname/IP. |
| Leader/worker restart or partial remote timeout | Reconcile exact owned state using durable compare-and-swap; unknown outcome remains quarantined. No blind upload/start/registration retries. |
| Worker replacement with proven app continuity | Reauthorize the new writer and reject the former worker's credentials. Preserve the active application binding and keys; do not restart the app solely because its CVK worker changed. |
| Pod deletion or policy revocation | Stop issuance first, ban/withdraw issuer state, close or deny protected traffic, then remove only owned local state. Retain a cleanup tombstone while device is unreachable. |
| Issuer, verifier, Kubernetes or revocation outage | No lease extension without valid evidence. Existing SVIDs/sessions only to their effective deadlines; no plaintext fallback or disruption to unrelated CVK control. |
| Feature disable or rollback | Stop new enrollment; retain enforcement and revocation/cleanup until all opted-in workloads are retired or explicitly migrated. Fence older workers from redeploying them unprotected. |

Registration deletion does not revoke a certificate already copied out, and
closing the local Workload API does not terminate a remote TLS session. The
issuer lease and certificate cap bound *new* issuance; the peer's expiry/session
policy bounds continued use. Fast incident response additionally pushes a deny
to controlled peers. Shared service IDs cannot selectively deny one replica.
Report measured detection, propagation and residual validity separately; do
not advertise instant revocation or a bound that omits cache/session behavior.

The residual exposure is detection/authoritative-status delay plus the remaining
authorization/certificate lifetime and enforced session-close delay. A five-
minute SVID does not imply five-minute detection of a compromised publisher
whose accepted status can be seven days old. Test and publish those separate
bounds; the clock margin is a subtraction from validity, not an outage grace.

For firmware upgrades, approve the new reference policy first, drain protected
workloads under existing maintenance coordination, and invalidate their old
epochs. Admit the new state only after post-upgrade verification. Failed
upgrades follow existing device recovery procedures; identity controllers do
not clear or rename maintenance leases.

## Observability and protected audit

Publish distinct conditions for evidence authenticity, revocation freshness,
boot-reference qualification, boot approval, runtime binding, enrollment,
workload authorization and protected-traffic readiness. An unavailable publisher
status service is an operational failure, not evidence that the device is
malicious. Preserve the difference between stale, revoked, mismatched and
unsupported states in bounded reason codes.

Proposed metrics cover enrollment/renewal outcomes, stage latency, stale-binding
count, status-refresh failures, reference expiry, revocation propagation and
cleanup backlog. Use bounded platform/stage/reason labels. Never put Pod UIDs,
serials, SPIFFE URIs, key/certificate fingerprints or device addresses in every
time series.

Access-controlled audit events join cluster, CiscoDevice UID, virtual Node UID,
Pod UID, container, runtime epoch, binding/profile revision, evidence/reference
digests and issuer entry. Record certificate/public-key fingerprints only when
needed for issuance investigation, with explicit retention and access control.
Exclude raw SUDI certificates/serials, private keys, SVID PEM, tokens, private
bootstrap files and unredacted command output from normal logs/events.

Vendor-neutral OpenTelemetry correlation may attach approved nonsecret resource
identifiers. The receiving endpoint must distinguish an authenticated TLS peer
identity from a producer-supplied attribute. A collector authenticating its own
export does not attest every producer. Device workload security, worker metrics
authentication and collector transport remain separate integrations.

## Implementation sequence after design approval

| Proposed focused change | Required exit evidence |
| --- | --- |
| 1. Agent/issuer binding and expiry feasibility | Demonstrate the CSR-substitution failure of a payload-only design; review a maintainable agent KeyManager/context and issuer/API solution, node-key rotation, per-signing authorization deadline and cache behavior. If unsolved, stop. No device feature enablement. |
| 2. Optional contract and authorization | Feature gate, protected profile/device/binding records, UID invariants, profile-use authorization and stale-worker fencing. Disabled behavior unchanged; unsupported requests denied before device deployment. |
| 3. Verifier and reference policy | Port qualified SUDI/PCR checks into a hardened bounded service, durable challenges, signed-policy ingestion and revocation state machine. Resolve reference completeness and status freshness; retain explicit unqualified results until then. |
| 4. Protected provisioning and issuer adapter | Direct runtime/artifact observation, volatile launcher key, CAF public-request readback, key-bound grants and exact registration ownership. Fault-injection and concurrent-reconciler tests pass before hardware use. |
| 5. Native workload security qualification | A real CVK-created IOS XE application and hostile sibling; mTLS peer policy, three rotations, restart/reboot, firmware/reference changes, deletion and outage tests. Measure resource/renewal cost and revocation bounds. |
| 6. Operations and additional platforms | Incident/rollback runbooks, dashboards and audited enablement. Qualify Standard/Managed separately and NX-OS on its own target; never inherit IOS XE qualification. |

Do not combine these changes with the December telemetry patch or describe
optional SPIFFE security as production-ready in that release. The immediate
deliverable is this reviewed contract; the first subsequent technical change
should resolve the issuer key/expiry gate before adding user-facing enablement.

## Acceptance and adversarial test matrix

| Area | Required negative and recovery cases |
| --- | --- |
| Enrollment/key proof | Copied grant without key; valid proof plus different actual CSR; wrong audience; proof relay to another attempt/device; expired/reused nonce/grant; two concurrent consumers; crash between consume/sign/ack; restore from stale state. |
| Device and boot | Wrong SUDI device/chain, swapped SUDI/BIV pair, bad key usage, appended trust anchor, mutated signature/PCR, reordered/missing/extra measurements, wrong SKU/firmware, old capture, repeated-PCR reboot and clock skew. |
| Reference/revocation | Tampered bundle; signer change; CRL/OCSP wrong scope, stale/unknown/revoked; outage with/without valid cache; conflicting good/revoked; root removal; policy rollback; same version/new bytes; incomplete seven-of-eight package policy; operator exception expiry. |
| Kubernetes/runtime | Copied labels or app ID; same-name/new-UID Pod/device/SA; namespace deletion/recreation; self-granted tenant wildcard role; forged owner/profile use; stale placement; replaced archive; mutable tag; stale worker; worker rollout with app continuity; lost lifecycle ownership; app-data copy; runtime restart with reused name; unauthorized sibling socket/file access. |
| Issuance and traffic | Own-only SVID, distinct replica keys, three rotations, node-key rotation/loss, no arbitrary parent/URI, lease expiry while controller is down, cached/new fetch after withdrawal, wrong/expired peer, wrong bundle, resumed/long-lived session, plaintext/direct-IP bypass. |
| Compatibility/operations | Feature off and no-profile behavior; unsupported runtime/mode; upgrade/downgrade; device outage and bounded cleanup; unrelated apps/maintenance leases preserved; actual worker-credential denial for issuer/signing access; sanitized audit; native CPU/memory, renewal throughput and deadline enforcement. |

Unit/contract tests establish parser, policy and state-machine behavior; they do
not replace native platform proof. Retain failed observations and separate
cryptographic verification, policy approval and traffic enforcement results.

## Decisions requested in design review

Review the per-app trust boundary and single-container package scope; the
issuer/API integration cost; the proposed renewal/revocation deadlines; the
owner of inventory, reference and incident policy; and whether a shared service
ID or an instance ID is required by receiving services. Treat an operator
reference exception as a separate explicit decision. Keep implementation gated
until those choices and the first issuer feasibility gate are assessed.
