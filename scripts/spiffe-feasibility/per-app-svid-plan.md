# Disposable per-app SVID pilot

This is an experimental, off-device preparation path. It is not a production
identity provider, hardware support claim, or TAM/TPM attestation integration.
Only the designated live harness may contact the two newly owned IOS XE test
applications. Existing applications and shared networking remain unchanged.

`per_app_reference.py` runs two separate SPIRE1.16.0 agents and SDK clients in
Linux/amd64 containers, with an off-device SPIRE server. Each agent has its own
one-use join token, nonsecret parent alias, private data volume, and Unix Workload
API socket. Identical `unix:uid:0` selectors are scoped by the separate parents.
There is no shared Docker socket, host PID namespace, or shared agent key.
The operator who provisions bootstrap credentials remains trusted; this does
not prevent that operator from authorizing impersonation.

```sh
python3 scripts/spiffe-feasibility/per_app_reference.py \
  --output /tmp/per-app-reference.json
python3 scripts/spiffe-feasibility/per_app_reference.py --guarded \
  --output /tmp/per-app-guarded-reference.json
```

Both recipes require a Linux ARM64 Docker engine because the server image is
pinned for that platform. The apps use the pinned official Linux/amd64 agent,
under emulation on this reference host. Each app has a 128MiB memory limit with
no swap, one CPU, PIDs64, GOMEMLIMIT64MiB, GOMAXPROCS1 and NET_ADMIN removed.
The unguarded reference asks Docker to set no-new-privileges. The guarded variant
does not: a static launcher sets and verifies it on all Go threads, then replaces
itself with SPIRE. A fixed-path test-only observer records PID1's kernel NNP
flag and agent command separately from the executable link, which names the
emulator on this host. Separately executed SDK clients establish their own NNP restriction.
No claim of zero capabilities or container-wide NNP is made.

The retained first reference run `cvk-per-app-208db28f9f` passed issuance,
parent scoping, different A/B keys, three certificate/key rotations each,
withdrawal of A without disrupting B, and sampled OOM/exit checks. A/B maximum
sampled agent process RSS was117736/117792KiB. These samples exclude transient
SDK client peaks and are not cgroup peak measurements. Successful operation
under the reference limits does not establish physical-device headroom.
Its SDK binary predates the new explicit NNP guard and socket flag; its exact
binary digest is preserved in `per-app-amd64.json` rather than relabeled as a
run of later source. Subsequent guarded results have separate evidence files.

The guarded attempt files are retained, including failures. Attempts1–3 rejected
the private bootstrap before agent execution; attempt3 positively identified
mode0600 with host UID501 instead of the required runtime UID0. The reference
provisioner now sends a root-owned0600 tar entry over private Docker stdin.
This is a test provisioning mechanism, not evidence that CAF preserves those
attributes. Attempt4 passed the complete issuance/rotation/deletion sequence,
but its combined PID1 check failed because it required `/proc/1/exe` to equal
`/spire-agent`. The later observer records the NNP, agent-command, native-agent
executable and emulator-executable facts independently. Earlier evidence is
not rewritten to claim measurements it did not retain.

## Candidate package and bootstrap

`build_svid_packages.py` accepts the exact pinned official agent binary, a
public PEM issuer bundle, explicit issuer IP/port, trust domain, data root and
bootstrap path. It emits two Docker-save archives with no credentials. Public
config, bundle, agent, guarded launcher and guarded SDK client are included.
The pilot requires `/data` as its data root. Two zero-data tar hardlinks,
`/svid-fetch` and `/agent-status`, point to `/probe`; there is one client binary.
The official agent alone is78437656bytes; image storage must be admitted
separately from the proposed10MiB private persistent-data quota. The builder
requires Go1.26.11 and records source, binary and archive digests.

```sh
python3 scripts/spiffe-feasibility/build_svid_packages.py \
  --agent-binary /tmp/verified-spire-agent \
  --public-bundle /tmp/pilot-public-bundle.pem \
  --server-ip 192.168.129.199 --server-port 8081 \
  --trust-domain cvk-iosxe.test \
  --data-root /data --bootstrap-file /data/appdata/join.token \
  --output-dir /tmp/new-svid-packages \
  --go /path/to/go1.26.11/bin/go
```

The bootstrap path above is only a candidate until private CAF delivery proves
the actual mount layout. The builder accepts one explicit clean path beneath
the fixed `/data` root. There is no runtime search or fallback. The launcher
requires a regular0600 file owned by its runtime UID, between1and4096bytes,
and rejects symlinks. It neither changes permissions nor repairs a missing file.
The public image contains no bootstrap token, agent private key or SVID.

For each application, create a distinct nonsecret parent alias and one-use
short-lived token just before authenticated, certificate-verified CAF delivery.
Register only that parent's own workload with `unix:uid:0`; the same Unix UID
in the sibling app must not acquire its registration. Only token bytes go into
that application's private `join.token`. Never use the package HTTP origin,
device flash, command arguments, process environment, shared worker identity,
or retained logs to transport the token. The token can remain in that private
file until disposable app teardown; enrollment consumes its one-use authority.
The memory KeyManager recipe is disposable and does not promise restart recovery.

The launcher executes only:

```text
/spire-agent run -config /config/agent.conf -joinTokenFile <explicit-private-file>
```

It closes off agent stdout/stderr after a fixed guard-status record because
SPIRE errors can include the token-derived primary agent ID. The client emits
only allowed SPIFFE IDs, certificate/public-key fingerprints, expiration,
key/certificate correspondence and fixed error categories:

```text
/svid-fetch
/agent-status
```

The private token and Workload API key never appear in these results. The client
has an8second API deadline. NNP is applied independently on every invocation,
including an app-session execution that did not inherit PID1's process flags.
The argument-free aliases select fixed operations by their executable names;
fetch always uses `/data/agent.sock`. This accommodates the observed native
session interface, which did not forward a quoted multiword probe command as
ordinary argv. The general `/probe` CLI remains available for local reference
tests; the hardware harness permits only the fixed alias commands.
`/agent-status` reads only bounded `/proc/1/status`, `/proc/1/cmdline` and the
fixed `/proc/1/exe` symlink. It returns PID1 NNP, UID, selected NET_ADMIN,
SYS_ADMIN and SYS_PTRACE flags in the reported capability sets, explicit read
status, and executable/command booleans. It does not emit raw command arguments
or process names. Missing fields remain unknown. Native hardware qualification
must require the native agent executable, not the reference emulator allowance.
The newer status operation is qualified by a separate short smoke; the retained
full rotation run predates that observational operation.

Negative issuance requires the precise gRPC `PermissionDenied` code. A generic
client `status=denied` can also mean a transport failure and is insufficient.
The launcher's file metadata check precedes SPIRE reopening the path; this
does not protect against a concurrent writer authorized inside that same app
or the CAF administrator. Those authorities remain part of the bootstrap trust
boundary.

## Hardware gates and acceptance

1. Qualify actual authenticated CAF private upload/readback and per-app path
   isolation, including0600 ownership, before sending real bootstrap material.
2. Use explicit VLAN129 guest0 with DHCP provided by CAF for the Docker-style
   application. Cisco documents platform network setup for this application
   type; actual assigned addressing and issuer reachability still require a
   measured positive control. No DHCP client or NET_ADMIN exception is embedded
   in this package. See [Cisco IOx application types](https://developer.cisco.com/docs/iox/application-types/).
3. Keep the approved named NET_ADMIN drop and measure native capability masks;
   SYS_ADMIN and SYS_PTRACE must also be absent. Prove NNP in both the exec'd
   agent and each client; do not infer it from activation or static validation.
4. Prove A-only and B-only issuance, different keys, key/certificate match,
   sibling file/socket denial with own positive controls, failed token replay,
   wrong issuer bundle rejection, and no privileged host/runtime access.
5. Observe at least three certificate/key rotations, bounded memory/cgroup
   behavior, withdrawal of A while B continues, and new-instance enrollment
   requiring fresh private bootstrap. Existing issued certificates may remain
   valid until expiration; entry deletion is not instantaneous revocation.
6. Remove only owned apps/config/files/server state, verify original app states,
   CAF health and resource baseline, and preserve only sanitized evidence.

DHCP, CAF semantics, IOS XE resource admission, native private-path isolation
and physical SVID tests cannot be inferred from the Docker reference. A
device-signed PCR report would be a separate node-attestation proof: it does
not bind an agent or application instance merely by being signed by that device.
