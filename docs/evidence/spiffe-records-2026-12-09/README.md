# Protected identity record qualification — 2026-12-09

This qualification belongs to `pr/johalley/spiffe-protected-records`, based on
PR #230 commit `70c7d1cf24c5b0397bffe83d5df940011d98629e`. It tests optional API
records and an in-process fake authority. SPIFFE remains disabled; no real SVID,
device request, existing-cluster access or issuer credential was involved.

## Results

- Relevant Go race suite: **1,227 passed test/subtest events**, zero failures,
  four existing skips. Two IOS XE environment-variable integration tests are
  explicitly disabled upstream in this branch; two managed-mode rendered-manifest
  tests require `CVK_ADMISSION_MANIFEST`, unrelated to this slice.
- Isolated Kubernetes 1.35 API qualification: **16 passed test/subtest events**
  with each of Helm 3.21.4 and Helm 4.3.2; no skips. This uses actual rendered
  Standard-worker RBAC plus separate test-only grants to prove named admission
  denials independently of RBAC.
- `go vet`, gofmt and whitespace checks passed. Workflow actionlint 1.7.12 passed.
- Strict Helm lint and all three existing identity render regressions passed
  under both Helm versions. Default Helm rendering with installed CRDs is
  byte-for-byte identical to #230's tested base (624,752 bytes under Helm 4).
- CRD, deepcopy and RBAC regeneration passed. The existing default CRD directory,
  chart CRDs and generated controller role are unchanged. Identity CRDs are
  generated separately, and CI now checks them for drift.

The [structured receipt](results.json) records counts, package durations and local
log hashes. [Source hashes](source-sha256.txt) identify the reviewed implementation,
tests, manifests and documentation. Full transient logs stay outside the repository
at `/private/tmp/cvk-spiffe-record-validation-20261209` on the qualification host.
Counts include parent tests and their subtests, not unique security guarantees.

## Findings resolved before the passing runs

The real API server omits an empty AdmissionRequest `subResource` on main-resource
CREATE. Direct CEL access caused authorized creation to fail; policies now
normalize or guard optional request fields. Positive controls ensure a fail-closed
evaluation error cannot masquerade as working authorization.

Kubernetes strips CRD metadata edits through `/status` before validation. The
test verifies stored metadata remains unchanged instead of expecting a denial.
Pod status selection mutation is independently denied by the named native policy.

Review found two fake transaction gaps: revoking an uncertain signing attempt
could otherwise release its fence, and waiting for the store lock could extend
authentication freshness. A sticky unresolved flag now survives revocation, and
the CAS cutoff includes authentication time plus the maximum snapshot age.
Regression tests cover both, including concurrent callers and fake reconstruction.

## Reproduce

Use Go 1.26.11, controller-gen 0.19.0, setup-envtest 0.25.2 and Helm on PATH.
The qualification ran with `-mod=readonly -p 1`, race detection, and a fresh test
count. It used the cached Kubernetes 1.35 binaries and explicitly selected a new
isolated API server; the test also hardcodes `UseExistingCluster=false`.

```sh
go test -mod=readonly -p 1 -race -count=1 \
  ./api/identity/v1alpha1 ./internal/workloadidentity/... \
  ./internal/drivers ./internal/drivers/iosxe ./internal/provider ./cmd/cisco-vk
go vet -mod=readonly -p 1 \
  ./api/identity/v1alpha1 ./internal/workloadidentity/... \
  ./internal/drivers ./internal/drivers/iosxe ./internal/provider ./cmd/cisco-vk
USE_EXISTING_CLUSTER=false KUBEBUILDER_ASSETS="$(setup-envtest use 1.35.0 -p path)" \
  go test -mod=readonly -p 1 -race -tags envtest -count=1 \
  ./internal/workloadidentity/qualification
make crd-gen identity-crd-gen deepcopy-gen rbac-gen helm-sync-crds
helm lint --strict charts/cisco-virtual-kubelet
python3 charts/cisco-virtual-kubelet/tests/workload-identity-render-test.py
```

## Remaining release gates

The shared memory store survives fake-instance recreation only. Durable process
recovery, atomic distributed issuance state, live intent resolution, token-bound
authentication transport, protected worker mutation/token delivery, and authority
secret isolation are not qualified here. CRD phases are observations, not the
transaction ledger. Namespace termination is tested; envtest does not run the
namespace controller for complete garbage collection and recreation.

There is no new IOS XE enrollment, renewal, TAM/PCR/KGV verification, helper or
mTLS claim. The [integration plan](../../spiffe-product-integration.md) keeps these
and real issuance behind subsequent review. Because this PR is stacked on #230,
the repository's main-only pull-request smoke trigger will not run automatically;
the workflow can be dispatched on the exact branch head and must be rerun when
retargeted to main.
