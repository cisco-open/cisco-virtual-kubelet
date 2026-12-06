# NX-OS comparison: no live target qualified

Assessment date: 6 December 2026. Baseline: `e962dd0d`.

**Result: blocked before live Nexus inspection.** No NX-OS platform, runtime,
SPIRE Agent, workload socket or isolation test was exercised. This is a
source/driver capability comparison and a local access-discovery result, not a
failed device capability test and not a production support claim.

## Access discovery observed

- The process environment contained none of `NXOS_HOST`, `NXOS_USERNAME`,
  `NXOS_PASSWORD` or the repository's `NXOS_LIVE_*` connection variables.
  Environment values and credentials were not printed.
- No Nexus target was found in existing SSH aliases or the repository's local
  development configuration. The repository has an older Nexus worker reference
  in `docs/topology-november-handoff.md:131`, but it is historical evidence,
  outside the qualified Catalyst cohort, not a current connection contract.
- The established lab-host inventories were checked separately:
  `ubuntu12` returned no CiscoDevices; `ux-agx` contained XE IOL entries and no
  NX-OS entry. These inventory reads are separate from the NX-API probe. No credentials were transferred into this evidence.
- The current local test context had no CiscoDevice resource. Two other local
  contexts depended on unavailable loopback tunnels; those checks stopped.
- The user supplied an IOS-XE target for the separate pilot, not a Nexus target.
  Its credentials were not tried against any other host.

[`inventory.json`](inventory.json) is the executable probe's local result:
`not_configured`, with an empty command list. It records no remote observation.

## Current driver contract

References below are relative to the repository root at the stated baseline.

| Source | Finding relevant to workload identity |
| --- | --- |
| `internal/drivers/nxos/doc.go:9` and `pod.go:401` | The driver installs applications through NX-API app-hosting, not the native host Docker API. |
| `internal/drivers/nxos/pod_transforms.go:63` | Each ordinary Pod container becomes an independent application. Native Kubernetes sidecar, shared-process and socket-volume semantics are not implemented. |
| `internal/drivers/nxos/pod_transforms.go:143` | Generated runtime options carry Pod/container labels, hostname and environment; they do not project a Workload API socket or enforce Pod security contexts. Unsupported identity requests need explicit rejection before installation. |
| `internal/drivers/nxos/pod_transforms.go:183` | Secret/ConfigMap environment references are resolved into static run options; they are not renewable projected ServiceAccount tokens or SVID delivery. |
| `internal/drivers/nxos/pod.go:412` | Reconciliation clears and rewrites Docker run options. A manual socket option can be removed by reconciliation; a supported delivery feature must own and preserve its configuration explicitly. |
| `internal/drivers/nxos/status.go:154` | ImageID repeats the requested image string; ContainerID is a synthetic application URI. Neither proves runtime image digest or process identity. |
| `internal/drivers/common/naming.go:54` | Application names contain Pod UID and container index, useful for correlation but insufficient for local process attestation. |
| `internal/provider/provider.go:1227` | Remote Pod exec, logs and port forwarding are unsupported. Installation or rotation cannot depend on kubectl exec. |

These are implementation gaps, not evidence that a specific Nexus device is
incapable. They also prevent treating a generic Kubernetes SPIRE deployment
recipe as functional on CVK's remote applications.

## Official documentation, not live qualification

The [Nexus 9000 NX-OS 10.6 native Docker guide](https://www.cisco.com/c/en/us/td/docs/dcn/nx-os/nexus9000/106x/programmability/cisco-nexus-9000-series-nx-os-programmability-guide-106x/m-using-docker-with-cisco-nx-os.html)
documents native Docker, root Bash access, bind mounts, CPU cgroups and daemon
persistence. Its stated hardware prerequisite is at least 16 GB RAM. It warns
that arbitrary mounts can affect the switch and recommends bounding application
CPU with the `ext_ser` cgroup. Containers restart during switchover. These facts
make a suitably equipped Nexus a reasonable feasibility candidate; they do not
establish Agent support or prove access to CVK-created app-hosting containers.

The separate [NX-OS 10.6 app-hosting guide](https://www.cisco.com/c/en/us/td/docs/dcn/nx-os/nexus9000/106x/programmability/cisco-nexus-9000-series-nx-os-programmability-guide-106x/m-application-hosting.html)
documents package installation, lifecycle and application data mounts. It states
that non-Cisco images require globally disabling Cisco package-signature
verification. That is a platform security decision for the operator; neither
this probe nor the proposed integration changes it. Native-Docker documentation
must not be treated as proof that the app-hosting runtime exposes the same
daemon, namespaces or host paths.

SPIRE's [Docker workload attestor](https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_agent_workloadattestor_docker.md)
requires local process/container association and runtime metadata. A CVK worker
running in Kubernetes cannot substitute its own local process evidence for the
remote application's identity.

## Executable probe and limits

Run `python3 scripts/spiffe-feasibility/probe_nxos.py` after supplying the existing
target connection through `NXOS_HOST`, `NXOS_USERNAME`, `NXOS_PASSWORD` and,
when needed, `NXOS_CA_FILE` and `NXOS_PORT`. Supply secrets through the operator's
normal protected environment mechanism; do not put values in command history
or evidence. `NXOS_HOST` must match the certificate identity. The optional CA
file is an explicitly trusted CA bundle, not a certificate harvested from an
unverified connection.

The probe always validates HTTPS certificates and hostname. It does not follow
redirects, use environment proxies, or offer an insecure fallback. It issues
only these fixed read commands:

- `show version`
- `show feature`
- `show app-hosting infra`
- `show app-hosting list`
- `show app-hosting resource`

Only allowlisted platform lines and aggregate application-state counts are
retained. Application names, raw bodies, environment variables, run options,
configuration payloads and transport exception details are omitted. Unknown
output formats remain explicitly unrecognized and make the overall probe
incomplete even when the device accepted the command. An app-list header with
no rows is a recognized empty inventory. Unknown rows or states make inventory
partial, with the total application count left unknown; only recognized state
counts and the number of unparsed rows are retained. A successful command is not a
SPIFFE feasibility pass. Failed trust or access stops the probe; it does not
enable NX-API, Bash, app-hosting or any other feature.

Local validation passed: parser examples for versions, chassis and runtime;
application-name redaction; exclusion of credential/run-option sentinels;
header-only empty, known-state, unknown-state and unrecognized inventories;
missing-credential handling. No live HTTPS/NX-API result was obtained.

## Bounded next action

1. Select one supported physical Nexus SKU/release, with a trusted existing
   NX-API endpoint and operator-approved credentials. Run the fixed read probe.
   A virtual Nexus may support contract experiments but cannot qualify physical
   switch isolation, resource impact or switchover behavior.
2. With separately authorized, already enabled/trusted host access, inspect only
   the necessary kernel/cgroup mode, Docker API version/socket ownership and
   the mapping of one existing CVK application to its real runtime instance.
   Do not collect application environment, package run options or secret files.
   If access requires configuration changes, stop and prepare that exact change
   for operator review. No such host inspection was attempted here.
3. Before any installation, review a disposable two-application lab plan,
   Agent placement/bootstrap, resource ceilings, artifact provenance, signing
   policy, socket permissions and complete teardown. Prove the Agent and CVK
   applications share the expected runtime; do not change deployment backends
   implicitly or rely on manually added options surviving reconciliation.
4. The installation gate is still unmet: no application has obtained an SVID,
   no sibling-denial test has passed, and renewal, deletion, reboot, upgrade,
   trust rotation and bounded outage behavior are all untested.

The next dependency is a Nexus target plus its trusted access contract, not
permission to reuse the unrelated IOS-XE target's credentials or to weaken TLS.
