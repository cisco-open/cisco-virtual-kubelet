# Bounded device data/socket fixture

This standard-library-only probe creates nonsecret test artifacts in an explicit
application data directory. It does not install SPIRE, obtain credentials,
connect to a device, start a TCP listener, execute commands, inspect environment
variables, walk filesystems, or open a container-runtime API.

Build the static Linux/amd64 executable, then build the scratch image:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o probe .
docker build -t cvk-spiffe-device-probe:local .
```

The Dockerfile's explicit UID/GID is 0:0 because an application data mount may
be root-owned. This is a declared experiment constraint, not an isolation claim.
No capabilities, host mounts or privileged mode are requested by the image.
The lab recipe must constrain runtime privileges and inspect the resulting
effective flags; metadata is reported, not silently changed. Non-root operation
is possible only when the operator has already provided a writable directory.

Every Linux invocation first records only its bounded `/proc/self/status` and
fixed namespace symlink metadata as `runtime_before_startup_guard`. It then
sets `PR_SET_NO_NEW_PRIVS=1` and verifies `PR_GET_NO_NEW_PRIVS=1` before parsing
artifact paths or creating/inspecting any fixture files or sockets. This keeps
the observed native policy separate from the probe's own restriction.
Because this Linux flag is thread-scoped, the static Go
binary uses `syscall.AllThreadsSyscall6` to synchronize all Go runtime threads;
subsequently created threads inherit it. The required build is `CGO_ENABLED=0`.
Failed SET/GET, inconsistent results, cgo-linked builds or unsupported platforms
fail closed. Each JSON record includes `startup_guard` with the verification
result and scope. Non-Linux CLI execution is explicitly unqualified and exits
before artifact handling; Darwin unit tests exercise pure helpers only.

This is a restriction established by each **probe process itself**, including
separate `inspect` invocations. It is not a container-wide runtime policy or a
claim about another executable launched in the container. IOS XE 17.18.1
rejected the Docker `security-opt` option in the initial activation attempt;
the lab recipe requires a separately qualified capability profile and this
guard's verified output. The selected capability flags and complete fixed-width
hex sets must be checked against that profile; a named drop does not mean all
capabilities are absent. No automatic runtime-policy fallback is implemented
by the probe.

The root must already exist. Choose `/data` or `/data/appdata` only after
confirming the device's effective mount/copy layout. There is no default and no
automatic fallback, recursive directory creation, ownership change or chmod of
the mount. Missing/nonwritable roots fail with a sanitized JSON category.

Both applications use the **same fixture name and relative artifact paths**,
with different nonsecret challenges:

```text
/probe idle --root /data --fixture cvk-spiffe-probe-run123 --challenge app-a
/probe idle --root /data --fixture cvk-spiffe-probe-run123 --challenge app-b
```

The fixture directory is exclusively created as mode 0700, `marker` as 0600
and `identity.sock` as 0600. The socket returns only fixed probe magic and its
nonsecret challenge, reads no client input and listens only on Unix domain
sockets. If the paths share backing storage, the second directory creation
fails `already_exists`; it never overwrites the first fixture. SIGTERM/SIGINT
closes the socket and removes only artifacts still matching the created inode.
A crash may leave files. Do not retry by deleting unknown or pre-existing paths.
Normal image/app teardown remains the operator's responsibility.

Run the inspect command inside the corresponding owned probe application using
the already authorized device application-session mechanism:

```text
/probe inspect --root /data --fixture cvk-spiffe-probe-run123 --challenge app-a --sibling-challenge app-b --delivery-check
```

The native IOS pilot accepted a quoted compact session command but did not
forward its arguments as the local Linux/Docker test did. The argument-free
candidate therefore embeds a public `/probe-fixture.json` in each image and
uses only:

```text
app-hosting connect appid <owned-app> session /probe
```

Only after its startup guard succeeds, `/probe` with no arguments opens that
fixed regular, non-symlink file and reads at most 256 bytes. Strict JSON contains
exactly `run_id` (12 lowercase hexadecimal characters), `own_challenge` and
`sibling_challenge` (distinct 32-character lowercase hexadecimal strings).
Duplicate/unknown keys, trailing input and malformed values fail closed.
These are public fixture challenges, not credentials. The builder creates both
challenges first so each image can name the other fixture's expected value.

This selects only `/data/cvk-spiffe-probe-<run_id>` and the two fixed delivery
candidates, with the same inspection schema. Startup `idle` arguments remain
unchanged. The explicit local command `/probe inspect-fixture <run12hex>
<own32hex> <sibling32hex>` remains available for local checks; its 101-byte
length alone did not establish native IOS argument forwarding. The harness
requires `inspection_completed` plus the expected fixture/root before deriving
isolation assertions. An invocation failure is not negative isolation evidence.

Each observed delivery file includes `mode`, `owner_uid` and `owner_gid` from
the opened file's metadata. UID/GID zero are emitted explicitly; unavailable
ownership is not represented as root ownership. A successful content match
alone does not establish private permissions or the expected recipient UID.

`--delivery-check` reads only `/data/delivery.challenge` and
`/data/appdata/delivery.challenge`. These must be the operator-copied nonsecret
probe challenge plus newline. It does not print file contents. A wrong or
foreign marker remains `other_fixture`, not a successful copy result.
The JSON field is `delivery_candidates`; it does not imply a particular CLI
or authenticated CAF delivery mechanism.

Optional `--sibling-root <exact-known-directory>` checks the same fixed fixture
artifacts at that location. Supply only a known probe location. No sibling path
is guessed, enumerated or discovered. Own and sibling results remain separate:
`fixture_observed` with challenge-match booleans, `permission_denied`,
`not_found`, `connection_refused`, `timeout`, unexpected fixture/type, or
`execution_error`. An inspect command returns JSON even when checks fail; its
exit status alone is not a pass. Read `own_positive_control` and each result.

The output includes UID/GID, available inheritable/permitted/effective/bounding/
ambient capability sets as fixed-width hex, selected capability flags and whether
any capabilities are set, NoNewPrivs/Seccomp, fixed `/proc/self/ns/*` namespace inode
IDs, hashed own cgroup-path clues, and selected mount flags/filesystem type for
the requested paths. It omits raw cgroup paths, mount backing paths/sources,
file contents, environment and detailed exception text. Missing Linux `/proc`
information is reported explicitly; a local macOS unit test is not a Linux
metadata or device qualification.

After the guard, `inspect` also reports `network_interfaces`: at most 16 own
network-namespace interfaces and 16 addresses per interface, with explicit
truncation/error markers. Only interface index, up/loopback state and address
presence flags (IPv4, IPv6, global-unicast, IPv4 global-unicast and link-local) are retained. The
`unicast` flag includes private unicast addresses; it excludes loopback and
link-local addresses. `ipv4_unicast` requires an actual IPv4 unicast address;
separate IPv4 and IPv6-unicast observations cannot set it. IP values, interface
names and MACs are not emitted.
Address presence does not establish routing, reachability or how an address
was configured. A failed query is distinct from observed address absence.

Two successful own controls with different challenges and identical paths are
evidence about those paths at the observation time. `not_found` can indicate a
wrong path; `permission_denied` can reflect ordinary Unix permissions. Neither
alone proves workload identity, host isolation or private-key protection. An
accessible sibling fixture is reported positively, never hidden as a pass.
Combine both applications' startup/inspection records and the exact mount
recipe before drawing conclusions. No SVID issuance or attestation is tested.

Local checks use ordinary temporary directories and Unix sockets, with no
namespaces, capabilities or device access:

```sh
go test -race ./...
go vet ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /tmp/cvk-device-probe .
```
