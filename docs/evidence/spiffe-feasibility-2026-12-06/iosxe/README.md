# IOS XE pilot evidence and isolation blockers

Assessment date: 6 December 2026. Target: the operator-selected local IOS XE
pilot. Access used the existing SSH known-host entry and credentials supplied
for this assessment. Credentials, pre-existing application names, serial numbers and raw
configuration responses are not retained.

## Inventory baseline

The inventory-only probe completed over verified SSH. It ran only fixed `show` commands
and session-local pagination settings. No application was installed, entered,
started, stopped or reconfigured; device configuration was unchanged.

[`inventory.json`](inventory.json) contains the final sanitized observation:

| Observation | Result |
| --- | --- |
| Switch model | C9300-24UX |
| IOS XE version | 17.18.01 |
| IOx services | CAF, HA, IOxman and secure storage running |
| Docker daemon | 19.03.13-ce, running |
| Libvirt | 5.5.0, running |
| Installed applications | Four: three RUNNING, one DEPLOYED |
| Available IOx memory | 384 MB at observation time |
| Available IOx CPU | 21 percent at observation time |
| Storage | 91,687 MB available of 112,487 MB |
| Application signature verification | Already disabled before this assessment; unchanged |
| Shared-data text | One application detail contains `iox_host_data_share`; this is a lead to inspect, not proof of an effective shared mount |

Text matches for Docker sockets, host PID or privileged flags were absent in
the selected app detail output. Neither presence nor absence of a substring
establishes effective mounts, process privileges or isolation. The current CLI
inventory does not establish a safe resource budget for adding a SPIRE agent.

## Disposable fixture admission attempts

A separate hardware experiment attempted two newly owned applications with
128 MB memory, 100 CPU units, one vCPU and 10 MB persistent disk each. Both
would use identical `/data` marker/socket paths with different non-secret
challenges. The fixtures have no TCP listener, issuer credentials or Docker
socket. Their app-local vNIC uses the existing, already-up AppGigabitEthernet
trunk; the management interface was administratively down and was unchanged.
No shared interface, VLAN, address, route or signing policy was changed.

Only the first application was installed in each attempt. Its archive and
challenge file were transferred from an exact-file temporary HTTP origin and
independently SHA-512 verified through pinned SSH before installation. No
fixture activated or started, so neither the marker/socket controls nor the
app-scoped data-copy test ran on the switch.

| Attempt | Device result | Recovery |
| --- | --- | --- |
| Initial fixture | `security-opt` rejected as unsupported during activation | The harness conservatively retained the DEPLOYED app after a state timeout. An explicit terminal-error observation was followed by exact app/config/file removal. |
| Process-guard fixture | Blanket `cap-drop=ALL` rejected: system capability `all` is not user configurable | Terminal rejection recognized; automatic cleanup restored baseline. |
| Diagnostic repeat | Same capability rejection retained with its exact message | Automatic cleanup restored baseline. |

The revised executable sets and verifies Linux `no_new_privs` across all Go
runtime threads before any fixture access. Actual Linux tests covered existing
and subsequently scheduled threads. It fails closed when the guard cannot be
established. This only restricts the probe process; it cannot establish a
container-wide policy for arbitrary applications. The capability-drop request
was retained, and default privileges were never used as a fallback.

Retained evidence:

- [Final admission result](substrate.json), including the exact capability rejection and successful cleanup.
- [Initial attempt](substrate-attempt1.json) and [explicit recovery](substrate-attempt1-recovery.json).
- [Second attempt](substrate-attempt2.json), before the diagnostic message was retained.
- [Revised package/source manifest](substrate-packages.json) and [build/Linux guard validation](substrate-build-validation.json).
- [Initial package manifest](substrate-attempt1-packages.json) and [build validation](substrate-attempt1-build-validation.json).

All owned applications, configuration and staged files are absent. All four
baseline application states are preserved; CAF is stable, signature policy is
unchanged, and available reservation resources returned to 384 MB/21 percent.
No issuer, SPIRE agent or new shared host mount was installed. These admission
failures are not evidence that all individual capability options are unavailable
or that the hardware cannot support a separately qualified identity design.

## SPIRE compatibility assessment

Docker 19.03 normally implements API 1.40. The actual device Docker API endpoint
was not accessed, so its negotiated API version is not a live observation.
SPIRE 1.16.0's pinned Moby client has API 1.40 as its minimum and normally
negotiates automatically; the attestor's inspected operations do not require
newer optional API fields. No version-only blocker has been established.
[SPIRE dependencies](https://github.com/spiffe/spire/blob/v1.16.0/go.mod),
[pinned client minimum](https://github.com/moby/moby/blob/client/v0.6.2/client/client.go#L105),
[Docker attestor](https://github.com/spiffe/spire/blob/v1.16.0/pkg/agent/plugin/workloadattestor/docker/docker.go).

The attestor requires the local socket peer PID to resolve through `/proc` and
cgroups to the actual container. Its default extractor looks for a container
ID in cgroup membership. A Docker version string, libvirt status or a
Kubernetes virtual Node cannot supply this evidence. Cgroups v2 and Linux 5.3
pidfds are not inherent requirements of this implementation, but the device's
actual kernel, process namespace, socket path, runtime inspection permissions
and executable compatibility remain unqualified.
[Container extraction](https://github.com/spiffe/spire/blob/v1.16.0/pkg/common/containerinfo/extract.go),
[local peer tracking](https://github.com/spiffe/spire/blob/v1.16.0/pkg/common/peertracker/tracker_linux.go).

There is also an image-selector limitation: the pinned Docker attestor inspects
`container.Config.Image`, which can be a mutable tag. It must not be treated as
a measurement of the running image without comparing the actual immutable
container image ID. A final device fixture must use a pinned artifact and
verify how IOx maps that package to the running container image.

## What the pilot has not proved

No device application has obtained a SPIFFE identity in this assessment.
Sibling denial, key isolation, private Workload API access, live rotation,
expiry, registration withdrawal and plaintext bypass denial on IOS XE are
**unproven**. The Linux reference is not a substitute for these hardware tests.

Current CVK translation does not provide a qualified socket projection or
agent deployment path. An agent in the Kubernetes worker cannot attest remote
IOS XE processes. Deploying a host-visible agent would require an explicit,
supported privilege/mount and resource contract. That contract was not assumed
or introduced through arbitrary Docker run options.

Cisco documents application data directories and application-scoped file
management, but also examples using shared host storage. An APP_DATA name or
`/data` path does not establish private backing storage. The existing
shared-data text makes that distinction relevant to this target. File-copy
support alone does not demonstrate atomic live key rotation, recipient binding
or cleanup after app-ID reuse.
[Application data](https://developer.cisco.com/docs/iox/application-development-concepts/),
[file management](https://developer.cisco.com/docs/iox/app-file-management/),
[shared host storage example](https://developer.cisco.com/docs/app-hosting/getting-started/).

## Required hardware experiment before implementation

First establish a vendor-supported capability profile and agent/delivery
layout for this exact SKU/release. Both `security-opt` and blanket capability
dropping were rejected; do not silently discard unsupported requirements or
replace device enforcement with assumptions about application cooperation.

With that profile, repeat the bounded two-application experiment without
stopping or resizing existing applications. Demonstrate independent positive
controls at identical mounted paths, app-scoped delivery, effective permissions
and namespace boundaries. Then qualify supported local process/runtime
inspection, actual SVID issuance, sibling denial, immutable image selection,
rotation, recreation, expiry and direct-network bypass.

If only a broker or agent inside each app is viable, separately bind enrollment
and private delivery to the exact instance. Ordinary run-option environment
variables are not a credential-delivery solution. File-copy support alone does
not establish atomic live rotation or safe cleanup after app-ID reuse.

The result is **no-go for product implementation** until physical
identity/isolation evidence exists. It is not evidence that the C9300 is incapable.

## Reproduction

The lab probe is
`internal/drivers/iosxe/configdriver/transport/spiffe_feasibility_lab_test.go`.
Compile it with `go test -c -tags=lab` for that package, then run the test binary
with `-test.run=^TestLabSPIFFEFeasibilityInventory$ -test.v -test.timeout=4m` and
`CVK_RUN_SPIFFE_FEASIBILITY_LAB=1`.

Supply JSON directly to the test binary's stdin containing `Address`,
`Username`, `Password`, `KnownHostsFile` and `OutputFile`. Use a protected input
or prompt; do not put credentials in command arguments, history, committed
files or evidence. The known-host entry must already be trusted. `go test`
itself does not forward the required stdin in this setup; compile and execute
the binary separately.

The selected commands are version, inventory, IOx status, app-hosting
infrastructure/resources/list, and bounded detail queries for validated app
IDs. Unknown list formats remain unrecognized rather than becoming an empty
inventory. The output contains aggregate states, selected platform facts and
hashed app references; it deliberately omits run options and environment data.
The final live run passed in 4.76 seconds. Temporary credential storage was
removed after the probe.

The test-only substrate sources are `scripts/spiffe-feasibility/iosxe_substrate.py`,
`build_device_packages.py`, `device-probe/` and `device-substrate.md`. The
current recipe reproduces a blocked admission contract on this pilot; it is
not a qualified deployment recipe. The harness requires explicit fixture opt-in,
connection JSON on stdin, a pre-existing trusted SSH host key, an exact package
manifest and an output path. Raw authentication output is not retained.
