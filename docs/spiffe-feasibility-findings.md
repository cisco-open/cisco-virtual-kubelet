# SPIFFE feasibility findings

Assessment date: 6 December 2026. Scope: IOS XE pilot, NX-OS comparison and a
disposable SPIRE reference experiment. Branch:
`pr/johalley/spiffe-device-workload-plan`.

Next assessment: [protected enrollment and instance binding](spiffe-enrollment-design.md),
including TAM/PCR and KGV policy. This is a proposed design; it does not change
the qualified scope or results recorded here.

The [7 December agent/issuer assessment](spiffe-agent-issuer-feasibility.md)
adds isolated upstream key-binding and expiry tests. It does not extend the
physical device or KGV qualification recorded below.

The [8 December KGV qualification follow-up](evidence/spiffe-feasibility-2026-12-08/kgv-qualification/README.md)
refreshes the publisher checks and physical boot evidence. Publisher revocation
remains unqualified. The precise package difference is LNI: eight reference
packages, seven boot measurements and six currently running packages. LNI's
file checksum matches, but no approved measurement-exclusion policy is established.
The earlier results below remain a record of the 6 December assessment.

The [KGV design review](evidence/spiffe-feasibility-2026-12-08/kgv-qualification/design-review.md)
further establishes that catalog-count inequality is not itself a failed Cisco
KGV match. It tests alternate issuer certificates and status queries, and
separates published verification behavior from CVK's proposed stronger policy.

A [fresh official download at 20:17 CET on 8 December](evidence/spiffe-feasibility-2026-12-08/kgv-qualification/refresh-191751.md)
is byte-identical to the saved bundle. Repeated publisher-status and recorded-
capture checks leave the qualification result unchanged; no new device
attestation or product implementation occurred.

**Product implementation remains gated.** Trusted CAF access now qualifies a
named IOS XE capability profile. Two physical applications pass the private
file/socket controls and all ten native SVID issuance/rotation/withdrawal checks.
Signed device identity/PCR evidence is also verified. This establishes feasibility
of the tested per-app-agent route, not a complete production security design. No NX-OS target was supplied or discovered.

| Validation surface | Result | Meaning |
| --- | --- | --- |
| Trusted IOS XE SSH and CAF HTTPS | Passed | Pre-existing SSH host pin; exact HTTPS leaf pin with certificate-chain/time validation. |
| Named capability profile | Passed on pilot | `--cap-drop=net_admin` activates; required capability bits are absent before voluntary process restrictions. |
| Two-app private delivery | 18 assertions passed | Distinct marker/socket controls, app-scoped HTTPS delivery, separate mount/PID namespaces and preserved baseline apps. |
| Private file metadata | Passed | Correct recipient at `/data/delivery.challenge`, UID/GID 0, mode 0600; sibling challenge absent at both tested paths. |
| Native SVID isolation | 10 assertions passed | Own-only A/B identities, distinct keys, three rotations each, A withdrawal and B valid new fetch; complete teardown. |
| SUDI/PCR cryptographic evidence | Passed | Expected device, issuer chain, supplied CRLs, distinct nonces, signatures and PCR reconstruction verified. |
| KGV software approval | Not granted | Nine exact diagnostic matches; publishing-key revocation status remains unqualified. |
| Linux SPIRE references | Passed within stated scope | Original Docker-attestor and separate per-app-agent experiments; see limits below. |
| NX-OS comparison | Source assessment only | No Nexus endpoint or trusted connection profile was available. |

## IOS XE capability and private-delivery qualification

The operator-selected pilot is a **C9300-24UX on IOS XE 17.18.01**, with Docker
**19.03.13-ce** and libvirt **5.5.0**. Its baseline has four applications (three
RUNNING, one DEPLOYED), **384 MB available memory** and **21 percent available
CPU**. Existing app-signature verification was disabled and remained unchanged.

The initial `security-opt` and `cap-drop=ALL` activation failures are preserved
in the [earlier evidence](evidence/spiffe-feasibility-2026-12-06/iosxe/README.md).
The CAF follow-up resolves that admission blocker with an explicit named policy:

```text
--cap-drop=net_admin -v $(APP_DATA):/data
```

CAF advertises `net_admin` as configurable. Its general options validator also
accepts `ALL`, which actual activation rejects; syntax validation is therefore
insufficient. The named profile was activated and measured on both applications.
Effective, permitted and bounding masks were `00000000a00025fb`, excluding
`net_admin`, `sys_admin` and `sys_ptrace` while retaining other capabilities.
This is not a zero-capability or non-root profile. Fresh execs report
`NoNewPrivs=0` and `Seccomp=0` before the probe verifies its own all-thread
`no_new_privs` guard. The guard does not harden arbitrary hosted applications.

CAF HTTPS identity uses the exact leaf exported over pinned SSH. Because the
existing certificate has no SAN, this lab profile substitutes the independent
leaf pin for DNS/IP name matching while retaining chain/time validation.
No device trustpoint or global configuration was changed.

The successful v5 run used two owned applications with 128 MB, 100 CPU units,
one vCPU and 10 MB persistent disk each. Only nonsecret archives used the
HTTP origin; SHA512 was verified over SSH before installation. Private marker
bytes used pinned, authenticated CAF HTTPS upload and exact readback. The app
configuration selects VLAN 129/guest-interface 0 with no static address, as
requested by the operator. Both inspected network namespaces have active
non-loopback IPv4 unicast interfaces; that presence alone does not establish
which interface acquired a DHCP lease, renewal behavior or issuer reachability.

Both apps saw only their own marker and Unix socket at identical paths. CAF
uploads appeared at `/data/delivery.challenge`, with UID/GID 0 and mode 0600;
the other candidate path was absent. Both applications had distinct mount and
PID namespaces. Every selected-path assertion passed. These checks do not prove
that all host paths, malicious workload behaviors or runtime-administrator
access are isolated.

The native inspection adapter needed two corrections: CAF's missing-file GET
returns 500 while its parent directory lists correctly, and IOS's session
argument handling differs from local Docker. The final probe uses a recognized
parent listing before upload and an argument-free entry point with public
fixture settings. Earlier failed observations remain recorded; they are
instrumentation failures, not demonstrated cross-container compromise.

**All owned applications, app-local configuration and staged archives were
removed.** All four baseline states, 384 MB/21 percent headroom, stable CAF and
the existing signature policy were restored. See the
[trusted CAF evidence](evidence/spiffe-feasibility-2026-12-06/caf-followup/README.md)
and [native v5 result](evidence/spiffe-feasibility-2026-12-06/caf-followup/substrate-v5.json).

The current CVK driver still lacks a qualified local-agent lifecycle, renewable
credential delivery and independently verified running-image identity. The
fixtures use direct device operations; CVK reconciliation, Pod recreation and
device reboot behavior are not qualified by these tests.

## Native IOS XE SVID result

The native experiment completed successfully on 6 December, 21:49–21:56 CET.
Each owned IOx application ran an official pinned Linux/amd64 SPIRE 1.16 agent
and a guarded SDK client, with its own registration parent and private Workload
API. Both used UID 0; the experiment did not require a Docker API socket or
host PID mount. All ten assertions passed:

- A fetched only A's identity and B only B's; their initial and rotated keys
  never overlapped, and each supplied key matched its certificate.
- Both produced four distinct certificates and four distinct public keys,
  establishing three successive rotations with 60-second SVID TTLs.
- Native agent checks before and after the rotation window verified UID 0,
  actual `/spire-agent` execution, inherited NNP and absence of `net_admin`,
  `sys_admin` and `sys_ptrace` in effective/permitted/bounding sets.
- Deleting A's registration caused a new A fetch to return **PermissionDenied**.
  B still fetched its own valid SVID. This does not revoke already-issued
  certificates or established TLS sessions.

Fresh, 120-second, one-use join tokens were generated only after both apps
activated. They were delivered through pinned CAF HTTPS to `/data/join.token`,
checked by HTTPS readback and the root-owned/0600 launcher guard. No token was
placed in the public archives, HTTP origin, IOS flash, command arguments or
retained evidence. The bootstrap file remained private app data until teardown;
secure erasure is not claimed. The issuer used an ephemeral local trust domain
and public trust bundle, not TAM-based enrollment.

All owned applications, their configuration and staged archives were removed,
then the labelled local issuer/network and temporary directory were removed.
Baseline states and 384 MB/21 percent resource headroom were restored. The
128 MB per-app reservation supported this bounded experiment; native peak
memory/CPU and a co-located real workload were not benchmarked.

See the [native run and reproduction](evidence/spiffe-feasibility-2026-12-06/caf-followup/svid-native.md),
[assertions](evidence/spiffe-feasibility-2026-12-06/caf-followup/svid-native.json)
and [lifecycle evidence](evidence/spiffe-feasibility-2026-12-06/caf-followup/svid-native-lifecycle.json).
The test still trusts CAF/runtime administrators and the registration owner.
It does not qualify arbitrary-image enforcement, copied/stale enrollment,
CVK-created Pod binding, device reboot or application peer authorization.

## Trust Anchor Module and PCR evidence

The operator's proposed device-attestation path is available on this pilot.
Over the pinned SSH channel, the C9300 returned signed SUDI certificates and
Boot Integrity Visibility measurements for two fresh, distinct verifier
challenges. The offline verifier established:

- Exact independent Cisco root/ACT2 issuer pins, the expected inventory device
  identity, valid certificate chains and signatures on the supplied CRLs.
- RSA-2048/SHA256 evidence signatures bound to the separately supplied nonces.
- Reproduction of signed PCR0 from Boot0/bootloader measurements and signed
  PCR8 from seven reported OS-package measurements in order.

The twelve synthetic verifier tests include wrong/replayed challenges, changed
PCRs or measurements, invalid key usage, appended trust anchors, substituted
intermediates and a leaf that skips the expected intermediate. Seven mutations
of the actual captures were also rejected. Raw certificates, device serials
and captures remain outside the repository. See the
[attestation evidence](evidence/spiffe-feasibility-2026-12-06/attestation-followup/README.md).

The current Cisco KGV bundle's publishing chain and RSA/SHA512 signature verify.
All nine captured measurements have exact diagnostic `biv_hash` matches;
the seven OS values are nested under `cat9k_iosxe.17.18.01.SPA.bin`. This is not
yet software-policy approval: the publisher's issuer CRL expired in December
2018, and both forms of its OCSP endpoint returned HTTP 503. The expired list
and unavailable responder do not prove revocation; they leave current status
unqualified. Complete expected-measurement policy also needs assessment.
[Detailed KGV result](evidence/spiffe-feasibility-2026-12-06/attestation-followup/kgv.json),
[Cisco reference-data publication](https://www.cisco.com/c/en/us/about/trust-center/downloads.html).

Boot evidence authenticates measured device state. It does not measure IOx
containers, bind an agent CSR/key to a physical device, prove private SVID
delivery, or exclude compromise after boot. This IOS XE format is not a generic
TPM quote. SPIRE 1.16's built-in `tpm_devid` requires local TPM2 access and an
LDevID; it explicitly excludes manufacturer IDevIDs. No compatible IOx TPM
interface was established. A Cisco-specific verifier/provisioning design must
address challenge expiry/replay, operator ownership, KGV policy and protected
agent/instance/key binding before issuance. The
[updated plan](spiffe-workload-identity-plan.md#ios-xe-trust-anchor-module-enrollment-candidate)
separates those gates and their observability states.
[Cisco BIV contract](https://www.cisco.com/c/en/us/td/docs/switches/lan/catalyst9300/software/release/17-18/configuration_guide/sys_mgmt/b_1718_sys_mgmt_9300_cg/boot_integrity_visibility.html),
[SPIRE TPM DevID contract](https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_agent_nodeattestor_tpm_devid.md).

## What the Linux reference proves

The executable reference uses real SPIRE Server and Agent 1.16.0 images pinned
to official ARM64 manifests. It runs on Docker Desktop's Linux environment,
with an agent that has host PID/cgroup visibility and access to the Docker API.
These are trusted infrastructure privileges.

A and B run with different non-root UIDs, no added capabilities,
`no-new-privileges`, read-only roots and only the Workload API volume. They have
no runtime socket or issuer credential mounts. Registrations combine Unix UID,
Docker instance label and image configuration digest. Registration ownership
and container creation are trusted in this experiment.

The retained assertions establish:

- A receives only A's SPIFFE identity; B receives only B's identity.
- The identities have different public keys, and each supplied private key
  matches its certificate. No private key, certificate PEM or token is emitted
  into evidence.
- Copying A's label into a container with B's UID is denied.
- A Docker creator that sets both A's UID and A's label receives A's identity
  and key. This expected adversarial result is retained; the selector combination
  is not independent proof of a unique physical container instance.
- Three successive certificate and key rotations occur.
- Removing A's registration denies a new fetch after 5.438 seconds while B
  continues to receive B's identity. Previously issued certificates and
  established TLS sessions are not retroactively revoked.

All 14 assertions passed, and all owned runtime resources were removed. See the
[reference evidence](evidence/spiffe-feasibility-2026-12-06/reference/docker-arm64.json)
and `scripts/spiffe-feasibility/README.md`. The helper lives in a separate Go
module; CVK's runtime dependencies and transport behavior are unchanged.

Supplemental host RSS observations are retained separately with their provenance.
They are sampled process memory, not peak values or an IOS XE sizing result.
This reference does not test device networking, application mTLS authorization,
plaintext bypass, issuer trust rollover, long-lived stream withdrawal or a
Cisco device reboot.

## Per-application SPIRE reference and resource boundary

A second reference co-locates one SPIRE 1.16 agent and the SDK client inside
each of two Linux/amd64 containers, with separate parent registrations and
private bootstrap files. Both workloads use UID 0; parent scope, rather than a
globally unique UID, separates their registrations. It requires no Docker API
or host PID mount. The final guarded run passes all thirteen checks: own-only
identities, distinct keys, three certificate/key rotations each, key/certificate
matching, A withdrawal with B unaffected, inherited agent NNP and independently
applied client NNP, and no observed OOM/agent exit.

Each reference container is limited to 128 MiB with no swap, one CPU and 64
PIDs. The highest sampled process RSS was 116,276/116,992 KiB for A/B. These are
emulated Linux observations, not peak values or an IOS XE application sizing
result. They leave limited room for an additional real workload. Reference
CPU limits are not equivalent to IOS XE's 100-unit resource reservation.
[Guarded reference evidence](evidence/spiffe-feasibility-2026-12-06/reference/per-app-guarded-amd64.json).

The retained failed attempts exposed test-fixture problems: Docker copy
preserved host UID 501, which the strict root-owned/0600 bootstrap guard
correctly rejected; and an observer initially required the native executable
path even under amd64 emulation. Explicit root-owned fixture provisioning and
separate native/emulator observations resolved them without weakening the
launcher. Native IOS XE qualification still requires the actual agent path.
Argument-free fetch/status aliases subsequently passed a small real-SPIRE
smoke; the already-passed rotation run was not repeated for that adapter-only
change. All owned local containers and temporary runtime resources were
removed. [Alias smoke](evidence/spiffe-feasibility-2026-12-06/reference/argument-free-alias-smoke-amd64.json).

This reference uses single-use lab join tokens, not TAM-based enrollment.
A production design must protect the token/agent/Pod/runtime-instance binding,
account for one agent per app, and test authorization, stale instance reuse,
trust rollover and device lifecycle behavior. It is not a general shared-agent
or remote-process-attestation solution.

## Image identity and selector caveat

SPIRE's pinned Docker attestor obtains its image-config digest by inspecting
`container.Config.Image`. A mutable tag can diverge from the image actually
running. The reference launches by immutable image ID and verifies both fields.
A production binding cannot rely on an image tag or CVK's synthetic
`ContainerStatus.ImageID`.
[Docker attestor implementation](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/plugin/workloadattestor/docker/docker.go#L164).

Distinct registration entries and keys limit accidental sharing, but they do
not remove the authority of the runtime administrator. Product design needs a
protected instance binding, control over who can create containers and assign
selectors, and exact checks when an app or Pod is recreated. The security claim
must state which administrators and device components remain trusted.

## NX-OS comparison

No Nexus target or credentials were available. The configured lab inventories
had no NX-OS entry; the supplied IOS XE credentials were not tried elsewhere.
The [NX-OS evidence](evidence/spiffe-feasibility-2026-12-06/nxos/README.md)
includes a fixed-command HTTPS inventory probe with mandatory certificate and
hostname verification. Its recorded result is explicitly `not_configured`.

The current driver uses NX-API app-hosting, while Cisco's native Docker guide
describes a separate host interface. Same-runtime visibility must be proved
on the exact SKU/release. Reconciliation also rewrites application run options,
so a manually added socket mount is not a supported persistent integration.
Documentation of bind mounts or root Bash access is not a per-container
identity-isolation result.

## Remaining gates

Trusted CAF policy discovery, named-capability activation and selected private
file/socket controls are complete for this pilot. They do not qualify another
model, software release or arbitrary application security policy.

1. Assess the demonstrated per-app-agent model and its resource cost before
   implementation. Initial issuer connectivity passed; VLAN-specific DHCP lease
   correlation, renewal, failures and native peak resource use remain untested.
2. Define protected device/agent/Pod/container instance and artifact binding,
   then test copied enrollment material, expiry, replacement and reboot. The
   lab's direct app operations do not qualify CVK reconciliation.
3. Resolve authenticated KGV refresh/revocation policy and assess complete
   expected measurements before using boot evidence to authorize enrollment.
   Bind the agent key to that evidence without relying on a relayed nonce alone.
4. Exercise peer mTLS authorization, unauthorized peers, plaintext bypass,
   long-lived-session withdrawal and issuer trust rollover. Removing a
   registration does not revoke already-issued certificates or open sessions.
5. Obtain a Nexus target and trusted profile for a hardware comparison.

Stage 0 remains incomplete pending these results and assessment of the chosen
trust/deployment model. The [implementation plan](spiffe-workload-identity-plan.md)
remains gated. Only disposable test harnesses and evidence have changed; no CVK
runtime, CRD, worker authentication or default feature behavior was changed.

## Validation retained on the branch

All 71 local Python tests pass, covering TLS pinning/authentication, directory
and upload safety, verifier attacks, package constraints and lifecycle failure
simulations. Final device-probe race tests pass; the launcher and SDK client
race/vet checks and real Linux smokes also pass. The strict documentation build passes.
Native private-delivery and
SVID runs pass 18 and 10 assertions respectively, with complete cleanup.

The native v5 and SVID source, package and harness hashes match the frozen
sources used for those runs. Earlier attempts retain their own historical
hashes and failed outcomes; they are not claims about the current harness.
No device credentials, raw SUDI certificates, private keys or bootstrap tokens
are committed. Product implementation remains on hold for assessment.
