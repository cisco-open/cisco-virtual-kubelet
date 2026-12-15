# Optional SPIFFE product integration

The optional SPIFFE integration now includes identity contracts, selection
guards, protected record schemas, a durable local transaction store, and a
Kubernetes worker-authentication adapter for the in-process fake boundary.
The contract slice is PR #230; protected records are PR #231. This storage and
authentication slice builds on #231's tested commit `3bf5e83f`.
The implementation sequence and remaining gates
are recorded below so review does not depend on the separate feasibility branch.
It does not issue SVIDs, deploy an authority, attest devices, or enable protected
application startup. The existing lab implementation remains separate.

## Operator behavior in this release

Ordinary Pods retain their current deployment and reconciliation behavior.
The default installation adds no issuer credentials, token projections, CA calls,
device policy changes, private credential writes, CRDs or RBAC grants. Separate
qualification-only identity CRDs, RBAC and native admission policies live in
`config/identity/`; they are not installed by Helm or enabled by a runtime flag.

`workloadIdentity.enabled: false` is the Helm default. `true` is rejected by both
the values schema and template validation. Default rendered resources remain
byte-for-byte identical to the landing base. The runtime flag
`--enable-workload-identity` and environment variable
`CISCO_VK_ENABLE_WORKLOAD_IDENTITY` also default to false. Enabling either fails
before worker or manager startup. An explicitly supplied flag takes precedence
over the environment; malformed environment booleans fail startup.

The reserved Pod annotation namespace is `workload-identity.cisco.vk/`, with
`workload-identity.cisco.vk/profile` reserved for future profile selection.
Every annotation in this namespace is rejected for forward operation, including
an empty profile, unknown key, copied profile or caller-provided identity.
A profile name never grants entitlement or supplies an authoritative SPIFFE ID.
Do not add these annotations to workloads yet.

The provider guards create, update and status-driven recovery. The IOS XE driver
also guards its direct deployment, transformation and start/reconciliation paths.
Selected inventory entries cannot become Ready through a status callback.
Deletion remains available for exact-UID cleanup. Existing app locators,
reconciler targeting, device coordination keys and Lease families are unchanged.

The default installation still uses worker-local guards, not cluster admission
or tenant isolation. The optional qualification manifests add API policies that
close reserved selection and the enrollment token audience, seal a test namespace
against worker mutations/CONNECT, and restrict immutable record writers. They
are tested against a disposable Kubernetes 1.35 API server, including workers
with extra test-only grants. These fixtures do not authorize a production issuer.
Adding a selector to an
already-running ordinary Pod does not stop that application or cancel an operation
admitted before the annotation changed. The guard clears stale Ready status but
does not retroactively protect the workload. Until the protected lifecycle exists,
keep all identity selection disabled. No driver advertises protected lifecycle
support.

[Protected records and fake authorization](spiffe-protected-records.md) describes
the new records, exact caller/placement/key checks, retained generation fences,
and the distinction between CRD observations and transaction authority. The
[durable authority and worker-authentication slice](spiffe-durable-authority.md)
builds on PR #231 (`3bf5e83f`): a local bbolt store retains transaction state across
process restart, and TokenReview plus live object pins authenticate explicitly
approved Standard workers. Neither component is wired into product startup.
An authority service, protected worker/token delivery, automated approved intent,
and a real verifier/issuer remain gates. The memory store remains test-only.
Existing workers can read Secrets cluster-wide, so the protected test namespace
must never be treated as isolation for issuer keys or credentials.

## Internal contract

`internal/workloadidentity` defines a versioned, pure contract for reviewed
profiles and immutable workload bindings. Display names are excluded from the binding; it carries object UIDs instead. Bindings distinguish the device, virtual Node, Kubernetes
workload, approved artifact/configuration, activation/runtime/process instance,
CSR and public key, and the absolute authorization deadline. A full profile
digest also freezes peer policy and validity limits, even if a supplied profile
changes without advancing its revision.

The initial internal schema accepts canonical lowercase UUIDs, container index
zero, exact ASCII SPIFFE IDs with a nonempty segmented path, and sorted unique
peer sets. These deliberately narrow shapes are not a general SPIFFE URI parser.

Strict decoding and deterministic encoding make ambiguous, unknown or duplicate
fields and identity substitution testable before introducing a transport or
persistent API. This is a CVK-specific encoding contract, not a generic JSON
canonicalization standard. Shape validation is not authorization, attestation,
signature verification, freshness proof, or a durable replay fence. The optional
driver capability is separate from the mandatory platform interface and must
not be used as evidence of entitlement.

## Next focused changes

1. Construct the protected authority service around the qualified local store and
   authentication adapter. Resolve live, coherent workload intent and populate
   reviewed worker approvals without trusting request labels. Qualify persistent
   volume lifecycle, recovery operations, worker mutation/exec restrictions,
   enrollment token delivery and authority secret isolation before opening
   selection. The local store is single-writer, not an HA or rollback-proof ledger;
   the CRD status fields remain observations rather than transaction authority.
2. Wire a complete IOS XE lifecycle using a fake authority and helper. Cover
   bootstrap-only start, cached/fallback install, status recovery, worker/runtime
   restart, Pod replacement and deletion without exposing an unprotected business
   process or marking identity unavailable workloads Ready.
3. Qualify the package/helper and pinned CAF transport, then the external
   TAM/PCR/SUDI/KGV verifier and constrained CA adapter. Retain the approved-key,
   exact-identity, generation and absolute-expiry contract. The direct issuer
   remains replaceable by a later SPIRE adapter meeting those same requirements.
4. Complete renewal capacity, scheduling and lifecycle qualification with real
   CVK-created Pods before opt-in release enablement. The earlier full-hour soak
   remains unqualified; component tests do not close that availability gap.

The initial enablement target remains one reviewed IOS XE platform/profile,
manager-created Standard workers, and one container per Pod. Managed topology,
aggregator, standalone configurations without protected device/Node identities,
other platforms, multi-container Pods, federation and JWT-SVIDs require separate
qualification. Publisher revocation freshness, LNI measurement coverage and the
broader device-administrator trust boundary remain explicit policy decisions.

## Validation

The first PR records unit/race, chart, binary and device-selection checks alongside
this document. Validation on `10.1.1.1` for that first slice means proving an
explicit identity request is rejected before device mutation, with trusted CAF
inventory readback. It is not a successful enrollment, renewal or mTLS claim.

[Recorded results](evidence/spiffe-product-2026-12-09/README.md) include source hashes
and the exact scope of the device check. The protected-record slice makes no new
physical device or enrollment claim; its [qualification results](evidence/spiffe-records-2026-12-09/README.md)
cover the API and fake boundary. The subsequent [storage/authentication results](evidence/spiffe-durable-2026-12-09/README.md)
add real TokenReview and disk/process recovery checks. To rerun offline and isolated API checks:

```sh
go test -race -count=1 ./api/identity/v1alpha1 ./internal/workloadidentity/... ./internal/drivers ./internal/drivers/iosxe ./internal/provider ./cmd/cisco-vk
go vet ./api/identity/v1alpha1 ./internal/workloadidentity/... ./internal/drivers ./internal/drivers/iosxe ./internal/provider ./cmd/cisco-vk
python3 charts/cisco-virtual-kubelet/tests/workload-identity-render-test.py
USE_EXISTING_CLUSTER=false KUBEBUILDER_ASSETS="$(setup-envtest use 1.35.0 -p path)" \
  go test -race -tags envtest -count=1 ./internal/provider -run '^TestEnvtest_WorkloadIdentity'
USE_EXISTING_CLUSTER=false KUBEBUILDER_ASSETS="$(setup-envtest use 1.35.0 -p path)" \
  go test -race -tags envtest -count=1 ./internal/workloadidentity/qualification
```

The read-only physical negative test is explicitly opt-in and lab-tagged:

```sh
CVK_RUN_WORKLOAD_IDENTITY_DEVICE=1 \
CVK_WORKLOAD_IDENTITY_DEVICE_PROFILE=/private/path/device-profile.json \
  go test -race -tags lab -count=1 ./internal/drivers/iosxe \
  -run '^TestWorkloadIdentityDeviceSelectionGuard$'
```

Its mode-0600 profile supplies `address`, `username`, `password`, `caFile` and
`leafSHA256`, with prior independently trusted certificate material for the
qualified target. Never commit that profile. The test only allows the fixed
operational inventory GET; an independent transport guard blocks any mutation.
