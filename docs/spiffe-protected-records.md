# Protected identity records and fake authorization

This slice implements the storage envelopes and authorization model needed before
CVK can enable optional SPIFFE. It depends on PR #230 and keeps every runtime and
Helm enablement gate closed. There is no listener, controller, signer, SVID, private
key, device mutation or protected workload startup in this change.

The subsequent [durable authority and worker-authentication slice](spiffe-durable-authority.md)
adds an optional local persistent store and real TokenReview adapter. The behavior
below describes the original record/fake slice; its memory-store limitations do
not describe the new durable backend. Product enablement remains closed.

## Record ownership and retention

Four cluster-scoped `identity.cisco.vk/v1alpha1` records are generated separately
under `config/identity/crds/`. They never enter the default `config/crd/` or chart
CRDs. Their specs are immutable; status updates use Kubernetes resource-version
conflicts and irreversible revocation or generation-phase validation.

| Record | Reserved writer | Contents |
| --- | --- | --- |
| `DeviceIdentityEnrollment` | Identity administrator | Cluster/device/Node UIDs, enrollment epoch, reviewed platform, management trust, SUDI and reference-policy digests |
| `WorkloadIdentityProfile` | Identity administrator | Namespace/ServiceAccount UIDs, SPIFFE ID, artifact/configuration digests, peer policy and TTL cap |
| `WorkloadIdentityBinding` | Fake authority | Actual profile/enrollment name+UID references, canonical binding JSON and digest |
| `WorkloadIdentityGeneration` | Fake authority | Workload-stream digest, generation, binding reference/digest and observed phase |

The profile's logical identity comes from its API-assigned UID after creation.
Its spec cannot nominate another object's UID. Binding readers strictly decode
and re-hash canonical contract bytes, then compare actual record UIDs; names alone
cannot authorize a replacement. Enrollment digests are administrator intent, not
proof of TAM/PCR/SUDI authenticity, KGV revocation status or live runtime identity.
The runtime validation is deliberately stricter than the CRD shape schema.

Native admission requires exactly the retention finalizer and forbids owner
references, main-resource rewrites and deletion. CRD status handling strips
metadata changes before validation; the test verifies the stored metadata stays
unchanged. Admission also checks the protected envelope. There is no retirement
controller in this slice.
Records remain cluster-scoped when workload namespaces terminate; full namespace
controller garbage collection/recreation is not exercised by envtest.

Generation status starts at `reserved`, then `sign-requested`, then `accepted` or
`uncertain`, with irreversible `revoked` transitions. These status fields are
observations. They do not implement a multi-object atomic issuance ledger, resolve
an uncertain CA result, or authorize a next generation.

## Optional API qualification boundary

`config/identity/rbac.yaml` and `admission.yaml` are isolated qualification fixtures
for Kubernetes 1.35. They are never automatically installed. The fixture reserves
`cvk-identity-system` and two ServiceAccounts: `cvk-identity-admin` and
`cvk-identity-fake-authority`, both with token automount disabled. No authority Pod,
Secret or TokenReview permission is provided by the base manifests. The separate
`worker-auth-rbac.yaml` extension grants the existing fake-authority account
TokenReview creation and read-only ReplicaSet/Deployment access for adapter
qualification; it grants no token minting or workload mutation.

The four fail-closed native policies restrict record writers, protect the reserved
namespace/RBAC against worker mutations and CONNECT, reject reserved Pod identity
annotations (including empty or unknown keys), and close minting/projection of the
`cvk-workload-identity` token audience. Pod status cannot inject, remove or change
identity selection; ordinary Pod lifecycle and selected-Pod deletion remain
available. A pre-existing operation is not cancelled by installing a policy.

The safest qualification entry point is the isolated envtest suite, which creates
and stops its own API server/etcd and never selects an existing kubeconfig:

Install the project's Go toolchain, `setup-envtest` v0.25.2 and Helm first; Helm is
needed to test the actual rendered Standard-worker role. CI pins Helm 3.21.4.

```sh
USE_EXISTING_CLUSTER=false KUBEBUILDER_ASSETS="$(setup-envtest use 1.35.0 -p path)" \
  go test -race -tags envtest -count=1 ./internal/workloadidentity/qualification
```

For separate review in a disposable Kubernetes 1.35 cluster only, install the four
CRDs, then `rbac.yaml`, then `admission.yaml`. Do not give workloads access during
bootstrap: policy informer readiness must be proven with authorized positive
controls and named-policy negative requests, as the test suite does. A successful
apply alone does not prove enforcement. The sealed namespace intentionally does
not support normal production controllers, token bootstrap or authority scheduling.
Destroy the disposable cluster after qualification; a production record-retirement
protocol is still to be designed.

Cluster and impersonation administrators remain trusted. API admission does not
protect GET/list responses. The actual default Standard-worker role can read
Secrets cluster-wide, so this namespace is **not an issuer-key security boundary**.
No issuer credential may be placed here based on these tests. The fake-authority
role itself has no Secret, exec, token creation or impersonation grants.

## Fake authorization and transaction model

`internal/workloadidentity/authority` is an in-process model with explicitly
injected authentication and resolution fixtures. A request contains only a
binding name+UID, an opaque credential and CSR bytes. It cannot provide entitlement,
the authoritative SPIFFE ID, a verification verdict, stream key or deadline.

Every reservation, signing transition and simulated acceptance independently
checks a recent authenticated, Pod-bound worker identity with the dedicated
audience, exact worker namespace/ServiceAccount/Pod/owner UIDs, approved revision,
Standard mode and device/Node targeting. The resolver must return a coherent
owned snapshot of protected records, live workload/worker placement, explicit
profile entitlement and independent simulated verifier evidence. Replacement,
revocation, stale snapshots and runtime/process/activation changes fail closed.

CSR validation requires a valid P-256 proof of possession, empty subject, exactly
one raw URI SAN equal to the protected SPIFFE ID, no other claims/extensions, and
the exact approved CSR and SPKI hashes. The fake result is data, never a
certificate. It must match that binding/key/identity and cannot extend the
absolute authorized expiry. Freshness/expiry is rechecked inside the store lock.
`Issue` always returns `WorkloadIdentityUnavailable` and no credential bytes.

The shared `MemoryStore` uses compare-and-swap revisions and retains generations
under cluster UID + Pod UID + container index. A new binding record, key, device
placement or runtime for the same Pod cannot escape a spent or unresolved attempt.
Concurrent reservation/signing has one winner. Possible issuance is sticky:
revoking a `sign-requested` or `uncertain` attempt does not release its fence.
There is deliberately no uncertainty-reconciliation API yet. Test-only revocation
and uncertainty controls are privileged harness operations, not workload endpoints.

Sharing this store across fake instances tests reconstruction while memory
survives. Destroying the process loses it. No durable process-crash recovery,
distributed transaction, TokenReview transport, live Kubernetes/device resolver,
external verifier or CA behavior is claimed. These remain review gates before
protected lifecycle wiring and any real issuance.

## Validation and next integration gate

The [recorded qualification](evidence/spiffe-records-2026-12-09/README.md) covers
negative and concurrent fake tests plus a real disposable API server using the
actual rendered Standard-worker role. An additional adversarial identity receives
test-only broad grants so exact named-policy denials cannot be mistaken for RBAC
failures. Positive controls prove authorized record creation/status transitions,
ordinary Pod operations and non-enrollment token requests still work.

The next focused change is a durable authority transaction boundary with real
caller authentication and coherent protected-intent resolution. Opening selection,
issuing tokens, adding a helper, deploying issuer credentials or contacting a CA
requires that review and the fake-backed IOS XE lifecycle tests described in the
[integration plan](spiffe-product-integration.md). No new physical-device tests or
enrollment/renewal/mTLS claims are made by this slice.
