# Fresh KGV download and qualification rerun

Downloaded **8 December 2026 at 19:17:51 UTC / 20:17:51 CET** from the
[official Cisco bundle URL](https://cscrdr.cloudapps.cisco.com/cscrdr/security/center/files/trust/Cisco_KnownGoodValues.tar),
over verified HTTPS without credentials. The complete archive was downloaded
again into a separate local snapshot; this was not only a HEAD request or a
reuse of the saved archive. [Machine-readable evidence](refresh-191751.json).

**Result: the source currently serves the same signed bundle as our saved
8 December copy. Fresh status checks leave qualification unchanged. Product
implementation remains gated.**

## Comparison with the saved copy

| Object | Fresh result |
| --- | --- |
| Archive | 74,700,691 bytes; byte-identical SHA-256 to saved copy. |
| Archive SHA-256 | `1b76d5020abf422cf1bb6c57fd030fb847ff6325e5d4df125fa49c323053b274` |
| Bundle directory | `Cisco_KnownGoodValues.json_2026.12.08.16.00.03` |
| JSON and detached signature | Both byte-identical to saved copy; fresh signature verification passes. |
| Publisher certificate | Same bytes, DER identity, public key, serial, issuer, validity and CRL/OCSP pointers. Valid until 11 November 2037. |
| Independent Cisco root and Innerspace issuer downloads | Both byte-identical to saved copies. |
| Bundle README and verification script | Both byte-identical; script inspected previously, not executed. |
| Fresh root and Innerspace CRLs | Both byte-identical, including signed update times and CRL numbers. |

Only selected regular archive members were read, with size limits and fixed
destination names; no archive-provided code ran. The evidence records hashes
of every selected file and certificate DER separately from PEM file hashes.
No replacement publisher certificate or changed status endpoint appeared in
this download. This does not claim that Cisco has no unpublished migration.

## Qualification checks rerun

| Check | Result |
| --- | --- |
| Publisher chain and detached RSA/SHA512 signature | Pass. |
| Modified detached signature and modified issuer/root CRL signatures | Rejected as expected. |
| Publisher chain with `-crl_check_all` | Rejected: Innerspace CRL still expired on 19 December 2018. |
| Root CRL / intermediate status | Pass within signed validity through June 2027; not qualification of the proposed seven-day maximum age. |
| Publisher OCSP HTTP/HTTPS, GET/POST | All four requests return HTTP 503; no signed status. |
| Intermediate OCSP HTTP GET/POST | OCSP `unauthorized (6)`, not a good-status assertion. |
| Intermediate HTTPS equivalents | TLS certificate verification fails; verification was not disabled. |
| Independent OpenSSL 3.6.4 and 4.1.1 | Agree on chain/signature success, expired-CRL rejection and altered-signature rejection. |
| Existing verifier unit tests | All 12 pass. |
| Recorded device evidence against the fresh reference | Signature/chain/nonce/PCR reverification passes; all nine Boot0/bootloader/OS digests match exactly and unambiguously. |
| Measurement negative controls | All nine one-bit-modified digests fail lookup; adding LNI's reference digest to the recorded sequence fails PCR8 reconstruction. |

Device evidence is the **recorded 18:04 UTC capture** from the earlier
[physical qualification](README.md), not a new device challenge. The subsequent
running-package inventory and LNI file checksum are also the recorded
observations. This run made no device calls and does not refresh their
attestation lifetime. SUDI-chain checks use the previously supplied pinned
trust/CRLs and do not establish a new device-revocation freshness interval.

The recomputed result remains eight reference packages, seven boot-measured
packages and six reported running packages. LNI is the unmeasured reference
package; WLC is measured despite not being reported running. The saved LNI
file SHA-512 still matches the newly downloaded reference. As established in
the [design review](design-review.md), catalog-count inequality alone is not a
KGV matching failure or evidence of tampering; no complete platform policy is
approved by this replay.

The issuer result was derived from this run's actual signatures, CRLs and OCSP
responses, not copied from the old qualification Boolean. No current publisher
revocation status was obtained. No certificate, trust-store, device or CVK
runtime changes were made. The remaining review questions are unchanged:
supported Cisco publisher-status policy and platform-specific measurement
coverage for workload enrollment.
