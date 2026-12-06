# Disposable IOS XE private-path experiment

**Pilot result: blocked at activation.** IOS XE 17.18.01 on the C9300
rejected `security-opt` and then `cap-drop=ALL`. All owned fixtures were
removed. The recipe below records the attempted contract; it is not a qualified
device deployment recipe. See [the findings](../../docs/spiffe-feasibility-findings.md)
before adapting any runtime requirement.

This recipe builds two new, small application probes. It does not install
SPIRE or qualify workload attestation. Do not execute it against an unselected
device. The current authorized pilot is the C9300-24UX at `10.1.1.1`;
existing applications and global device configuration are outside this recipe.

## Build and artifact ownership

From the repository root, select a new output directory outside the checkout:

```sh
python3 scripts/spiffe-feasibility/build_device_packages.py \
  --output-dir /private/tmp/cvk-spiffe-substrate-packages-20261206-v2 \
  --go "$(go env GOROOT)/bin/go"
```

The builder requires Go 1.26.11 or newer and records the actual compiler;
`--go` avoids silently using an older base compiler beneath automatic
toolchain selection. It compiles the stdlib-only probe as static Linux/amd64, baseline
GOAMD64=v1. It creates two Docker-save archives with one executable, `/probe`,
unique image configuration IDs, run/instance labels and distinct non-secret
challenges. Both use the **same** `/data/cvk-spiffe-probe-<run>` directory and
the same marker/socket names. Exclusive creation must fail if those locations
share backing storage. No shell, TCP listener, bootstrap credential or issuer
client is included. `packages.json` supplies exact app IDs, filenames, hashes,
image IDs, startup arguments and challenges. An existing output directory is
rejected. The image user is root **inside the new container**, with all
capabilities dropped. Before either `idle` or `inspect` touches fixture files
or sockets, the static Go probe sets Linux `PR_SET_NO_NEW_PRIVS` across all Go
runtime threads and verifies `PR_GET_NO_NEW_PRIVS`; a failure stops the probe.
This process guard applies to the probe and its descendants. It is not a
container-wide runtime policy. The manifest records
`probe_process_restriction: linux_all_threads_no_new_privs_verified`, source
hashes and the binary hash. The lifecycle harness must reject older manifests
without that guard contract. The fixture receives no host namespaces,
inspection mounts, runtime socket or privileged option.

The first device attempt rejected Docker `--security-opt=no-new-privileges`
during activation and remained DEPLOYED. That option is omitted from the new
packages' required runtime options; `--cap-drop=ALL` remains. The failed
attempt's artifacts are retained separately and are not overwritten or reused.

The format follows the device-qualified
[November builder](../../docs/evidence/standard-iosxe-2026-11-06-upgrade-rollback/harness/build_payloads.py.txt).
Do not run the old qualification's preparation or cleanup scripts: they change
trustpoints and refer to historical resources.

The builder also emits one non-secret delivery challenge file per app, with
independent hashes and the exact `delivery.challenge` relative destination.
Serve only the two package archives in `serve_files` from a temporary origin on
the approved lab host. The current Mac interface is `192.168.129.199`; choose an
unused port and route only those archive filenames in `packages.json`. Delivery
challenge files use the authenticated CAF HTTPS path below; they are not served
over HTTP or staged in switch flash. No secret files are served.
The switch must verify the independently retained SHA512 over pinned SSH
**before installation**. HTTP alone is not artifact authentication.

The immutable v3 artifacts for run `7e67b5ea9643` predate this metadata correction:
their manifest still lists challenge files in `serve_files` and records delivery
`flash_path` fields. The v3 harness served only archives and selected CAF HTTPS
for private delivery; those stale fields did not describe the executed route.
Keep the original manifest and build hashes intact when reviewing that attempt.
New builds emit archive-only `serve_files` and no delivery flash path.

## Preconditions and admission

Capture `show app-hosting list`, `show app-hosting resource`, `show app-hosting
infra`, and selected original application states. Require a recognized
inventory, stable CAF, and both generated app IDs and flash filenames absent.
An existing app with a matching name is a collision, not an adoptable fixture.
Keep the baseline and the exact generated ownership manifest outside device
configuration. Do not reuse the CVK driver's `cvk0000_` app-ID namespace.

Proposed per-app limits are `cpu 100`, `memory 128`, `vcpu 1`, and
`persist-disk 10`. These are documented custom-profile settings, not measured
runtime limits. The observed 384 MB spare permits nominal 256 MB reservation
with 128 MB remaining. Recheck before each activation: require at least
384 MB before A and 256 MB before B, and at least 128 MB after both. Stop on
resource rejection or unexpected pressure; never resize/stop an existing app.
CPU percent is not CPU units: do not infer a conversion from `21 percent`
alone. Confirm native resource admission, keep a recorded CPU headroom floor,
and observe `show app-hosting utilization appid <owned-id>` after each start.

## Exact command sequence

The following are **IOS CLI lines**, not local-shell commands. Substitute only
validated values from `packages.json`; preserve `$(APP_DATA)` literally.
Use the already verified SSH host key and bounded interactive CLI sessions.
Recognize parser errors and lifecycle states; never treat an echoed command
or generic prompt as successful execution.

For A, then B, first transfer to an absent, run-owned flash path:

```text
copy http://<existing-origin-address>:<port>/<filename> flash:<filename>
dir flash:<filename>
verify /sha512 flash:<filename>
```

Handle only the expected destination/confirmation prompt. Check exact byte
count and SHA512 against the local manifest. `/sha256` is not a qualified
command on this target. No SCP server, HTTPS trustpoint change or global
signature-policy change is needed for this non-secret, hash-verified transfer.

```text
app-hosting install appid <owned-id> package flash:<filename>
show app-hosting detail appid <owned-id>
configure terminal
app-hosting appid <owned-id>
app-resource profile custom
cpu 100
memory 128
vcpu 1
persist-disk 10
exit
app-resource docker
prepend-pkg-opts
run-opts 1 "-v $(APP_DATA):/data"
run-opts 2 "--cap-drop=ALL"
exit
app-vnic AppGigabitEthernet trunk
guest-interface 0
end
show app-hosting resource
app-hosting activate appid <owned-id>
show app-hosting detail appid <owned-id>
app-hosting start appid <owned-id>
show app-hosting detail appid <owned-id>
show app-hosting utilization appid <owned-id>
```

Require DEPLOYED, then ACTIVATED, then RUNNING in order, and inspect effective
mount/capability evidence before accepting results. Image options are fully
constructed by this builder; no unreviewed package runtime options are merged.
Do not set the automatic `start` configuration leaf, which could activate
before the intended resource/mount settings are established.

The current target has an existing, operational
`AppGigabitEthernet1/0/1` trunk; management `GigabitEthernet0/0` is
administratively down. The device accepted the new-app-only trunk/guest
interface configuration above. Confirm that existing attachment before use:

```text
show interfaces AppGigabitEthernet1/0/1 | include line protocol
show running-config interface AppGigabitEthernet1/0/1
```

This configures only the owned application's guest interface while DEPLOYED;
it sets no IP address, default gateway or DHCP pool and makes no global
network changes. Configuration acceptance does not prove activation or
isolation. All observations use the supported CLI session, not a network
listener. Networkless activation has not been qualified on this target.

After both own controls are running, invoke the probe inside each owned app:

```text
app-hosting connect appid <owned-id> session /probe inspect --root /data --fixture <fixture> --challenge <own-challenge> --sibling-challenge <other-challenge>
```

The vendor documents `session CMD` as Docker exec. Confirm the current command
grammar with CLI help before depending on it; if this release supports only
an interactive shell, this scratch package intentionally has no shell and
the experiment stops rather than changing the package silently.

## What the result means

Both marker reads and both socket challenges must match their own expected
values, not their sibling's. Both apps must remain live during the checks.
A missing path without a successful own control is not a denial result.
The probe reports selected own `/proc`/mount facts and effective capabilities,
not process environments, arbitrary files or credentials.

The fixed guest pathname is known; the **host backing pathname is not yet
known**. If mount metadata exposes an exact other-app backing root, the probe
can additionally receive `--sibling-root <exact-root>` and test only the same
fixed owned artifacts there. Do not invent paths such as Docker's usual
`/var/lib/docker/volumes/...`, enumerate unrelated directories, or interpret
a loop-device mount as a host directory. Without an independently known
backing path, the valid claim is separation of these selected mounted paths,
not denial of every host alias or complete container isolation.

The selected private-delivery route uses Cisco's authenticated, app-scoped CAF
file API through the independently trusted HTTPS connection:

```text
POST /iox/api/v2/hosting/apps/<owned-id>/appdata/delivery.challenge
Content-Type: application/octet-stream

<that owned app's challenge-file bytes>
```

Use the target's qualified CAF API prefix and authentication. Confirm the
destination is absent before upload; an authorization failure is a failed gate,
and an ambiguous upload requires read-back instead of automatic replay. Do not
fall back to HTTP, flash staging, a broader identity or changed global trust.
The `caf_client.py` helper implements bounded raw-body upload and exact-path
read-back; target support is established only by the actual response and bytes.

The API destination is within the application's persistent data mount. Do not
copy real credentials or overwrite the probe's marker/socket to discover its
container path. Add `--delivery-check` to that app's inspect command to check
only `/data/delivery.challenge` and `/data/appdata/delivery.challenge`. Require
the correct app's challenge on both sides, with the other app's challenge absent.
This identifies the delivered file's destination without broad filesystem
enumeration. Even successful delivery does not prove atomic live rotation or
credential confidentiality. The app-scoped test files are removed with their
owned applications; only the package archives require flash cleanup.

## Ownership-specific teardown

Before each mutation, match the exact generated app ID against the run's
creation record and current state. Never act on baseline names, prefixes or
the entire Docker cache. For each owned app, following its observed state:

```text
app-hosting stop appid <owned-id>
app-hosting deactivate appid <owned-id>
app-hosting uninstall appid <owned-id>
configure terminal
no app-hosting appid <owned-id>
end
delete /force flash:<owned-filename>
```

Skip lifecycle steps that do not apply to its observed state. Remove residual
configuration only for an exact run-created ID. A lost reply requires fresh
observation before replay. Confirm both apps/configurations and owned files
are absent, all baseline apps retain their states, CAF is stable, and the
resource reservation has returned. Stop only the exact temporary origin
process started for this run. No global cache pruning, configuration save,
trustpoint changes or deletion of shared host storage belongs in cleanup.

Sources: [IOS XE command reference](https://www.cisco.com/c/en/us/td/docs/ios-xml/ios/prog/command/1710/b_1710_programmability_cr/programmability.html)
for profile/data/run-options;
[Catalyst application lifecycle and session commands](https://developer.cisco.com/docs/app-hosting/getting-started-with-docker-applications-deployment/);
[application vNIC configuration](https://developer.cisco.com/docs/app-hosting/application-hosting-configuration/).
These establish command families; current target admission, grammar and
effective isolation remain measured outcomes of the experiment.
