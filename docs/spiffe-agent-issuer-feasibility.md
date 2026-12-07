# SPIFFE agent and issuer integration findings

The [focused upstream proposal](spire-bounded-attestation-proposal.md) develops
the approved-key, reattestation and workload-cap candidate, including fail-closed
version compatibility and explicit bounded-overlap limits. It is a discussion
draft, not submitted or implemented.

Assessment: 7 December 2026, on `pr/johalley/spiffe-device-workload-plan`.
Scope: isolated SPIRE v1.16.0 source experiments, pinned to
`872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa`. No CVK production code,
dependencies, CRDs, device configuration or deployed issuers were changed.

**CSR key binding and absolute issuer expiry are feasible within the tested
component boundaries. Product implementation remains gated for review.**
An existing SPIRE extension can enforce actual public-key equality; the full
protected enrollment protocol still needs agent integration, mandatory expiry
semantics, trusted binding state and platform qualification.

This refines the [enrollment design](spiffe-enrollment-design.md), especially
its initial assumption that exposing the CSR to NodeAttestor was the necessary
issuer integration. NodeAttestor alone lacks that context, but a companion
CredentialComposer already sees the authoritative public key before signing.

## CSR key binding

The server experiment loads NodeAttestor and CredentialComposer through their
real plugin SDK facades, invokes the actual Agent API over upstream's gRPC test
harness, and verifies certificates produced by the real SPIRE CA. Its approval
record is a local test fixture, not a durable grant store or CAF observation.

| Experiment | Observed result |
| --- | --- |
| Stock NodeAttestor validates a fresh proof from approved key A; request carries a CSR for key B | The resulting certificate contains B. NodeAttestor's payload proof is not automatically bound to the CSR-derived key. |
| Companion CredentialComposer compares its actual signing key with approved A | B is rejected; matching A is signed and the returned certificate's signature and SPKI are verified. No server-core key-comparison change is required for this bounded control. |
| CSR signature is altered while its public key remains A | Stock agent issuance and the key-only Composer control accept it. An explicit prototype CSR-signature check rejects it. The composer sees the public key, not CSR bytes/signature. |
| Fresh challenge proof is invalid | Enrollment is rejected before signing. |

These are tests of a deliberately limited custom attestation contract, not
evidence that an arbitrary client can bypass a stock configured attestor.
The composer control establishes **SPKI equality**, not equality between a
payload-supplied CSR digest and the actual CSR bytes. The stronger transcript
contract in the design still needs explicit implementation and review.
See the pinned [agent signing path](https://github.com/spiffe/spire/blob/v1.16.0/pkg/server/api/agent/v1/service.go)
and [composer facade](https://github.com/spiffe/spire/blob/v1.16.0/pkg/server/plugin/credentialcomposer/v1.go).

The separate agent experiment uses SPIRE's actual memory KeyManager and node
attestation core over authenticated TLS to a small test issuer. A narrow,
opt-in prototype exposes public SPKI/CSR digest and a one-use, domain-separated
challenge proof from the selected key. The observed KeyManager key, transmitted
CSR, proof and returned certificate agree. Modified public context and invalid
proofs fail. A context cannot sign again after success, and an unused context
is closed after an early attestation failure.

This is **initial attestation only**. The bridge is an in-process prototype,
not an existing out-of-process NodeAttestor SDK API. It does not qualify renewal,
reattestation, pending-key recovery or immutable generation transitions. Signing
does not propagate cancellation through upstream `crypto.Signer`; the prototype
checks cancellation before calling it. The TLS agent fixture and real server
test are two component integrations, not a single complete enrollment system.
[Agent node path](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/attestor/node/node.go),
[key rotation path](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/svid/rotator.go).

## Issuer-enforced expiry

The expiry experiment invokes actual initial-attestation, agent-renewal and
workload-signing handlers with injected caller context. It uses the real
authorized-entry cache, template builder, signer and certificate validator.
No authorization refresher or registration pruner runs. The policy source is
local and the clock is controlled; production TLS/authentication middleware is
not exercised by these expiry tests.

| Experiment | Observed result |
| --- | --- |
| Stock entry remains cached after `ExpiresAt` | Workload signing continues, and the certificate may outlive the caller's node certificate. Removing the workload entry denies later workload signing, but does not revoke agent renewal. |
| Supported Composer returns denial/unavailable | Signing fails. `Unimplemented` continues with stock issuance. Optional composition cannot be assumed to be a mandatory authorization gate. |
| Composer allows a request before a deadline, then signing crosses it | Stock signing can return a certificate valid beyond that deadline. The composer does not control X.509 `NotAfter` or perform a post-sign check. |
| Prototype authorizer supplies an absolute deadline | Actual node and workload certificate validity is capped by the minimum of authorization, configured TTL and CA validity. Subsecond deadlines round down. |
| Authorization is absent, unavailable, revoked, or reaches its exact deadline | Initial enrollment, node renewal and workload signing fail despite cached entries and no controller refresh. |
| Authorization expires, shortens or is revoked while the signer is blocked | The post-sign check rejects the result. This demonstrates local enforcement, not a distributed atomic transaction. |
| A two-item batch crosses the deadline | The later result is denied. An earlier result may arrive already expired, but its validity is not extended; atomic response-time suppression is not claimed. |
| A previously issued certificate is checked with Go's certificate verifier | It verifies one second before its cap and fails one second after. Exact `NotAfter` equality is accepted by Go's verifier semantics, not separately asserted by this test; issuer checks are stricter. No live peer/TLS handshake is tested. |

SPIRE documents entry expiry as datastore cleanup rather than a security
boundary. A healthy server periodically prunes entries and propagates removal;
this experiment deliberately omits that process to establish that the signing
path itself has no synchronous entry-expiry limit. It does not claim that
expired entries are never removed in normal operation.
[SPIRE entry-expiry semantics](https://github.com/spiffe/spire/blob/v1.16.0/doc/spire_server.md).

The prototype adds an optional callback at the actual CA signing boundary,
reuses the existing absolute `ExpirationCap`, and rechecks authorization after
signing. A nil callback preserves stock behavior for comparison. It has no
plugin RPC, operator configuration, durable state or production enablement.
The callback carries kind, identity and public key; the tests use an
instance-qualified workload ID. Shared service IDs need trusted caller,
registration and binding-generation context before this can authorize distinct
replicas safely. The callback's two reads are not atomic generation fencing.
[CA signing boundary](https://github.com/spiffe/spire/blob/v1.16.0/pkg/server/ca/ca.go),
[template expiry cap](https://github.com/spiffe/spire/blob/v1.16.0/pkg/server/credtemplate/builder.go).

An additional test of the actual agent cache, using synthetic certificate
metadata, confirms that changing registration TTL/expiry leaves an existing
key/certificate cached; removing the entry stops subsequent cache delivery.
Neither removal nor a new issuer policy recalls credentials already copied by
a workload or terminates established TLS sessions. The separate issuer tests
use actual signed certificates and verify their expiry behavior.

## Smallest viable upstream direction

The tests justify a smaller starting point than a general new authorization
plugin. The following separates measured extension behavior from API proposals
that still need implementation and maintainer review:

| Change | Status and recommendation |
| --- | --- |
| Approved node key compared at signing | **Demonstrated using existing NodeAttestor + CredentialComposer.** Use this as a reference control. Durable, attempt-specific shared approval and mandatory plugin behavior remain necessary. |
| Validate agent CSR signature | **Demonstrated by a small opt-in core check.** Validate before issuing; this complements key possession rather than replacing it. The test switch is not a proposed public configuration. |
| Expose the exact selected agent key for public request/proof | **Demonstrated by an internal prototype seam.** Review a narrow host-service/SDK capability or a qualified custom KeyManager integration. Do not rely on internal A/B slot names, private-key export or guessing a key from disk. |
| Attestor returns approved SPKI and absolute authorization expiry | **Proposed minimal server/API extension.** Core compares the asserted SPKI with the validated actual CSR and caps node `NotAfter`. This can avoid giving every attestor the entire CSR and avoid relying on optional composer failure semantics. Protected profiles must reject missing fields/older plugins. |
| Require reattestation, then cap workload validity by the authenticated node certificate | **Proposed narrower expiry design for one agent/one app.** SPIRE already distinguishes reattestable agents; test a lease-carrying node SVID before committing to a remote policy query for every signature. Core still needs caller-certificate cap plumbing, deadline checks, generation fencing and alternate-route controls. |
| General mandatory per-sign authorizer | **Local CA deadline mechanism demonstrated; full API not implemented.** Retain as the stronger alternative if the narrower design cannot meet revocation/generation requirements. It must receive trusted caller/entry/binding context, return an absolute cap, and fail closed on missing methods, timeouts and unknown state. |

Recommended next review: select the **attested-SPKI plus bounded, reattestable
node-SVID contract** for a focused upstream proposal, using the existing composer
control as comparison. The prototype proves that absolute validity enforcement
is practical at the signing boundary; it does not prove that the proposed SDK
fields or the node-certificate cap are already supported. Upstream acceptance,
backward compatibility and long-term maintenance remain open. Do not ship a CVK
SPIRE fork or add user-facing feature enablement on the strength of these tests.

## Remaining gates

- **Complete agent/issuer integration:** real agent-to-real issuer transport,
  a supported plugin boundary, mandatory protected-profile negotiation, node
  rotation/reattestation, pending-key restart and lost-response recovery.
- **Durable binding authority:** CAF-proven key publication and artifact/runtime
  observation; device/Pod/container UIDs; one-use grants; concurrent consumption;
  active-generation compare-and-swap; replay/backup/replica recovery. The in-memory
  approval and expiry fixtures prove none of these distributed guarantees.
- **Replica and route coverage:** two agents sharing one service ID, exact
  parent/entry scoping, and explicit handling or disablement of admin minting,
  JWT, experimental WIT and downstream-CA issuance. A partial X.509 hook cannot
  claim to govern every route.
- **Traffic enforcement:** native application mTLS, unauthorized-peer and
  plaintext-bypass denial, certificate/session deadlines, resumption and emergency
  peer denial. An issuer can stop new signing without ending existing sessions.
- **Platform and policy:** real CVK-created IOS XE workload lifecycle, Standard
  and Managed qualification, resource/renewal cost, reboot and RMA; NX-OS hardware
  remains untested. The recorded TAM/PCR evidence is separate from application
  binding. KGV publisher revocation and complete measurement policy remain
  unqualified; this phase does not change those findings.

The feature remains optional and disabled by default in the design. This phase
adds no runtime feature gate because it adds no product implementation. Review
these findings and the chosen upstream contract before proceeding.

## Reproduction and validation

Run the isolated harness from the repository root:

```sh
PYTHONDONTWRITEBYTECODE=1 python3 scripts/spiffe-feasibility/spire-integration/run.py \
  --output /tmp/cvk-agent-issuer-result.json
```

It exports the exact upstream commit, applies the recorded patches to a fresh
owned directory, runs the reviewed test manifest with the race detector, runs
existing regression suites for changed core packages, and runs `go vet`.
The output includes source/patch/runner hashes and sanitized test outcomes;
temporary source is removed. Existing local checkouts can be reused read-only
with `--source`; their uncommitted changes are never included.

The [evidence record](evidence/spiffe-feasibility-2026-12-07/agent-issuer/README.md)
records a passing combined run: 12 top-level scenarios and 40 named
test/subtest outcomes under race detection; three existing upstream regression
suites; and `go vet`. The evidence runner's 12 Python checks also passed.
No device or production test was run in this phase.
