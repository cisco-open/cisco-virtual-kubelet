# KGV qualification follow-up

Latest rerun: [fresh official download at 20:17 CET](refresh-191751.md).
The complete archive, certificate chain and CRLs are unchanged from the saved
copy. Cryptographic controls pass; publisher status remains unqualified.

Assessment: 8 December 2026, IOS XE pilot C9300-24UX / 17.18.01.
**Publisher revocation remains unqualified. The package discrepancy is narrowed
to LNI, but an approved measurement-exclusion policy is not established.**
No attestation-based software authorization or CVK product implementation is
enabled by these checks.

The subsequent [design and certificate review](design-review.md) clarifies the
interpretation: the publisher certificate is still valid, and Cisco's published
KGV tools demonstrate offline chain/signature and reported-measurement matching.
A seven-versus-eight catalog count is not itself a KGV matching failure.
Current publisher status and complete enrollment coverage remain additional
CVK assurance-policy questions; the review tests alternate issuers/query paths.

This updates the [6 December assessment](../../spiffe-feasibility-2026-12-06/attestation-followup/README.md).
Fresh public reference/status downloads and read-only device checks were made
around 18:04–18:08 UTC (19:04–19:08 CET). It does not merely revalidate the old
capture. Raw device responses, certificates, serials and credentials remain
outside the repository; the retained evidence contains selected facts and hashes.

## Publisher revocation

The refreshed Cisco archive contains the `2026.12.08.16.00.03` bundle and
`2026.12.08.11.00.36` reference-data timestamp. The JSON changed since 6 December;
the publisher certificate and independently retrieved issuer/root certificates
are byte-identical to the prior copies. The exact URLs, byte counts and SHA-256
digests are recorded in [publisher-checks.json](publisher-checks.json).

| Check | Result |
| --- | --- |
| Publisher chain to independently obtained Cisco Root CA M2 through Innerspace SubCA RSA | Pass. |
| Detached RSA/SHA512 signature over the new JSON | Pass; a one-bit-modified signature fails. |
| Root M2 CRL signature and intermediate status check | Pass within the CRL's signed validity, 23 June 2026–23 June 2027. This does not meet the design's proposed seven-day maximum age. |
| Innerspace-issued publisher CRL | Authentic signature, but still CRL number 1, issued 19 December 2017 and expired 19 December 2018. Bytes match the prior download. |
| Full publisher chain with `-crl_check_all` | Fails with expired leaf-issuer CRL, as required. |
| Publisher OCSP, certificate-advertised HTTP URI and HTTPS equivalent | All four combinations of GET/POST and HTTP/HTTPS return HTTP 503; no signed status response. |
| Intermediate OCSP at its separate `pkicvs.cisco.com` URI | HTTP GET/POST return OCSP protocol error `unauthorized (6)`; HTTPS attempts fail at transport. HTTP 200 is not a good certificate-status verdict. |
| Corrupted root/intermediate CRL signatures | Both rejected. |

OpenSSL 3.6.4 and 4.1.1 independently agree on publisher chain/signature success,
expired-CRL rejection and altered-signature rejection. No clock override,
stale-CRL acceptance or disabled TLS verification was used. HTTP OCSP was tested
because the certificates advertise it; any usable response would still need
cryptographic signer, CertID and freshness validation. The requests used the
exact certificate/issuer pair and no nonce for GET/cache compatibility. None
returned a successful signed status response, so no response freshness or
revocation-good conclusion can be drawn.

Cisco's [PKI index](https://www.cisco.com/security/pki/) and
[Root CA certificate policy](https://www.cisco.com/security/pki/policies/CiscoRootCA-CP.pdf)
were reviewed for a replacement status route. The policy's sections 4.9.6–4.9.10
describe status checks, timely CRL replacement and OCSP support. No published
KGV-specific expired-CRL exception or replacement leaf-status endpoint was found.
The intermediate's OCSP URI is not evidence of a replacement publisher endpoint.
The bundle's own verifier demonstrates chain/signature checks; it does not
resolve these CRL/OCSP failures.

**Conclusion:** the new reference is signed by the same publisher, but its
current revocation status is not established. This is not a finding that the
publisher is revoked. Signature success, an unavailable responder and absence
from an expired list cannot qualify the reference for software authorization.

## Eight reference packages, seven boot measurements, six running packages

Fresh independent SUDI and BIV challenges were collected through the existing
host-key-pinned SSH connection. The existing offline verifier passed identity,
chain, nonce, signature and PCR0/PCR8 reconstruction checks. Supplied SUDI CRLs
remain inside their signed validity windows; this does not qualify the stricter
revocation-age objective. See [device-verification.json](device-verification.json).

All nine measurements (Boot0, bootloader and seven OS packages) match the new
reference's exact `biv_hash` values diagnostically. The seven OS names printed
by the device agree with those independently selected by hash. The unmatched
reference package is **`cat9k-lni.17.18.01.SPA.pkg`**.

The current image is activated and committed as `17.18.01.0.163`, in INSTALL
mode using `flash:packages.conf`. The following table compares unique filenames;
multiple running roles for `rpbase` do not count as additional packages.

| Package basename, all at 17.18.01 | Image KGV / provisioning file | Signed BIV digest match | Reported by `show version running` |
| --- | --- | --- | --- |
| `cat9k-rpboot` | Yes | Yes | Yes |
| `cat9k-rpbase` | Yes | Yes | Yes |
| `cat9k-guestshell` | Yes | Yes | Yes |
| `cat9k-webui` | Yes | Yes | Yes |
| `cat9k-srdriver` | Yes | Yes | Yes |
| `cat9k-cc_srdriver` | Yes | Yes | Yes |
| `cat9k-wlc` | Yes | Yes | No |
| `cat9k-lni` | Yes | No | No |

LNI is present on flash, is 9,216 bytes, and appears in the provisioning file's
`fp_lni` mappings. Its package metadata reports `Name: fp_lni_optional`,
`BootArchitecture: none` and `Package is not bootable`. A read-only on-device
SHA-512 calculation matches the reference's **file** `sha512` value. That is a
separate diagnostic artifact check, not a substitute for `biv_hash` or a missing
PCR measurement, and it inherits the publisher qualification limitation.

An initial interpretation of seven running packages was rejected by the exact
set comparison: there are **six** unique running package filenames. All six
are measured, but WLC is also measured despite not being reported running.
Consequently, a rule that excludes every non-running package would be wrong.
See [package-coverage.json](package-coverage.json) for the exact sets and checks.

The [17.18 command reference](https://www.cisco.com/c/en/us/td/docs/switches/lan/catalyst9300/software/release/17-18/command_reference/b_1718_9300_cr/system_management_commands.html)
defines `show version running` as current package inventory. The
[BIV guide](https://www.cisco.com/c/en/us/td/docs/switches/lan/catalyst9300/software/release/17-18/configuration_guide/sys_mgmt/b_1718_sys_mgmt_9300_cg/boot_integrity_visibility.html)
describes install-mode package measurements, but its older example does not
establish this SKU/release's exact set. No public `fp_lni_optional` exclusion rule
was found. Moreover, Cisco's
[device setup guide](https://www.cisco.com/c/en/us/td/docs/switches/lan/catalyst9300/software/release/17-18/configuration_guide/sys_mgmt/b_1718_sys_mgmt_9300_cg/performing_device_setup_configuration.html)
shows another package, `cc_srdriver`, with non-bootable metadata. That example
uses an older build, but makes clear why the flag alone is insufficient.

The runtime inventory and package metadata are SSH-authenticated observations,
not TAM-signed assertions. The BIV signature binds the challenge/version/PCRs;
PCR replay authenticates the ordered digest sequence, not filenames or CLI
runtime statements. A potentially compromised OS cannot define its own trusted
exclusion policy. The mismatch is not, on its own, proof of tampering either.

**Conclusion:** the precise discrepancy and LNI artifact are identified. The
evidence supports a candidate platform-specific explanation, but neither a
complete Cisco-approved measurement profile nor authorization is established.
Do not silently remove LNI from the reference, substitute a file checksum,
insert its digest into PCR replay or infer a general optional-package exemption.

## Validation and reproduction

[checks.json](checks.json) records:

- 12 existing synthetic attestation-verifier tests passed.
- Nine one-bit-altered measurement digests failed exact reference lookup.
- Adding the reference LNI digest to the actual captured measurement list was
  rejected by PCR8 reconstruction; the missing value cannot be fabricated.
- Fresh evidence verification, package set comparisons, LNI file checksum and
  publisher positive/negative controls completed with the outcomes above.

The collector used only session pagination settings and read-only commands:
`show version`, `show inventory`, `show install summary`, `show install active`,
`show install committed`, `show boot`, `more flash:packages.conf`,
`show version running`, `show install package flash:cat9k-lni.17.18.01.SPA.pkg`,
`dir flash:cat9k-lni.17.18.01.SPA.pkg`,
`verify /sha512 flash:cat9k-lni.17.18.01.SPA.pkg`, `show platform`, and the two
fresh signed SUDI/BIV commands documented in the previous assessment.
One exploratory platform-package command was rejected. One checksum-only SSH
connection closed before a command ran; its retry succeeded.
[collection.json](collection.json) records response digests and collection times.

To reproduce, fetch the KGV bundle and independent publisher CA/CRLs from the
recorded Cisco HTTPS URLs, safely extract the named regular files and verify
the detached signature before interpreting the JSON. Repeat the explicit
OpenSSL commands in the [earlier procedure](../../spiffe-feasibility-2026-12-06/attestation-followup/README.md#kgv-publishing-trust-and-diagnostic-coverage-follow-up),
including `-crl_check_all`. Generate OCSP requests with the correct pair:

```sh
openssl ocsp -issuer innerspace.pem \
  -cert KNOWNGOODVALUESPROD-CCO_RELEASE.pem -no_nonce -reqout publisher.der
openssl ocsp -issuer crcam2.pem \
  -cert innerspace.pem -no_nonce -reqout intermediate.der
```

POST DER as `application/ocsp-request`, and test GET using URL-escaped standard
base64 DER appended to the corresponding endpoint. Do not equate transport
success with signed good status. For successful responses require issuer-
authorized signatures, exact CertID and configured signed-time freshness.

For the device checks, use new challenges, independent expected identity and
the existing offline verifier with pinned roots and supplied CRLs. Select the
single exact `cat9k_iosxe.17.18.01.SPA.bin` row, compare full `biv_hash` bytes,
and compare its nested package set with unique running/provisioning filenames.
Use the separate `sha512` field only for the on-disk LNI checksum check.
Run the verifier suite from `scripts/spiffe-feasibility`:

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -v test_attestation_verify.py
```

## Remaining qualification decisions

1. **Cisco PKI:** obtain a current authenticated status source for this exact
   publisher certificate, or an explicitly supported replacement signer/chain
   and migration policy. The Cisco CP identifies a CA outage contact; no
   message or support case has been sent by this assessment.
2. **Cisco IOS XE:** confirm the exact expected boot measurement sequence for
   C9300-24UX/17.18.01, including LNI's absence and WLC's presence, and whether a
   supported release fixes or documents the behavior. Inventory alone cannot
   authorize the omission.
3. **CVK security policy review:** approve the resulting complete profile and
   realistic revocation-freshness bounds before implementing any enrollment
   gate. The original boot-chain compatibility and workload/runtime binding
   requirements also remain in scope.

Product implementation remains gated. These results narrow the questions for
Cisco and policy review; they do not justify weakening the proposed checks.
