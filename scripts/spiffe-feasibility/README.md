# Disposable SPIRE reference experiment

For the separate pinned-source CSR binding and issuer expiry experiment, see
[agent/issuer integration](spire-integration/README.md). It exercises upstream
signing paths without contacting a device or changing CVK product code.

This reference checks real SPIRE Workload API issuance on a disposable Linux
ARM64 Docker engine. It does not contact a Cisco device, change CVK production
code, or qualify IOS XE/NX-OS support. The corresponding physical-device
feasibility decision is in [the findings](../../docs/spiffe-feasibility-findings.md).

Prerequisites are Python 3, Go 1.26.11 (or automatic toolchain download), Docker
CLI access to a Linux ARM64 engine with host PID/cgroup support, and access to
the public Go module proxy and official GHCR images. The harness requires
powerful runtime access: the agent sees host PIDs and cgroups and can access
the Docker API. A read-only Docker socket mount **does not make the API
read-only**. Run only on an authorized disposable/test engine.

From the repository root:

```sh
python3 scripts/spiffe-feasibility/reference.py \
  --output docs/evidence/spiffe-feasibility-2026-12-06/reference/docker-arm64.json
```

The recipe creates a unique internal network, socket volume, scratch probe
image, server, agent and four workload containers. It publishes no host ports.
Workloads have no network, Docker socket, host PID namespace or bootstrap
credential mount. Their only mount is the Workload API socket volume. Named
resources are removed in `finally`, including containers whose creation
succeeded but start failed. Official pulled image layers and normal Go caches
may remain cached; no global Docker prune is performed. SIGKILL or loss of the
Docker daemon can prevent cleanup; use the reported unique run ID to inspect
only that run's `cvk.spiffe.experiment` label and remove its named resources.
Ordinary external commands have a 30-second timeout, pulls/builds have longer
explicit limits, and cleanup attempts each named resource with a 15-second
limit even if an earlier removal fails. Cleanup is best effort when the daemon
is unavailable; a rotation observation window is not a whole-run time bound.

An ephemeral, single-use, 120-second join token enrolls the reference agent.
It is a lab bootstrap, not device attestation. The token exists only in a
temporary owner-only directory and a file mounted into the agent; it is not
put in process arguments or evidence. The probe never serializes a private
key, certificate or token. Output contains SPIFFE IDs, registration IDs,
public-key/certificate SHA-256 fingerprints, expiry times and pass/fail data.
Error diagnostics use fixed allowlisted Boolean flags, not raw server/agent
logs, because those logs may contain enrollment material.

## Pins and verification

- [SPIRE v1.16.0](https://github.com/spiffe/spire/releases/tag/v1.16.0), published
  5 November 2026, source `872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa`.
  `reference.py` pins official ARM64 platform manifests by digest and checks
  both binary versions. This does not claim cosign/signature verification.
- [go-spiffe v2.10.0](https://github.com/spiffe/go-spiffe/releases/tag/v2.10.0),
  published 27 November 2026, source
  `5abbbd987c15ac4371e4c5c9e0f4abcc34864aec`.
  Its gRPC minimum is 1.85.0; shared `x/net`, `x/sys` and `x/text` dependencies
  meet the main repository's current baseline. The helper is an independent
  Go module and introduces no production dependency.
- The scratch probe is launched by immutable image ID. SPIRE 1.16's
  [Docker attestor](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/plugin/workloadattestor/docker/docker.go#L164)
  inspects `Config.Image` for the image-config digest; it does not inspect the
  running `Image` field. The harness asserts both fields equal its selected
  immutable image ID. A mutable tag could move and is not qualified here.

The helper can be independently checked from `reference-client/`:

```sh
GOTOOLCHAIN=auto go vet ./...
GOTOOLCHAIN=auto CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /tmp/cvk-spiffe-probe .
GOTOOLCHAIN=auto go run golang.org/x/vuln/cmd/govulncheck@v1.7.0 ./...
```

Failure handling can be checked without Docker from the repository root:

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/spiffe-feasibility -p test_reference.py
```

## Assertions and boundaries

Distinct registrations combine real caller `unix:uid`, runtime-inspected
Docker instance label and immutable image-config digest selectors. A and B
receive only their respective identity, with different keys. The probe checks
that each delivered private key's public component matches its certificate.
A third container copying A's label while retaining B's UID is denied.

A fourth container deliberately models the trusted runtime creator: it copies
both A's UID and label and **does receive A's identity and key**. This observed
limitation is an expected assertion, not a successful attack-prevention claim.
The selector set does not establish a unique immutable container ID. Labels
and UIDs are safe authorization inputs only when the runtime creator controls
them under trusted policy; an untrusted deployer who can assign both is not
isolated by this recipe. The server, agent, runtime and their administrators
remain part of the trusted computing base.

The bounded rotation check observes four distinct certificate and public-key
fingerprints (three successive rotations) with 60-second SVID TTLs. Deleting
A's registration must stop subsequent A fetches while B remains authorized.
This does not revoke already-issued certificates or established sessions.
Peer mTLS authorization, live stream withdrawal, issuer trust rollover,
device reboot, Pod replacement and device enrollment remain unqualified.

Memory observations are summed process RSS from `docker top -eo pid,rss`, sampled
after fetches. The last sample and observed maximum are not guaranteed process
high-water marks; idle probe memory excludes transient fetch peaks and real
application load. Unavailable RSS is recorded as `null`. These host measurements
cannot establish the IOS XE application memory/CPU budget.

The recorded 6 December run's original RSS-only sampler was rejected by the
Docker CLI, which requires a PID column. Its main evidence therefore records
`null` RSS. The separate `docker-arm64-memory.json` contains three independent
numeric PID/RSS snapshots of that same run; the recipe now requests both
columns. This sampler correction does not change attestation or issuance.
After the identity run completed, bounded-command/error-sanitization and
cleanup-continuation handling were added and verified with mocked failure
tests. The recorded real identity checks were not repeated for those harness
failure-path changes.
