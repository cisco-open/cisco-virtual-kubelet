# SPIFFE feasibility findings

Assessment date: 6 December 2026. Scope: IOS XE pilot, NX-OS comparison and a
disposable SPIRE reference experiment. Branch:
`pr/johalley/spiffe-device-workload-plan`.

**Do not proceed with product implementation yet.** The Linux reference passes
its defined identity checks. On the actual IOS XE pilot, the hardened test
application could be installed but its activation was rejected. Per-container
SPIFFE identity isolation on Cisco hardware remains **unvalidated**. No NX-OS
target was supplied or discovered.

| Validation surface | Result | Meaning |
| --- | --- | --- |
| IOS XE verified SSH inventory | Passed | Model, software, services, applications and spare resources were observed. |
| IOS XE archive transfer and installation | Passed | Independently checked SHA-512 before installing the owned fixture. |
| IOS XE hardened fixture activation | Blocked | `security-opt` and subsequently `cap-drop=ALL` were rejected. No fixture reached RUNNING. |
| IOS XE private delivery and SPIFFE isolation | Not validated | Marker/socket controls and SVID issuance could not run. |
| Disposable Linux SPIRE reference | 14 assertions passed | Separate identities/keys, copied-label denial, rotation and registration removal exercised with real SPIRE. |
| Runtime administrator impersonation | Demonstrated | A trusted Docker creator can copy UID and labels and match the same identity registration. |
| NX-OS comparison | Source assessment only | No Nexus endpoint or trusted connection profile was available. |

## IOS XE pilot and concrete blockers

The operator-selected target is a **C9300-24UX on IOS XE 17.18.01**. Its
pre-existing SSH host key was verified. IOx reports Docker **19.03.13-ce**,
libvirt **5.5.0**, four installed applications with three running,
**384 MB available memory** and **21 percent available CPU**. App-signature
verification was already disabled and remained unchanged.

The planned substrate test used two newly owned applications, each bounded to
128 MB, 100 CPU units, one vCPU and 10 MB persistent disk. They had no TCP
listener, issuer credentials or runtime socket. Both would use identical
application-data paths with different non-secret challenges, checking for
accidental sharing through marker files, Unix sockets and app-scoped data copy.
Only the existing AppGigabitEthernet trunk was selected for app-local network
attachment; no shared interface, VLAN, address or routing configuration changed.

The first application installed successfully, but IOS XE rejected activation:

```text
Given option 'security-opt' is not supported!
```

A revised fixture set and verified Linux `no_new_privs` across every Go runtime
thread before accessing files or sockets. Its Linux tests passed, including
existing and subsequently scheduled threads. That restriction applies to the
probe process; it does not supply a container-wide security policy for arbitrary
applications. The revised fixture retained Docker's capability-drop request.
IOS XE then rejected activation with:

```text
System cap:'all', asked is not User configurable in app:...
```

This confirms rejection of **blanket capability dropping** on this target.
It does not prove that every individual capability option is unsupported. No
fallback to default application privileges was attempted. The next hardware
experiment needs a supported, explicit capability profile before activation.

Cisco documents individual capability dropping with `--cap-drop setfcap`.
That example does not qualify this switch/release, and a CPU/memory `custom`
resource profile is not a security profile. The observed `all` rejection also
says nothing about which capabilities an application actually receives.
[Cisco IOx application management](https://developer.cisco.com/docs/iox/app-management/),
[IOS XE runtime configuration](https://www.cisco.com/c/en/us/td/docs/ios-xml/ios/prog/configuration/1718/b-1718-programmability-cg/m_1717_prog_application_hosting.html).

The initial failed attempt required explicit ownership-specific recovery after
the harness conservatively treated the missing state transition as uncertain.
Subsequent attempts recognized the terminal rejection and cleaned up
automatically. **All owned applications, configuration and staging files were
removed.** All four baseline applications retained their states; CAF remained
stable, and 384 MB/21 percent reservation headroom was restored.

See the [IOS XE evidence](evidence/spiffe-feasibility-2026-12-06/iosxe/README.md),
[final admission result](evidence/spiffe-feasibility-2026-12-06/iosxe/substrate.json)
and [initial recovery](evidence/spiffe-feasibility-2026-12-06/iosxe/substrate-attempt1-recovery.json).

Docker 19.03 is not an established version blocker: SPIRE 1.16.0's pinned
client supports API 1.40 as its minimum. The actual device Docker API was not
accessed or negotiated. Local process/cgroup visibility, access to the matching
runtime inspection API, private socket delivery, SPIRE executable compatibility
and resource fit still require device tests. The observed spare capacity is
not a measured agent budget.

The current CVK driver supplies application correlation labels and static run
options. It does not provide a qualified Workload API mount, local SPIRE agent
lifecycle, renewable credential delivery or independently verified running-image
identity. A Kubernetes worker process cannot attest a remote device process.
The disposable applications used direct device CLI operations; CVK reconciliation
and Pod-recreation behavior were not qualified by these attempts.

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

## Next gate

The next non-activating discovery uses an **existing, trusted CAF management
profile** for this pilot. Its endpoint and HTTPS trust are not established by
the IOS SSH credentials alone:

```text
ioxclient --profile <existing-pilot-profile> platform capability
ioxclient --profile <existing-pilot-profile> platform docker-opts --options "--cap-drop setfcap"
ioxclient --profile <existing-pilot-profile> platform docker-opts --options "--cap-drop ALL"
```

These documented queries establish advertised capabilities and option validation,
not effective enforcement. Measure the supported policy's effective, permitted
and bounding sets before any voluntary application restriction, including new
exec processes. Further cooperative capability clearing in our probe would not
qualify arbitrary hosted workloads.
[Cisco platform queries](https://developer.cisco.com/docs/iox/platform-management/),
[profile configuration](https://developer.cisco.com/docs/iox/profiles/).

Continue feasibility in this order:

1. Qualify a vendor-supported IOS XE capability profile and agent/delivery
   location. Distinguish device-enforced policy from application self-restriction.
   Unsupported workload requirements must be rejected explicitly.
2. With that profile, complete the two-application private-delivery experiment:
   identical paths with independent positive controls, app-scoped file delivery,
   effective mounts/permissions and ownership-specific cleanup. Do not treat
   an APP_DATA name or a missing file alone as proof of isolation.
3. Establish the exact local PID/cgroup/runtime/socket boundary, or separately
   assess a broker with protected per-instance enrollment and delivery. A
   forwarded Workload API from another kernel is not process attestation.
4. Exercise actual A/B SVID issuance, sibling denial, copied metadata, immutable
   image selection, Pod/app-ID recreation, renewal, expiry, authorization and
   direct-network bypass on the switch. Qualify resource use and restart behavior.
5. Obtain a Nexus target and trusted access profile before the comparison can
   become hardware validation.

Stage 0 remains incomplete. The [implementation plan](spiffe-workload-identity-plan.md)
is gated on hardware identity/isolation evidence. No issuer or SPIRE agent was
deployed to the Cisco device, and no product implementation has begun.

## Validation retained on the branch

The IOS XE transport tests, helper race tests and vet/build checks passed.
The real Linux all-thread privilege-guard test passed. The separate SPIRE client
module's vulnerability scan reported no vulnerabilities; this is not a scan of
all CVK dependencies. Four reference-harness timeout/redaction/cleanup tests and
the inventory parser checks passed. Package, source and harness hashes match the
retained evidence. The strict documentation build passed.

Hardware activation failures remain recorded as failures; passing local tests
and clean teardown do not turn them into an isolation qualification.
