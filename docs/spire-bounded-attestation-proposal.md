# SPIRE proposal: approved-key binding, bounded reattestation and workload expiry caps

Status: maintainer discussion draft, 7 December 2026; **not submitted upstream**.
This proposes optional SPIRE/API/SDK behavior. No implementation is included,
and CVK product implementation remains gated for review.

## Summary and requested decision

Add an opt-in bounded-attestation contract that lets a trusted node attestor
approve the **actual agent public key** until an **absolute deadline**. SPIRE
core checks the CSR/key, caps the agent X.509-SVID, requires fresh attestation
to extend authority, and caps each derived workload X.509-SVID to the agent
certificate actually presented on that request.

Use a versioned required contract for this mode, preserving existing v1
attestors and legacy issuance. Do not rely on older servers honoring newly
added optional fields. The first implementation should cover X.509 agent and
workload issuance, with unsupported derivation routes denied to bounded agents.
It should not introduce a generic remote authorization call for every signature.

Request maintainer agreement on the required-contract boundary, the presented-
certificate cap and rollout semantics before implementation PRs. API names
below are illustrative; field numbers and public configuration are not assigned.

## Problem, evidence and scope

An external enrollment authority may approve a specific agent key for a short
period after checking platform, workload or provisioning evidence. Today, a
NodeAttestor payload proving possession of key A is not automatically compared
with the CSR-derived key B that SPIRE signs. A companion CredentialComposer can
make that comparison, but cannot impose X.509 `NotAfter` and treats
`Unimplemented` as optional behavior. Registration expiry is cleanup, not a
synchronous security deadline.

These observations were exercised against SPIRE v1.16.0 commit
`872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa`: 12 focused scenarios/40 named outcomes,
three existing regression suites, race detection and vet passed. The
[findings](https://github.com/cisco-open/cisco-virtual-kubelet/blob/cde7de3591dbd6488ae8ce3938aa45633d3821a4/docs/spiffe-agent-issuer-feasibility.md)
and [reproducible evidence](https://github.com/cisco-open/cisco-virtual-kubelet/blob/cde7de3591dbd6488ae8ce3938aa45633d3821a4/docs/evidence/spiffe-feasibility-2026-12-07/agent-issuer/README.md)
distinguish real signing-path tests from local approval fixtures. They do not
implement this proposed versioned protocol, a full agent/server deployment or
distributed grant handling.

Source references use that tested baseline. Main heads were also identified on
7 December: SPIRE `d525f151b6de30b7e880e30964b9a0a9b5a9bc8c` and plugin SDK
`7b66ad79ada0b11cce60b0f8d16a643596c496ee`; the inspected v1 attestor and CA
interfaces still lack the proposed fields. Those heads were not test-qualified
by the retained experiment. Rebase and rerun before submitting code.

The upstream scope is issuer-enforced key equality and bounded derivation.
It does not define Cisco TAM/PCR/KGV policy, Kubernetes or runtime attestation,
hardware key residence, private provisioning, per-Pod identity naming, federation,
immediate revocation, or a distributed active-generation protocol. Attestors
remain responsible for validating their evidence and authorizing the identity.

## Required invariants

1. A bounded agent certificate contains exactly the public key approved by the
   successful attestor invocation for that enrollment attempt. Core also verifies
   the actual CSR signature and existing identity/algorithm constraints.
2. Its validity cannot exceed the attestor's absolute authorization deadline,
   the configured agent TTL or the signing chain's validity. Retrying a request
   cannot restart an authorization duration.
3. Ordinary `RenewAgent` cannot extend a bounded agent. Every new key and every
   validity extension requires the bounded attestation flow and a fresh approval.
4. A workload certificate derived through a bounded agent cannot outlive the
   **presented** authenticated agent certificate, even if a newer certificate
   for that agent ID exists in the datastore.
5. Missing constraints, missing authenticated caller context, unsupported
   required methods and unknown bounded state fail closed. Defaults and existing
   behavior remain unchanged for explicitly legacy paths.

These guarantees apply to credentials issued through this bounded path. They
do not make an entire SPIFFE ID globally short-lived: another authorized legacy
registration or a privileged administrator may issue the same service ID.
Deployments needing that stronger property must restrict all issuing paths or
use a separate trust/issuer boundary. SPIRE administrators remain trusted.

## Minimal contract changes

### Server-side attestor result and public enrollment API

Introduce a versioned required-constraints NodeAttestor service, preferably a
v2 contract using the existing catalog's service-version selection. A bounded
plugin must not expose a permissive v1 fallback for the same protected scope.
The v2 initial request supplies a server-created attempt reference and the
core-computed SHA-256 digest of the exact accepted DER CSR, after parsing and
signature validation. The attestor compares its proof transcript with that
authoritative digest, the expected issuer audience and a fresh challenge bound
to the current attempt. A payload-supplied digest is not authoritative. This
provides public context without passing the entire CSR; SPKI equality alone
would not distinguish two different, valid CSRs using the same key.

The final successful result contains:

| Field | Required meaning |
| --- | --- |
| Agent SPIFFE ID and selectors | Existing authoritative attestor outputs and validation rules. |
| `approved_key_spki_der` | The approved public key as bounded-size, parsed DER SubjectPublicKeyInfo. Compare canonical algorithm/key semantics with the actual CSR; reject unsupported or ambiguous encodings. Never take this assertion from client metadata. |
| `authorization_expires_at` | Absolute UTC timestamp from the trusted attestor. Missing, invalid, expired or out-of-policy values deny; zero never means unlimited. |

Bounded results imply mandatory reattestation. Reuse existing `CanReattest=true`
behavior internally, but do not let an omitted/false flag downgrade a bounded
record. Core persists the bounded mode with the agent's attestation provenance;
the actual certificate already carries its effective deadline. This mode is
distinct from legacy agents that happen to be reattestable.

For the smallest first profile, reuse the public `AttestAgent` envelope with a
**distinct protected attestation type**, registered exclusively through the
required v2 plugin contract. Core selects that contract before signing; an old
core cannot load/resolve this protected type. There must be no v1 implementation,
legacy-type alias or join-token fallback for its reserved agent scope. Disallow
nonconforming agent-ID overrides that could bypass that scope. A client flag
cannot select or disable protection: server configuration and stored agent mode
are authoritative.

Add a bounded-result receipt containing the contract version, attempt reference
and effective deadline; the agent verifies the returned certificate key,
identity and cap. The receipt alone is not downgrade protection: the required
type/plugin/core relationship must fail **before signing** on incompatible
servers. Old agents lacking the required selected-key/proof contract cannot
activate this profile. Do not rely on a software-version string as proof that
a client satisfies the protocol.

If maintainers prefer a generic wire-level boundary rather than a dedicated
profile, add a required-semantics method such as `AttestAgentBounded`; old servers
then return `Unimplemented`, with no legacy fallback. This is a stronger explicit
API boundary, not a prerequisite for the narrower profile under the preceding
conditions. It does not remove the need to fence old signers in either design.

This is deliberately stronger than adding optional fields to v1. The current
[v1 facade](https://github.com/spiffe/spire/blob/872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa/pkg/server/plugin/nodeattestor/v1.go)
reconstructs its known result fields. Wire decoding of a new field does not
establish that an old core enforced its security meaning.

### Agent selected-key context

The agent-side required contract must supply a core-created public context for
the exact key selected for the pending CSR, for both initial attestation and
reattestation. Include an opaque agent-local attempt ID, selected SPKI, CSR
digest, issuer audience and operation. Do not expose private key bytes or internal key-slot
names. A versioned agent plugin method can start with this context; a required
host-service capability can provide a constrained challenge-proof operation.
An older core missing that capability must fail plugin loading/negotiation.

The proof operation signs only a domain-separated transcript covering that
agent-local attempt, server attempt reference, issuer audience, actual CSR
digest and fresh server challenge. The attestor must compare the server-provided
context as described above; correlation handles are not authorization. It is
not a general `Sign(bytes)` service for workloads. Scope it to the live
attestation session, enforce the attempt deadline and one-use/defined-round
rules, close unused contexts on error, and suppress results after cancellation
or expiry even if an underlying KeyManager operation cannot be interrupted.
Never reuse a successful proof/context for another key or attempt.

Existing initial attestation and the
[reattestation rotator](https://github.com/spiffe/spire/blob/872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa/pkg/agent/svid/rotator.go)
are separate paths; both generate/select a key and must use the same new
contract. The retained prototype exercises only the initial path. A custom
KeyManager/attestor integration remains an alternative if it proves the same
selected-key and session guarantees without an SDK host-service addition.

### Agent issuance and renewal

Core parses and verifies the actual CSR before accepting bounded issuance.
After the attestor succeeds, it compares the approved key and computes:

```text
node_not_after = floor_to_second(min(
    authorization_expires_at - configured_clock_safety_margin,
    issuer_now + configured_agent_ttl,
    signing_chain_not_after
))
```

Reject if the resulting interval is already expired or too short for the
configured minimum useful lifetime. Validate unreasonable future timestamps
and timestamp arithmetic. Recheck time after attestation, after potentially
blocking composition/signing and before releasing a result. Discard a result
that no longer meets its original cap; never recompute a longer deadline after
a retry. X.509 backdating affects `NotBefore`, not this upper bound. Margin and
minimum lifetime are operator policy, not hard-coded Cisco values.

Only fresh bounded attestation can supply a later absolute deadline. Existing
[renewal rejection for reattestable agents](https://github.com/spiffe/spire/blob/872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa/pkg/server/api/agent/v1/service.go)
can be reused, with persisted bounded mode preventing downgrade. Outages stop
extension; the last issued certificate remains usable only within its original
validity and authorization rules. Jittered renewal must leave a tested safety
window; repeated expiry must not create an unbounded attestation retry loop.

Core enforces a fresh attestor invocation, not the freshness of an external
grant or hardware report. The trusted attestor must reevaluate entitlement and
enforce its own evidence/replay rules. Reusing an old payload must not turn its
original expired authorization into `now + TTL`. The generic interface does
not implement a distributed one-use grant store.

### Authenticated caller and workload cap

For `BatchNewX509SVID` by a bounded agent, require a successful agent
authorization decision and the certificate from authenticated transport. Bind
the decision to that exact presented leaf/serial and carry it into the handler.
Do not infer agent status from a URI prefix, a client header, a merely present
certificate, or a permissive custom OPA result. Missing or inconsistent context
denies the protected request.

For each authorized entry independently, pass a server-created absolute cap
into the CA/template boundary:

```text
workload_not_after = floor_to_second(min(
    presented_authenticated_agent_certificate.not_after,
    issuer_now + resolved_entry_or_default_ttl,
    signing_chain_not_after
))
```

Use the immutable presented certificate throughout that request, never the
latest datastore `CertNotAfter`. Entry authorization and existing TTL rules
still apply. Check time before each item and after signing; expired caller
certificates must fail on persistent connections too. An earlier batch result
may expire while later items finish or while bytes are in transit. Its original
validity is not extended; peers must validate time. The contract does not promise
atomic delivery of every batch result before expiry.

The existing
[caller extraction](https://github.com/spiffe/spire/blob/872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa/pkg/server/api/middleware/caller.go)
and [template cap](https://github.com/spiffe/spire/blob/872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa/pkg/server/credtemplate/builder.go)
provide starting points. A source audit also found that the pinned
[OPA agent authorization branch](https://github.com/spiffe/spire/blob/872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa/pkg/server/api/middleware/authorization_opa.go)
shadows the context returned by `isAgent`, discarding the new agent-classification
marker on success. Existing TLS identity/certificate context survives. Correct
and test propagation through real middleware before relying on that marker;
the previous injected-context tests do not qualify it. This is a prerequisite
source finding, not a claim of a demonstrated authentication bypass.

### Route and state boundaries

| Path | Proposed behavior |
| --- | --- |
| Bounded initial attestation/reattestation | Require approved key, absolute deadline and required protocol; cap node validity. |
| `RenewAgent` for a bounded record | Deny with the existing must-reattest behavior, regardless of client mode flags. |
| `BatchNewX509SVID` by a bounded agent | Authenticate the exact caller/entry and impose the presented-certificate cap. |
| JWT, WIT, direct/admin mint and downstream CA requested using bounded-agent credentials | Deny in the first version, even if a broad custom authorization rule would otherwise allow them. Add only under a separately reviewed bounded contract. |
| Independently authorized administrator minting | Existing privileged route; outside this per-agent guarantee. Do not silently route a failed bounded request here. Document restrictions needed for deployments claiming all issuance for an identity is bounded. |
| Internal CA health signing | Preserve explicit trusted internal behavior; no node caller is expected. Do not identify it through a caller-supplied SPIFFE-ID-prefix exemption. |
| Legacy agents/workloads | Existing semantics unless deliberately migrated. |

Missing cap is an error on a protected issuance path, not a request for the
legacy default. Pass typed, server-controlled issuance purpose/constraints into
the CA; never impose a blanket missing-caller failure on health/admin internals.
The [health signer](https://github.com/spiffe/spire/blob/872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa/pkg/server/ca/ca_health.go)
also uses the workload CA method, so this distinction needs regression coverage.

Persist at least the required-contract mode and attestor provenance. Unknown,
missing or contradictory state within protected scope denies; removing a config
entry cannot turn already-bounded agents into legacy agents. Reuse existing
serial/deadline state where possible, but make any required datastore migration
explicit. Do not repurpose registration cleanup expiry as authorization expiry.

## Compatibility, migration and intentional limits

| Combination | Required outcome |
| --- | --- |
| Old server/agent/plugin, or new server with legacy v1 plugins and no bounded scope | Unchanged legacy behavior. |
| New bounded agent or v2-only bounded plugin with an old server/core | Protected type/service (or alternative required RPC) unavailable: fail closed before signing; no v1/legacy-type/join-token fallback. |
| New server requires bounded mode, but plugin omits key/deadline or returns `Unimplemented` | Reject configuration or attempt; no issuance. |
| New server and bounded plugin with an old agent | No protected enrollment; legacy operation is permitted only in separately declared legacy scope. |
| Protected record encounters missing/false mode after reconfiguration, restore or renewal | Deny/require explicit recovery; never automatically remove protection. |
| Mixed old/new issuer replicas after bounded activation | Unsupported. Fence every older signer, including standbys and other routes to the same authority, before activation. |

Upgrade while bounded mode is off. Install schema/SDK/core support and prove
all signers can enforce it, then upgrade agents/plugins and enroll a new
protected scope. An old server can still sign using a shared CA even if clients
normally route elsewhere: version labels and load-balancer preference are not
fencing. Remove its signing/database authority or isolate the bounded deployment
behind a separate issuer/trust boundary. Activation is an explicit operator
step, not inferred from a plugin's presence.

Existing uncapped agent/workload certificates cannot be shortened retroactively.
Migration must retire prior authorization and account for their maximum remaining
validity and sessions; selecting a new scope alone does not invalidate old
service certificates. Downgrade requires draining/retiring bounded agents,
closing or expiring affected sessions and preventing re-enrollment before older
issuers regain authority. Reverting a feature flag is insufficient.

An old accepted node certificate always carries its **own** cap. It cannot
borrow a newer, later cap. Conversely, issuing a replacement with an earlier
deadline cannot shorten an older certificate or a workload SVID already issued
under it. Existing serial/ban checks may stop new use sooner, subject to caching
and races; this proposal does not add atomic active-generation exclusion.

This narrower design therefore does **not** inherit the experiment's live
authorizer ability to observe a newly shortened/revoked policy during signing.
Its guarantee is bounded residual authority until the original cap. Applications
must enforce certificate validity and connection/session policy. Deployments
requiring immediate revocation or strict generation fencing need additional
controls; CVK must review that distinction before adopting this contract.

## Required acceptance tests

All new protected-path tests must assert actual certificate keys/validity and
denials through the real agent/server TLS and authorization stack. Retain the
existing component tests as regression controls, not substitutes for this suite.

| Area | Required cases |
| --- | --- |
| Key approval | A proof/approval with B CSR denied; matching A succeeds; two different valid CSRs sharing A cannot reuse one transcript; invalid CSR signature, malformed/oversized SPKI, wrong algorithm, wrong attestor/identity/audience, missing approval and mismatched server attempt denied. Assert actual certificate key. |
| Agent context | Initial and reattestation use the exact pending KeyManager key; new-key rotation, concurrent attempts, altered public context, replayed challenge, closed/unused context, cancellation and pending-key restart cannot reuse stale authority. No private-key export. |
| Deadline | Before/equal/after boundary, fractional timestamps, rounding, overflow, clock margin, minimum lifetime, CA/TTL minima, delayed attestation, blocked signer and mixed-result batch. Retries preserve the original deadline. |
| Reattestation | `RenewAgent` denied for bounded records even with omitted/false flags; new approval required for extension; verifier/controller outage cannot extend authority; reconnect/retry backoff remains bounded. |
| Presented caller | Old/new node certificates on simultaneous and persistent connections; a later datastore deadline never extends the old caller's workload cap; an earlier replacement does not claim to shorten old copies. Test node-cache enabled/disabled. |
| Real authorization | TLS-derived caller and successful agent classification reach the handler; context-shadowing regression; permissive custom OPA, spoofed headers/URIs, missing context, wrong serial/ban and expired existing connection cannot select an uncapped path. |
| Entry/replica isolation | Two agents sharing a workload service ID keep separate caller-derived caps; wrong parent/entry is denied; cached/expired cleanup entries and absent pruner cannot bypass the caller cap. |
| Route closure | Bounded agents denied JWT/WIT/admin/downstream shortcuts, including when their ID is also in `admin_ids` or custom OPA allows unconditionally; legitimate separate admin and internal health paths keep explicit intended semantics; legacy workload issuance remains unchanged. |
| Version/storage | Old/new agent, server, SDK and plugin matrix; unknown fields; v1 fallback; missing methods; HA failover; older signer fencing; schema/backup restore; protected-state persistence; upgrade/downgrade and old uncapped credentials. |
| Delivery/operations | Workload cache retention, expired copied certificate, live mTLS/resumption/session limits, trust rollover, enrollment load and shorter renewal cadence; bounded metrics for failure reasons and no key/credential material in logs. |

Run the upstream package suites, race tests, vet and existing upgrade/integration
tests for affected paths. Include real external plugin processes, not only
in-process facades. Measure renewal load and failure behavior with the selected
minimum lifetime; short SVIDs must not cause a reconnect/issuance storm.

## Suggested upstream delivery

1. Agree this contract in an upstream issue/design discussion; no submission
   is made by this draft. Resolve protected type/service versus new RPC, minimum
   persisted mode and the bounded-overlap guarantee.
2. Add CSR-signature validation on the bounded path and focused authenticated-
   context propagation tests/fixes. Extending signature validation to legacy
   issuance changes currently observed behavior and requires a separate
   compatibility decision. Introduce any required datastore changes
   ahead of dependent behavior; SPIRE's
   [contribution guidance](https://github.com/spiffe/spire/blob/d525f151b6de30b7e880e30964b9a0a9b5a9bc8c/CONTRIBUTING.md)
   requires a full minor-release cycle for SQL schema changes before dependency.
3. Coordinate plugin SDK and public API receipt/contract changes, agent
   selected-key support and bounded server attestation behind explicit opt-in. Ship no partially
   enabled mode that omits expiry or workload cap enforcement.
4. Add caller-derived workload caps, route closure, cache/HA/upgrade tests and
   operations documentation; enable only after the complete contract passes.

Alternatives retained for review: existing NodeAttestor + CredentialComposer
for key equality (insufficient alone for mandatory expiry); a new required
public RPC instead of the dedicated protected type; required v1 capability
negotiation instead of v2 (must prove rejection before signing on old cores);
or a general per-sign authorizer (more context, state and availability complexity,
needed if bounded residual authority is insufficient).
No change to the SPIFFE Workload API or X.509-SVID format is requested.

CVK's device enrollment, TAM/KGV policy, runtime binding and production feature
remain separate work. Acceptance of an upstream proposal would not itself
authorize or qualify CVK product implementation.
