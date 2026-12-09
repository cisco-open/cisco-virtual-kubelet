# SPIFFE product contract qualification — 9 December 2026

This evidence covers the first optional product integration slice on main
`44497a7f`: versioned identity contracts, a closed installation gate, and explicit
selection guards. It is not a functioning enrollment or protected-runtime release.

- **1,110 race tests/subtests passed** across the identity contract, driver registry,
  IOS XE driver, provider and CLI; four existing tests skipped (listed in
  [checks.json](checks.json)).
- **Three isolated Kubernetes 1.35 API-server tests passed**, 17 cases including
  subtests. The selected-Pod test persists Pending/NotReady over API Running/Ready
  status with StartTime, preserves the Pod UID, and retains deletion access.
- Relevant-package `go vet`, product build and CLI help passed; all three runtime
  commands reject true through both their flag and environment configuration.
- Three chart regressions and strict lint passed. Default Helm resources match
  main byte-for-byte (hash in the checks receipt). No new RBAC or identity service.
- On **10.1.1.1**, 40 guarded operations passed (45 test nodes). Actual provider and
  IOS XE code performed no device transport during those operations. Two trusted
  RESTCONF inventory reads and independent trusted CAF readback verified all four
  existing apps unchanged. No Kubernetes or device resources were created.

The [device receipt](device-selection.json) binds the executed source hashes.
The lab test uses an explicit prior trusted leaf pin plus chain/time/server-auth
validation for this device's legacy no-SAN certificate. That is a test-only trust
profile; product TLS behavior is unchanged. The temporary credential profile was
removed. Credentials, raw inventories and raw logs are excluded from this evidence.

The local initial failure receipts were retained: a race in a test counter fixture,
legacy error-wrapper assertion corrections, and intermediate source checkpoints
superseded by the final guarded snapshot. These are resolved; the receipts here
record successful final checks. The broader feasibility soak and trust-policy gaps
remain open and are not reclassified by these tests.
