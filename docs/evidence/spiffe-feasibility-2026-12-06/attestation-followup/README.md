# IOS XE device identity and boot evidence

On 2026-12-06, the selected C9300-24UX running IOS XE 17.18.01 produced
signed SUDI and Boot Integrity Visibility (BIV) responses to two distinct,
fresh verifier-generated challenges. Collection used the previously pinned
SSH host key. Raw captures, the independently established inventory identity,
and the public leaf certificate remain outside the repository in a private
directory. This evidence directory contains sanitized verdicts and hashes only.

The offline verifier passed these checks:

- The captured root and intermediate certificates exactly match certificates
  independently downloaded from Cisco's public PKI service over verified HTTPS.
- Verification uses normalized single-certificate issuer files and requires the
  leaf to chain through the pinned intermediate. Additional certificates in an
  input PEM bundle cannot broaden trust or replace that intermediate.
- The leaf certificate chains to those issuers and matches the expected product
  ID and serial number from the earlier inventory, without publishing the serial.
- The leaf certificate explicitly permits digital signatures. The verifier
  requires this usage; certificates with missing or encryption-only key usage
  are rejected even when their chain and response signatures otherwise validate.
- Certificate validity and revocation checks succeed against the two supplied,
  signature-verified Cisco CRLs.
- Both RSA-2048/SHA256 evidence signatures bind the expected challenge.
- Extending the printed Boot0 and bootloader hashes reproduces signed PCR0;
  extending the seven OS-package hashes, in their printed order, reproduces PCR8.

`verification.json` records those results. `negative-checks.json` records seven
rejected offline mutations of the actual captures: changed challenges for both
responses, a changed signed PCR, a changed printed boot measurement, the wrong
inventory identity, the wrong trusted issuer and a corrupted CRL signature.
The helper's synthetic test suite separately checks OS-measurement ordering,
duplicate fields, unsupported signature versions, uint64 boundaries and equal
challenges spelled with different leading zeros. Its certificate-usage tests
cover both missing key usage and encryption-only key usage. The actual captured
SUDI has digital-signature usage and passed re-verification after this check was
added; its sanitized verdict is unchanged. Additional tests reject a leaf from
an appended unrelated root or intermediate, and a leaf signed directly by the
expected root that would leave the captured intermediate unused.

## Limits of this result

This verifies the authenticity and internal consistency of this captured boot
evidence. **The measured software has not been approved against Cisco Known Good
Values (KGV).** A mathematically correct signature and PCR replay are not a
substitute for that independent software policy. The report therefore grants
no attestation-based authorization.

The downloaded root CRL is valid from June 2026 to June 2027; the ACT2 SUDI CRL
has a June 2022 to May 2045 validity window. Validation against these signed
lists does not establish a short revocation-response interval. Their exact
validity windows and independently downloaded file hashes are retained.
The pinned legacy root and intermediate use SHA1 certificate signatures; the
leaf and both evidence signatures use SHA256. No OpenSSL authentication-level
override or disabled certificate checking was used.

The verifier requires an expected nonce supplied separately by its caller.
Changing only the echoed command or capture metadata cannot make an old
signature validate for another challenge. It is still an offline verifier:
challenge generation, expiry, one-time consumption and replay bookkeeping
belong to the collecting verifier. Revalidating this archived evidence later
does not make it fresh again.

SUDI authenticates a manufactured device identity. It does not by itself prove
operator ownership or bind an application's CSR key to that device. The BIV
format assessed here covers boot measurements, not IOx application capability
settings, process/container identity, APP_DATA confidentiality or SVID delivery.
Those remain separate qualification gates. This work does not establish an
application-accessible TPM2 interface, a TCG event-log API, a standard AIK quote,
or compatibility with SPIRE's TPM node attestor. No supported C9300/17.18
NETCONF attestation endpoint was verified; an IOS XR endpoint must not be
assumed to exist on IOS XE.

## Reproduction

The documented read-only device commands are:

```text
show platform sudi certificate sign nonce <fresh-decimal-nonce>
show platform integrity sign nonce <different-fresh-decimal-nonce>
```

The official format encodes the nonce as an unsigned 64-bit integer; its maximum
representable value is `18446744073709551615`. This capture demonstrates the
submitted 19-digit challenges, not every possible CLI parser boundary. Confirm
the target's help output before claiming its entire accepted numeric range.

The local helper needs Python 3 and OpenSSL 3. It makes no network or device
calls and does not change configuration:

```text
python3 scripts/spiffe-feasibility/attestation_verify.py \
  --sudi <private-sudi-capture.json> \
  --integrity <private-integrity-capture.json> \
  --identity <private-expected-device.json> \
  --sudi-nonce <expected-sudi-challenge> \
  --integrity-nonce <expected-integrity-challenge> \
  --trusted-root <independently-authenticated-cisco-root.pem> \
  --trusted-intermediate <independently-authenticated-act2-sudi-ca.pem> \
  --crl <root-issued.crl> --crl <intermediate-issued.crl> \
  --openssl <openssl-3-binary>
```

Each private capture is JSON with `nonce`, `command` and complete `output`;
the identity JSON has independently established `pid` and `serial`. A zero
exit code means the explicitly reported evidence checks passed. It does not
mean firmware, application or credential issuance policy was approved.

Run the synthetic suite from `scripts/spiffe-feasibility` with
`python3 -m unittest -v test_attestation_verify.py`. Its certificates and device
identity are generated test data; it requires no device access.

## Primary sources

- [C9300 IOS XE 17.18 Boot Integrity Visibility](https://www.cisco.com/c/en/us/td/docs/switches/lan/catalyst9300/software/release/17-18/configuration_guide/sys_mgmt/b_1718_sys_mgmt_9300_cg/boot_integrity_visibility.html)
  documents the two commands and the device-identity/boot-measurement scope.
- [Cisco's verifier source, pinned revision](https://github.com/CiscoDevNet/verifybiv-tool/blob/9dc31dd166f150cd7ab129f98212a2c510fdba2d/VerifySignature.py)
  defines the version-1 signed payload and PCR extension calculation. The new
  helper uses this format without depending on the old Python 2/PyCrypto tool.
- [Cisco PKI index](https://www.cisco.com/security/pki/) publishes the root,
  SUDI issuer and CRLs. `provenance.json` records the exact downloaded resources.
- [Cisco manual device verification procedure](https://www.cisco.com/c/dam/en_us/about/doing_business/trust-center/docs/cisco-manual-device-verification-process.pdf)
  separates certificate, signature and software-hash verification.
- [Cisco Integrity Verification and KGV downloads](https://www.cisco.com/c/en/us/about/trust-center/downloads.html)
  provides the independently signed reference-data route for the outstanding
  software-approval gate. Missing reference data is an unqualified result;
  it is not automatically proof of malicious software.

## KGV publishing-trust and diagnostic coverage follow-up

The 2026-12-06 follow-up is recorded in [`kgv.json`](kgv.json). Cisco's current
KGV bundle was downloaded over verified HTTPS. Its detached RSA-4096/SHA512
signature verifies, and its publishing certificate chains through independently
downloaded Cisco Innerspace SubCA RSA to Cisco Root CA M2. The leaf explicitly
permits digital signatures and is not a CA. A one-bit-corrupted detached
signature was rejected. The bundled verification script was read, never run;
its HTTP certificate URLs were replaced with Cisco's verified HTTPS endpoints.

**Publishing-key revocation remains unqualified.** The downloaded Innerspace
CRL has a valid signature but expired on 2018-12-19. Strict certificate-chain
verification with both issuer CRLs rejects it. The Root CA M2 CRL is current
through 2027-06-23. The publishing certificate's exact OCSP URI and its HTTPS
equivalent both returned HTTP 503 during this check. These observations do not
prove that the signing key is revoked. They prevent this assessment from
treating its reference as qualified for software authorization. No stale-CRL
acceptance, historical-clock override or trust downgrade was used. OpenSSL
3.6.4 and 4.1.1 agreed on the successful chain/signature checks and the expired
CRL rejection.

A separate **diagnostic-only** exact-hash comparison found all nine captured
measurements in the reference: Boot0, bootloader and seven OS packages. The
seven package matches are in the nested `pkg` array of
`cat9k_iosxe.17.18.01.SPA.bin`, whose platform is `cat9k`. All comparisons use
`biv_hash`; download-file checksums are not substituted for measured-boot
values. Each one-bit-modified measurement failed the same lookup. The JSON
lists the matching public reference filenames and counts, without publishing
raw device captures, serials or measured hash values.

The release reference contains eight packages; this capture measures seven.
Matching those seven does not establish that the device measures every
security-relevant component. Boot records also lack a product-ID binding, so
their filenames alone do not establish hardware compatibility. Reference
presence is neither vulnerability review nor operator release approval.
`known_good_software_policy` remains `not_assessed`, and authorization remains
`not_granted`. Application-container identity, CSR binding and isolation are
outside this comparison.

The JSON records the download URLs, exact archive/data/signature/certificate/
CRL hashes, certificate and CRL checks, tool versions and the diagnostic
selection. To reproduce the cryptographic distinction after extracting only
the named public members and converting the certificates/CRLs to individual
PEM files, use an explicit trust store:

```sh
openssl verify -no-CApath -no-CAstore -CAfile crcam2.pem \
  -untrusted innerspace.pem KNOWNGOODVALUESPROD-CCO_RELEASE.pem
openssl x509 -in KNOWNGOODVALUESPROD-CCO_RELEASE.pem -pubkey -noout \
  > publisher-public-key.pem
openssl dgst -sha512 -verify publisher-public-key.pem \
  -signature Cisco_KnownGoodValues.json.signature Cisco_KnownGoodValues.json
openssl verify -no-CApath -no-CAstore -CAfile crcam2.pem \
  -untrusted innerspace.pem -CRLfile publisher-crls.pem -crl_check_all \
  KNOWNGOODVALUESPROD-CCO_RELEASE.pem
```

For this exact snapshot the first three commands succeed; the last fails with
`CRL has expired`. `publisher-crls.pem` contains only the two independently
downloaded CRLs. For the diagnostic lookup, parse the capture with the existing
`measurement_hashes` helper; compare its Boot0 and bootloader bytes against
`bulkHash` entries with `dtype` `boot0` and `blr`, respectively, and compare
the seven OS values against `pkg[*].biv_hash` in the exact release row above.
Compare full decoded hash bytes, not substrings or filenames. This procedure
must not convert an unqualified reference into an authorization decision.
