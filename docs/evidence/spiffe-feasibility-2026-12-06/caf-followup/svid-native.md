# Native IOS XE per-application SVID pilot

Run `eed868762ee8` passed all **10 assertions** on 6 December 2026,
21:49:49–21:56:51 CET. The target was the authorized C9300-24UX running
IOS XE 17.18.01. This was a disposable feasibility experiment, with no CVK
production implementation change.

The [issuer results](svid-native.json) and
[device lifecycle](svid-native-lifecycle.json) record the observations.
The preceding [v5 substrate qualification](substrate-v5.json) supplied the
measured private delivery path, ownership, permissions, capability and network
gates; it is a separate experiment.

## What ran and passed

Two newly owned apps each ran a native Linux/amd64 SPIRE 1.16.0 agent under
128 MB, 100 CPU units, one vCPU and 10 MB persistent-disk reservations.
The accepted runtime profile was
`--cap-drop=net_admin -v $(APP_DATA):/data`, with app-local VLAN 129/guest 0
configuration and no static address. No shared network configuration changed.

Both apps were activated before any join token was minted. Each then received
its own fresh, 120-second bootstrap token through pinned CAF HTTPS and an exact
readback. The launcher required `/data/join.token` to be a regular, UID-0,
mode-0600 file. Separate parent identities constrained the two registrations;
both registrations used `unix:uid:0` with a 60-second X.509 SVID TTL.

Argument-free `/svid-fetch` and `/agent-status` image aliases worked through
native IOS sessions. PID 1 was `/spire-agent`, without emulation, with UID 0
and inherited `NoNewPrivs=1`. The selected `net_admin`, `sys_admin` and
`sys_ptrace` bits were absent from the observed effective, permitted and
bounding masks. These facts were checked before and after the rotation phase.

Each app fetched only its assigned SPIFFE ID. Each produced **four distinct
certificate fingerprints and four distinct public-key fingerprints**: initial
issuance plus three rotations. Every observed key matched its certificate,
and the two apps' observed key sets did not overlap. After deleting A's
registration, a new A fetch returned exactly `PermissionDenied`; B's new fetch
still returned its own valid SVID.

The pinned ARM64 issuer ran off-device in a unique Docker bridge network.
Its only published listener was `192.168.129.199:64265` to container TCP 8081.
Successful enrollment and rotation demonstrate connectivity to that listener
for this run; DHCP lease attribution, renewal and longer-term availability were
not measured.

## Cleanup and credential boundaries

Cleanup passed. The lifecycle required exact restoration of the starting app
inventory, removal of both owned apps, their app-local configurations and
staged archives, stable CAF and unchanged signature policy. The baseline four
apps remained; available memory/CPU returned from **384 MB/21 percent** to
**384 MB/21 percent**. Existing signature verification was disabled and was
not changed. Device cleanup preceded removal of the owned issuer, network and
temporary host directory. The two public package archives totalled
182,927,360 bytes; admission also required 64 MiB free flash reserve.

Connection credentials and join tokens were not written to host evidence,
archives, command arguments or HTTP delivery. The private bootstrap file
**did exist on the device until owned-app teardown**. Neither filesystem
deletion nor clearing Python references proves secure zeroization. Public
package artifacts were retained outside the repository; issuer private state
was confined to its removed temporary container storage.

## Limits

- This tests separate, trusted per-app agents and parent-scoped UID selectors.
  It does not attest a remote container ID, Kubernetes Pod UID or individual
  process independently of the runtime creator and CAF administrators.
- The launcher imposes NNP on its own process tree. This is not a platform
  policy enforcing NNP for arbitrary application images; other capability
  bits remain available under the measured runtime profile.
- Registration withdrawal denies a new Workload API fetch. It does not revoke
  already issued certificates or terminate established TLS sessions. B's
  post-withdrawal fetch may use its agent's current cached certificate.
- No application mTLS listener, authorization policy, network-bypass denial,
  token-reuse negative test or TAM/PCR-based enrollment was exercised.

## Reproduction and provenance

Re-execution changes the device and requires the same authorized target,
trusted SSH/CAF settings, resource headroom and reviewed substrate gate. Supply
the connection JSON privately on standard input; do not put credentials in the
command, environment or a committed file. Its required fields are `Address`,
`Username`, `Password`, `KnownHostsFile`, `CAFCertificateFile` and
`CAFLeafSHA256`; obtain trust material independently as described in the
[CAF qualification](README.md). Use new output/package paths:

```sh
python3 scripts/spiffe-feasibility/run_iosxe_svid.py \
  --substrate-gate docs/evidence/spiffe-feasibility-2026-12-06/caf-followup/substrate-v5.json \
  --agent-binary /private/tmp/cvk-spiffe-agent-amd64-yo1f3o_j/spire-agent \
  --go /Users/johalley/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.11.darwin-arm64/bin/go \
  --bind-address 192.168.129.199 \
  --packages-dir /private/tmp/cvk-iosxe-svid-packages-example \
  --output /private/tmp/cvk-iosxe-svid-example.json
```

The builder pins the official SPIRE agent binary and image, requires exactly
Go 1.26.11, and records archive/source digests. The [public package manifest](package-provenance-svid-native.json) is retained
with this report; the original also remains in the external package directory.
At documentation time, its **14 source hashes all matched** the current
builder, launcher and SDK probe sources. The recorded orchestrator, lifecycle,
substrate-gate, lifecycle-evidence and package-manifest hashes also matched.

| Artifact | Recorded SHA256 |
| --- | --- |
| Orchestrator | `2c03dcbe70789fc59efc27109c4014c73e30a46f0de4344e50ffbe68f9e75b46` |
| Device lifecycle helper | `40f102ea923755bd52c02a63302e71f7113e8bc1ebe5438795f73e4c92441c9f` |
| Package manifest | `16138bf695a4f589782c4bffd679a0a8c7336c0b0959ac5a40ab6c609d913800` |
| Native SPIRE agent binary | `b5a35df17f4491c55e5f37d2e34e35bfa81f4199311c9932cd6b174145ced9ce` |
