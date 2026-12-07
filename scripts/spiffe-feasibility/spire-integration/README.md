# Agent and issuer integration feasibility

This is a disposable upstream-source experiment, not a CVK feature or a
deployable SPIRE distribution. It does not access Cisco devices, Kubernetes,
production issuers or credentials. The patches target only the pinned SPIRE
v1.16.0 commit `872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa`.

The experiment distinguishes stock behavior, existing extension points, and
explicit prototype changes. Tests use upstream package harnesses and signing
paths; results must not be presented as native-device or production deployment
qualification. See the [assessment](../../../docs/spiffe-agent-issuer-feasibility.md)
for the exact tested boundary and remaining gates.

## Reproduce

Prerequisites: Python 3.12+ (safe tar extraction), Git, Go with automatic
toolchain selection, a working C compiler for upstream SQLite/race tests, and
access to GitHub and the configured Go module proxy. The upstream module selects
Go 1.27.3 independently of CVK's Go version; do not lower its requirements.

From the CVK repository root:

```sh
PYTHONDONTWRITEBYTECODE=1 python3 scripts/spiffe-feasibility/spire-integration/run.py \
  --output /tmp/cvk-agent-issuer-result.json
```

To reuse a local SPIRE checkout, add `--source /absolute/path/to/spire`. Its HEAD
must match the pin. The runner exports the committed tree; dirty files and
local patches are neither used nor changed. The default clone and every patched
test tree are created in a fresh temporary directory and removed on exit.
No global cleanup or reset is performed. Toolchain/module/build caches may
remain; the runner never changes CVK's `go.mod` or its production source.

The manifest lists exact reviewed test/subtest names and packages. Unknown
names are counted as failures and omitted from evidence. Manifest and patch
bytes are snapshotted for execution so their hashes describe the tested input.
Every package runs
with `-race -count=1 -mod=readonly`, followed by `go vet`. Missing tests, skipped
cases, failed packages and nonzero exits fail the experiment. Output cannot
overwrite a prior result. Results include input/source hashes, toolchain,
individual test outcomes and cleanup status, but never raw Go diagnostics,
private-key fixtures or issuer logs. A failed result is retained; inspect a
separate owned source checkout locally when more diagnostics are necessary.
Existing upstream regression suites for the modified core packages run separately,
excluding the new `TestCVK` cases. Their normal platform-specific skips are
counted; test names and raw diagnostics are not retained.

The runner's evidence-safety and failure checks need no network or device:

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover \
  -s scripts/spiffe-feasibility/spire-integration -p test_run.py -v
```

Process timeouts terminate the owned command process group. SIGKILL or host
failure can prevent temporary-directory cleanup; inspect only directories owned
by that run. Per-command limits are not a guarantee about cold-cache total
runtime.
