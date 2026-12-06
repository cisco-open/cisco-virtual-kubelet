# Trusted CAF qualification follow-up

Assessment date: 6 December 2026. Target: the operator-selected C9300-24UX on
IOS XE 17.18.01. These are disposable qualification probes, not CVK runtime
changes or a supported SPIFFE implementation.

## Management trust and advertised policy

`policy.json` contains selected policy fields and bounded runtime-option
queries. The HTTPS leaf certificate was exported through the pre-existing,
pinned SSH connection. CAF HTTPS requests require both certificate-chain/time
validation and an exact SHA256 leaf pin **before sending authentication**.
The existing certificate has no SAN; this explicit legacy profile uses the
independently obtained pin for endpoint identity instead of DNS/IP name
matching. It does not use `CERT_NONE`, TOFU, a redirect or an unverified TLS
fallback. No trustpoint or global device configuration was changed.

The CAF API advertises `net_admin` as application-configurable and enabled.
`audit_control` is configurable but disabled; `sys_chroot` is disabled and
restricted to Cisco-signed applications. Other policy fields are retained
without interpreting missing capabilities as zero.

The candidate is:

```text
--cap-drop=net_admin -v $(APP_DATA):/data
```

CAF's generic runtime-options validator accepts this candidate. It also
accepts `--cap-drop=ALL`, despite the earlier actual activation rejection.
Consequently, a syntactically valid runtime option is not a capability-admission
or enforcement verdict. Actual activation and pre-guard process masks are
separate evidence. Docker `security-opt` remains rejected on this target.

Each app reserves 128 MB, 100 CPU units, one vCPU and 10 MB persistent disk.
The probe applies and checks `no_new_privs` across its own Go threads; this is
a voluntary process restriction, not a platform-enforced policy for arbitrary
applications. The named drop does not imply that every capability is removed.

## Private delivery and platform-specific findings

Only the two nonsecret package archives were served from the temporary HTTP
origin. Their SHA512 values were independently verified through pinned SSH
before installation. Delivery bytes used authenticated, pinned CAF HTTPS
POST and an exact HTTPS readback, never the archive origin or IOS flash.

The file API follows Cisco's app-data contract. Read-only diagnostics against
the owned application established that a missing file returns HTTP 500 with
CAF error -1033, while its parent directory returns HTTP 200 and `[]`.
`appdata-diagnostic.json` retains that result. The client therefore requires a
bounded, recognized complete parent listing and an absent destination basename
before POST. It never interprets arbitrary 500 responses as absence. This
read-before-write check is not atomic against a competing CAF administrator.

An earlier cached token returned 401 after device lifecycle activity. Explicit
fresh authentication before delivery resolved that failure. The exact
invalidation cause was not established. The client may refresh once for a GET
rejected with 401; it never automatically retries an upload POST. Ambiguous
mutations retain ownership/recovery state instead of blind replay.

Native `app-hosting connect ... session /probe` executes the binary despite
CAF advertising `exec_console_supported: false`. IOS emits a Python-library
warning and a `^@` terminal prefix before the JSON record. Unquoted arguments
were rejected; quoting the full command hit a 128-character limit. A shorter
quoted v4 command still produced `invalid_arguments`, unlike its local Docker
control. Thus normal argument forwarding was not qualified.

V5 uses the argument-free `/probe` entry point and a fixed, bounded, strictly
parsed **public** `/probe-fixture.json` in each image. That file contains only
the test run and nonsecret A/B challenges. The parser accepts bounded known
terminal prefixes and exactly one valid JSON object; the harness requires the
expected completed inspection, fixture and root before evaluating isolation.
An `invalid_arguments` report is an instrumentation failure, not proof of an
isolation failure. SVID candidate probes similarly use argument-free aliases;
their hardware support is a separate gate.

The later runs use an explicit VLAN 129/guest-interface 0 mapping and omit
static addresses, following the operator's DHCP selection. No shared switch
interface, VLAN, DHCP service or route was changed. A RUNNING state alone does
not prove an address, DHCP renewal or reachability to an issuer.

## Native v5 result

All 18 selected-path assertions passed. Both apps remained RUNNING during the
checks, with distinct mount/PID namespaces and correct own marker/socket
positive controls. Every tested path rejected the sibling challenge. CAF's
private file appears directly at `/data/delivery.challenge`, with UID/GID 0 and
mode 0600; `/data/appdata/delivery.challenge` is absent. Thus the SVID candidate
bootstrap path is `/data/join.token`.

The required capability bits are absent before the process guard. Other bits
remain (`00000000a00025fb` in effective/permitted/bounding masks); fresh execs
report platform `NoNewPrivs=0` and `Seccomp=0`. Both namespaces have active IPv4
unicast interfaces. That does not independently correlate a specific address
with a VLAN 129 DHCP lease or prove issuer reachability/renewal.

Cleanup passed: only baseline applications remain, their states are preserved,
CAF is stable, signature policy is unchanged, and 384 MB/21 percent headroom
is restored. This native result qualifies the tested delivery route and
restrictions. The separate [native SVID experiment](svid-native.md) also passed
all ten issuance/rotation/withdrawal assertions and complete cleanup.

## Evidence index

| File | Result or purpose |
| --- | --- |
| `substrate-v5.json` | All 18 selected-path assertions passed; cleanup passed. |
| `svid-native.json` / `svid-native-lifecycle.json` | Ten native SVID assertions passed, followed by device and local issuer cleanup. |
| `package-provenance-svid-native.json` | Public native SPIRE artifact/source provenance; no bootstrap material. |
| `policy.json` | Sanitized trusted CAF policy and option-validation responses. |
| `package-provenance.json` | Immutable v3 source/compiler/archive hashes; no credential payload. |
| `substrate.json` | Activation accepted; cached-token file preflight failed 401; cleanup passed. |
| `substrate-fresh-auth.json` | Fresh authentication; missing-file GET failed 500; cleanup passed. |
| `substrate-appdata-diagnostic.json` | Same lifecycle with additional read-only parent/file diagnostics; cleanup passed. |
| `appdata-diagnostic.json` | Sanitized parent-listing and missing-file behavior from that diagnostic wrapper. |
| `substrate-directory-preflight.json` | Both apps privately received their marker and ran; unquoted inspection arguments were rejected; cleanup passed. |
| `substrate-command-limit.json` | Terminal-prefix parser fixed, but the unquoted/overlong inspection command remained invalid; cleanup passed. |
| `substrate-v4.json` | Short quoted command returned `invalid_arguments`; capability/NNP startup facts were recorded, but path controls were not observed; cleanup passed. |
| `package-provenance-v4.json` / `package-v4-local-validation.json` | V4 artifact hashes and passing local Docker control; not native argument qualification. |
| `package-provenance-v5.json` / `package-v5-local-validation.json` | Argument-free artifact hashes and local positive/negative controls. |

The diagnostic wrapper made two additional GETs before the unchanged upload
preflight; its lifecycle evidence records the harness hash, not the wrapper.
The immutable v3 metadata still mentions nonsecret challenge files as possible
HTTP/flash artifacts. The actual follow-up harness served archives only.
The current builder has been corrected; prior package artifacts were not
rewritten to conceal that metadata discrepancy.

Only newly created exact app IDs, their app-local configuration and their known
staged archive paths were removed. The baseline has four applications (three
RUNNING, one DEPLOYED), 384 MB available memory and 21 percent available CPU.
Each retained run records its final inventory, resources, CAF health, signature
policy and cleanup verdict. Existing signature verification was disabled and
was not changed for these tests.

## Primary sources

- [Cisco CAF platform management](https://developer.cisco.com/docs/iox/platform-management/)
- [Cisco app-data file management](https://developer.cisco.com/docs/iox/app-file-management/)
- [IOx Docker networking responsibility](https://developer.cisco.com/docs/iox/application-types/)
- [IOS XE 17.18 application hosting](https://www.cisco.com/c/en/us/td/docs/ios-xml/ios/prog/configuration/1718/b-1718-programmability-cg/m_1717_prog_application_hosting.html)
- [Catalyst 9000 DHCP/VLAN configuration](https://www.cisco.com/c/en/us/support/docs/switches/catalyst-9500-series-switches/222780-understand-app-hosting-on-catalyst-9000.html)

The client was cross-checked against official ioxclient 1.18.0.0, whose downloaded
Darwin/arm64 binary SHA256 was
`4911048e0cab51b629eef6a5f338ab3b86d398732e753148bbdad9927449dcf6`.
