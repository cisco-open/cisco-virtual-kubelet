# Durable authority state and worker authentication

This slice builds on PR #231's protected records and fake authorization boundary.
It adds a real local transaction store and a Kubernetes authentication adapter,
while keeping SPIFFE disabled by default and unavailable to runtime enablement.
There is no authority Deployment/listener, token projection, CA client or real
issuance path. The default Helm installation is unchanged.

## Durable transaction state

`authority.CreateDurableStore` initializes a new bbolt database;
`authority.OpenDurableStore` opens an existing database only. Both require an
independently retained store UUID, a private directory and a bounded lock timeout.
The file must be a regular, non-symlink, owner-only `0600` file in an owned `0700`
directory. A process holds the exclusive writer lock until it closes the store.
Sync is enabled; successful mutation handles are returned only after commit.

Each workload stream retains its current compare-and-swap revision and every
generation's binding/worker identity, expiry, phase, known result and unresolved
signing flag. Stream identity still derives from cluster UID, Pod UID and container
index; replacing a binding, key, device or runtime cannot reset it. Per-record
checksums and an opening consistency scan reject malformed, inconsistent or
unsupported state. The API has no delete, reset, import or migration operation.
Public errors do not include filesystem paths or stored contents.

Reserve, signing and acceptance use the same transitions as the memory model.
An unresolved signing attempt stays fenced after revocation and process restart.
Authorization freshness, expiry and cancellation are checked around storage
operations; a delayed commit never returns a successful permission after its
authorization has expired. Write errors disable further use of that store handle
until close and a validated reopen.

An `accepted` record means the exact bounded result was known. It does **not**
mean a credential may now be delivered. If acceptance commits but its response
is late or lost, reopening may find the accepted result; if the commit did not
take effect, it finds the prior signing fence. The first is a known outcome, the
second unresolved. Any future real delivery must freshly authorize and check
expiry. `Fake.Issue` continues to return unavailable in every phase.

This backend supports one authority process on a trusted local Unix filesystem;
unsupported ownership platforms fail closed. It
does not provide HA, NFS/shared-filesystem qualification, encryption, protection
against a storage administrator, rollback-resistant backup restore, or recovery
from a lost disk. A copied/old database is not a safe failover mechanism. Missing,
truncated, mismatched or corrupt stores must stop authority startup; do not fall
back to `CreateDurableStore` or `MemoryStore`. Initial creation and any recovery
require a separately reviewed operational protocol before service deployment.
The store UUID detects the wrong store, not rollback of the right store.

Database contents are public identity metadata and result digests. Bearer tokens,
CSRs, SVIDs, trust bundles and private keys are never stored. CRD generation phases
remain observations and are not a second transaction ledger.

## Worker authentication

`workerauth.NewAuthenticator` constructs uncached Kubernetes clients from a
trusted HTTPS configuration and an immutable `StaticApprovals` registry. It
requires TLS verification and refuses custom transports that could bypass it.
The entire operation is bounded to five seconds; API errors, unavailable objects,
expiry and uncertain identity all fail closed without a cached authorization.

The adapter reviews the exact incoming token for the dedicated
`cvk-workload-identity` audience. It requires successful TokenReview with that
returned audience, the exact ServiceAccount username/UID, and the bound Pod name
and UID in the API's authenticated extras. It also strictly parses that same
JWT's subject, audience, Kubernetes binding and numeric validity claims to cap
local authorization at its expiry. Parsing does not authenticate a signature;
the trusted API server's TokenReview is mandatory. Unknown, unbound, metrics/API
audience, malformed, expired or not-yet-valid credentials are denied.

This follows Kubernetes' guidance to use [TokenReview for service-account
credentials](https://kubernetes.io/docs/concepts/security/service-accounts/) and
to verify its [returned audience](https://kubernetes.io/docs/reference/kubernetes-api/definitions/token-review-v1-authentication/).
The specific bound-token claim shape is qualified against Kubernetes 1.35; newer
token/API behavior needs requalification, rather than silently relaxing parsing.

An approval independently pins the namespace, ServiceAccount, worker Pod,
ReplicaSet, Deployment, CiscoDevice and virtual Node by name, UID and reviewed
security-content hash. It also pins the actual API-defaulted PodSpec, a reviewed
worker revision and approval expiry. `PinObject` computes a digest; it never grants
approval. There is no auto-approval or controller that builds policy from worker
labels or requests. Replacing an object under the same name requires new review.

Two fresh object-read passes verify those pins and the actual Standard-worker
owner chain: Pod → ReplicaSet → Deployment → CiscoDevice. Worker and template
shapes, immutable image references, ServiceAccount and selectors must agree.
Security metadata and specs are pinned; status/resource-version/generation are
excluded so ordinary observation updates do not change identity. Deleting objects,
terminal Pods, changed specs/owners and changed virtual-Node/device pairs fail
closed. The virtual Node comes from reviewed intent plus a live read, never the
physical-host Node claims in the worker's token.

The two passes bound observation staleness; they are not an atomic Kubernetes
snapshot. A Pod-bound token authenticates possession of that Pod's credential,
not the worker executable or process. Existing broad worker exec/mutation access,
credential theft and mutation-and-restore races require a protected worker
boundary before real issuance. Immutable image references constrain requested
code; this change does not attest container runtime execution. Administrators,
the API server, worker hosts and approval provisioning remain trusted.

No tokens or TokenReview bodies are logged. The adapter suppresses contextual
client logging for these calls and fails closed if the embedding application
disables contextual logging. Transport errors are replaced with fixed denials.

## Optional qualification permissions

`config/identity/worker-auth-rbac.yaml` extends the existing qualification
fake-authority account with only TokenReview creation and GET access to
ReplicaSets/Deployments. It requires `rbac.yaml` for the existing core and
CiscoDevice reads. Native admission protects the extension's reserved role and
binding names. Nothing grants Secrets, token creation, exec, impersonation or
worker mutation; nothing enters the default Helm install.

Enrollment-audience minting/projection and identity selection remain closed by
the optional native policies. The real-API test mints disposable Pod-bound tokens
with the isolated control-plane bootstrap before applying those policies, then
proves that existing tokens can be reviewed while new enrollment tokens are denied.
This is a test arrangement, not a production bootstrap procedure.

## Qualification and next boundary

[Recorded results](evidence/spiffe-durable-2026-12-09/README.md) cover race tests,
subprocess restart, lock contention, corruption/permission failures, replay and
ambiguous commit outcomes. Real API tests combine signed worker tokens, protected
records and durable reopen, including spec changes, profile revocation, worker
deletion and unavailable issuance. No Cisco device is contacted.

The next step remains a protected service and lifecycle integration: provision
reviewed worker approvals, resolve coherent current workload/runtime entitlement,
isolate worker mutation/exec and authority credentials, qualify persistent-volume
startup/recovery, and deliver dedicated tokens over a reviewed channel. Then wire
the fake-backed IOS XE lifecycle before adding the independent TAM/PCR/KGV verifier,
helper, constrained signer and real renewal/mTLS qualification. These components
do not open the product enablement gate on their own.
