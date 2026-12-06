# Guarded disposable SPIRE launcher

This standard-library-only helper is for the isolated feasibility pilot.
Build with Go1.26.11, `CGO_ENABLED=0`, `GOOS=linux`, `GOARCH=amd64`.
It does not contact a device or provision bootstrap credentials.

The only accepted command is:

```text
/agent-launcher --bootstrap-file /data/appdata/join.token
```

The path must be explicit, clean and absolute. Before inspecting it, the launcher
sets `PR_SET_NO_NEW_PRIVS` across all Go runtime threads and verifies
`PR_GET_NO_NEW_PRIVS`. Linux preserves this restriction across exec and in
descendants. The launcher then requires a regular, nonempty file of at most
4096bytes, owned by its UID, with mode0600. It rejects symlinks and does not
change permissions or attempt another path.

After one fixed JSON status record, it redirects stdout/stderr to `/dev/null`
and replaces itself with the fixed `/spire-agent` executable using the fixed
public `/config/agent.conf` and the explicit join-token file. Only
`GOMEMLIMIT=64MiB` and `GOMAXPROCS=1` are forwarded as environment variables.
SPIRE logs are suppressed because errors can include the token-derived agent
identity. The separate guarded SDK client supplies sanitized issuance evidence.
An exec failure exits without serializing an exception or credential.

NNP does not remove existing capabilities, make the whole container obey that
policy, attest a physical device, or prove sibling filesystem isolation.
Runtime capability masks and private CAF delivery remain independent gates.
An application-session client is a separate process and must apply its own
guard; this is implemented in `../reference-client`.

Pure helper tests cover guard failures and verification mismatch, explicit path
validation, and rejection of missing, symlink, public-mode, empty and oversized
bootstrap files. Non-Linux execution fails closed. The guarded Docker reference
additionally observes PID1's kernel NNP flag and agent command after exec. The
executable link names the emulator on the reference host and is recorded as
such; native IOS XE execution remains a separate qualification. This is
distinct from merely checking the launcher's own status.
