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

Every Linux invocation first sets `PR_SET_NO_NEW_PRIVS=1` and verifies
`PR_GET_NO_NEW_PRIVS=1` before parsing artifact paths or creating/inspecting any
files or sockets. Because this Linux flag is thread-scoped, the static Go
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
the lab recipe may omit that unsupported option only while retaining
`--cap-drop=ALL` and requiring this guard's verified output. No automatic
runtime-policy weakening or fallback is implemented by the probe.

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

`--delivery-check` reads only `/data/delivery.challenge` and
`/data/appdata/delivery.challenge`. These must be the operator-copied nonsecret
probe challenge plus newline. It does not print file contents. A wrong or
foreign marker remains `other_fixture`, not a successful copy result.

Optional `--sibling-root <exact-known-directory>` checks the same fixed fixture
artifacts at that location. Supply only a known probe location. No sibling path
is guessed, enumerated or discovered. Own and sibling results remain separate:
`fixture_observed` with challenge-match booleans, `permission_denied`,
`not_found`, `connection_refused`, `timeout`, unexpected fixture/type, or
`execution_error`. An inspect command returns JSON even when checks fail; its
exit status alone is not a pass. Read `own_positive_control` and each result.

The output includes UID/GID, selected capability flags and whether any
capabilities are set, NoNewPrivs/Seccomp, fixed `/proc/self/ns/*` namespace inode
IDs, hashed own cgroup-path clues, and selected mount flags/filesystem type for
the requested paths. It omits raw cgroup paths, mount backing paths/sources,
file contents, environment and detailed exception text. Missing Linux `/proc`
information is reported explicitly; a local macOS unit test is not a Linux
metadata or device qualification.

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
