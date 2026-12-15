# Durable authority and worker-authentication qualification — 2026-12-09

This slice is based on PR #231 commit
`3bf5e83faa175f4d6916153385be091f224ab883`, on branch
`pr/johalley/spiffe-durable-authority`. It adds local durable transaction state
and real Kubernetes worker authentication to the non-issuing boundary. SPIFFE
remains disabled; the default chart/runtime startup paths are unchanged.

## Results

- Relevant race suite: **1,371 passed test/subtest events**, zero failures,
  four existing unrelated skips. Two IOS XE environment-variable integration
  tests are explicitly disabled; two managed-mode manifest tests require
  `CVK_ADMISSION_MANIFEST`, which this qualification does not provide.
- Isolated Kubernetes 1.35 API suite: **23 passed test/subtest events**, no skips,
  using Helm 3.21.4. This covers protected records, reserved-role admission,
  authentic signed Pod-bound tokens, restricted TokenReview RBAC, pinned worker
  identity/specification, profile revocation, worker deletion and durable reopen.
- `go vet`, gofmt, `go mod tidy -diff` and whitespace checks passed.
- Govulncheck 1.7.0 reported no vulnerabilities for
  `./internal/workloadidentity/...`, including the new bbolt dependency.
- Strict Helm lint and all three existing identity render regressions passed
  under Helm 3.21.4 and 4.3.2. Both default renders, including installed CRDs, are
  byte-for-byte identical to #231. No default CRD, chart or startup file changed.

Counts include parent tests and subtests, not unique security guarantees. The
[structured receipt](results.json) records package durations, log hashes and
render hashes. [Source hashes](source-sha256.txt) identify the final implementation,
tests, manifests and documentation. Transient logs stay outside the repository at
`/private/tmp/cvk-spiffe-durable-validation-20261209` on the qualification host.
The host used Go 1.26.11 on macOS/arm64; Linux smoke CI remains a separate check.

## What the tests establish

The durable suite uses actual subprocess exits without a graceful store close,
then reopens each phase and checks retained replay/uncertainty fences. It tests
exclusive process locking, concurrent CAS, exact binding retention, missing and
truncated files, private ownership/modes, symlink/hardlink/path replacement,
unsupported schema and corrupt records. Injected commit errors cover both
uncommitted and committed-but-unacknowledged writes, writer poisoning, cancellation,
expiry while waiting, slow commits and shorter result expiry.

An accepted record is known bounded result evidence, not delivery authorization.
Late acceptance returns no successful handle. Reopening an ambiguous acceptance
commit may find that known result or the prior unresolved signing attempt; the
latter remains fenced. No test creates a real SVID or signs a workload certificate.

The authentication unit suite uses verified TLS and client-go HTTP requests to
exercise TokenReview audience/user/Pod extras, strict JWT validity parsing,
independent approvals, live object replacement/spec mutation, owner chains,
digest-pinned worker images, no caching, expiry/deadline limits and suppressed
credential-body logging. The real API suite additionally uses API-issued signed
tokens and a restricted impersonated authority ServiceAccount. Bootstrap token
minting occurs only in the isolated test before closed-audience policy is applied;
the test then proves new enrollment token minting remains denied.

The combined suite reads protected API records live, but current workload/runtime
and verifier evidence remain explicitly synthetic fixtures. No container, helper,
Cisco device, production API endpoint or external issuer is started. No existing
cluster is selected; envtest explicitly uses `UseExistingCluster=false`.

## Reproduce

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
go mod tidy -diff
go run golang.org/x/vuln/cmd/govulncheck@v1.7.0 ./internal/workloadidentity/...
helm lint --strict charts/cisco-virtual-kubelet
python3 charts/cisco-virtual-kubelet/tests/workload-identity-render-test.py
```

Use the project's Go toolchain, setup-envtest 0.25.2 and Helm on PATH. The durable
tests explicitly create `0700` private directories. No device credentials or
network access to `10.1.1.1` are needed.

## Remaining gates

The [implementation guide](../../spiffe-durable-authority.md) defines the limits:
one local Unix writer, trusted filesystem administrators, no HA/NFS, no protection
against rollback of a valid store, and no lost-disk recovery protocol. Pod-token
possession is not worker process attestation or isolation from exec and
mutation-and-restore attacks. Approvals are explicit static administrator input;
automatic approval and coherent current workload/runtime resolution are not added.

Service deployment, persistent-volume operational recovery, protected worker/token
delivery, real evidence verification, constrained signing and IOS XE lifecycle /
renewal qualification remain review gates. The PR is stacked on #231 while that
dependency remains open; its main-only smoke workflow requires explicit dispatch
on the branch and requalification after retargeting to main.
