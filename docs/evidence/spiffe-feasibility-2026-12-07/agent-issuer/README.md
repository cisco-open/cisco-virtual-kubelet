# Agent/issuer integration evidence

Assessment date: 7 December 2026. **Combined run passed.**
[Machine-readable result](combined.json).

The run completed at 07:23 CET (06:23 UTC). It exported SPIRE v1.16.0 commit
`872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa`, applied the two recorded feasibility
patches, and used Go 1.27.3 on macOS ARM64. It made no Cisco device, Kubernetes
or deployed-issuer calls. Temporary source was removed successfully.

| Check | Result |
| --- | --- |
| Focused key-binding/expiry tests | 12 top-level scenarios, 40 named test/subtest outcomes; all passed, no skips/missing/unexpected names. |
| Existing CA regressions | Passed under race detection; 66 passing test/subtest events, zero skips/failures. |
| Existing Agent API regressions | Passed under race detection; 149 passing test/subtest events, zero skips/failures. |
| Existing agent node-attestation regressions | Passed under race detection; 22 passing test/subtest events, zero skips/failures. |
| `go vet` | Passed across all five exercised upstream packages. |
| Evidence runner failure/sanitization checks | 12 Python unit tests passed separately. |

All Go test commands used `-count=1 -mod=readonly`; the focused and regression
checks used `-race`. Test-event counts include parent tests and subtests and
must not be added together as independent security assertions.

The JSON records SHA-256 digests of the runner, exact reviewed manifest, both
patches, upstream `go.mod`/`go.sum`, and discarded command output. The hashes
were rechecked against the final source inputs. Patches are applied from owned
snapshots; a supplied source checkout is exported from its pinned commit, so
dirty local changes cannot become unrecorded test inputs.

## Tested boundaries

- **Binding:** real Agent API gRPC test harness, SDK NodeAttestor/Composer
  facades and real SPIRE CA certificates. The approval fixture is local and
  deliberately limited to demonstrating approved-key/signing-key equality.
- **Agent:** real memory KeyManager/node-attestation core over TLS to a small
  fixture issuer. Initial key/CSR/proof coherence is tested, including modified
  context, invalid proof and closure of unused context after failure. This is
  not a full real-agent/real-server deployment or a supported plugin SDK.
- **Expiry:** actual handlers, authorized-entry cache, template builder, signer
  and validator, with injected caller context and a controlled clock. The local
  deadline callback tests caps and post-sign checks; it is not distributed
  authorization, persistent fencing or production authentication middleware.
- **Cache:** actual cache implementation with synthetic certificate metadata.
  Its retention result is separate from tests that issue and verify actual
  certificates. Cache removal cannot recall copies held by applications.

The first exploratory binding run failed before attestation because the
upstream fake rate limiter expected zero requests. The fixture was corrected
to expect one. No key-binding conclusion was drawn from that failure; both
the corrected focused run and the clean combined run passed. No source or
dependency downgrade was used to obtain a pass.

Raw diagnostics, PEM/key material and token output are not retained. The source
patches contain only public, clearly named test fixtures. The existing physical
CAF/TAM/KGV evidence was not rerun or requalified by this experiment.

## Reproduce and interpret

```sh
PYTHONDONTWRITEBYTECODE=1 python3 scripts/spiffe-feasibility/spire-integration/run.py \
  --output /tmp/cvk-agent-issuer-result.json

PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover \
  -s scripts/spiffe-feasibility/spire-integration -p test_run.py -v
```

The runner refuses to overwrite an existing output. See
`scripts/spiffe-feasibility/spire-integration/README.md` for prerequisites,
read-only source reuse and cleanup behavior.

The [findings and smallest upstream candidates](../../../spiffe-agent-issuer-feasibility.md)
separate demonstrated mechanisms from unimplemented protocol/API work. Product
implementation remains gated for review.
