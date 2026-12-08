# KGV design and certificate lifecycle assessment

Assessment: 8 December 2026. This supplements the
[qualification checks](README.md) with publisher-certificate alternatives and
Cisco's published verification behavior. **No certificate generation, issuance,
device changes or CVK product implementation is warranted by these results.**

## Findings and recommendation

| Question | Assessment |
| --- | --- |
| Is the KGV publisher certificate expired? | No. The inspected leaf is valid from 26 August 2016 to 11 November 2037. Its issuer's CRL is expired. |
| Is failure to obtain current revocation status documented as intentional? | Not established. Published KGV tooling demonstrates chain/signature verification and offline consumption, but no KGV-specific revocation exception or replacement service was found. |
| Does a newer published issuer certificate fix it? | No. The 2016 SHA-256-signed Innerspace variant has the same issuer key as the 2015 SHA-512 variant. Both validate the leaf's chain; both still fail the full CRL check. |
| Is every package in the KGV image entry required to be measured? | Not by the inspected Cisco reference matching function. It validates reported measurements against a catalog without demanding reverse set equality. |
| Is LNI's absence on this SKU/release confirmed by design? | No. Optional-component behavior is plausible, but no authoritative inclusion/exclusion rule was found. Neither a defect nor tampering has been established. |

The earlier eight/reference, seven/measured, six/running facts remain correct.
Their interpretation needs precision: a catalog-count difference is **not by
itself a failed Cisco KGV match**. CVK's stronger full-coverage and current-status
requirements are proposed assurance policy, not requirements demonstrated by
the published KGV tools. This assessment does not approve changing that policy.

## Publisher: certificate validity versus status availability

The same publisher certificate accompanies the downloaded 6 and 8 December
bundles. Its public serial is `BB336FC62CF290A0`; its DER SHA-256 fingerprint is
`cc84840e9d8a1e31c30cbca9b87e870bfd350bd13a5240165c766e9dae964c59`.
This is the Cisco **KGV signing identity**, not the device's SUDI, CAF HTTPS
certificate or a SPIRE workload SVID. Replacing any of those other identities
would not repair KGV publisher status.

Cisco's bundle README and `verify_3tier_cert_chain()` use ordinary chain
validation followed by detached signature verification. The supplied script
pins the root and Innerspace certificate file hashes; it does not request CRL
or OCSP checks. The [Trust Center](https://www.cisco.com/c/en/us/about/trust-center/downloads.html)
requires KGV signature verification, and the
[Catalyst Center guide](https://www.cisco.com/c/en/us/td/docs/cloud-systems-management/network-automation-and-management/catalyst-center/2-3-7/admin_guide/b_cisco_catalyst_center_admin_guide_237/b_cisco_dna_center_admin_guide_2_3_7_chapter_010.html)
explicitly supports air-gap import. These establish an offline consumption
workflow; they do not establish an assertion of current non-revocation.
The bundle script was inspected, not executed or adopted.

The issuer's policy OID is `1.3.6.1.4.1.9.21.1.26.0`, but its CPS URI points
only to the generic [Cisco policy index](https://www.cisco.com/security/pki/policies/).
No public Innerspace-specific CP/CPS was found there or through the reviewed
sources. The unified
[Root CA policy](https://www.cisco.com/security/pki/policies/CiscoRootCA-CP.pdf)
has broad Cisco OID applicability wording and general status-publication
requirements, while its root-population description is narrower. It is not
enough to conclude that this particular KGV leaf's unavailable service is an
intentional exception or a proven policy violation. Cisco must clarify that
operational contract. CVK's proposed seven-day CRL age is explicitly our review
choice, not a quoted Cisco KGV requirement.

### Alternate issuer and query checks

Both Innerspace variants linked from the current
[Cisco PKI index](https://www.cisco.com/security/pki/) were retrieved over verified
HTTPS:

| Issuer variant | Issued | Expires | Effect |
| --- | --- | --- | --- |
| `innerspace.cer`, signed with SHA-512 | 17 August 2015 | 12 November 2037 | Existing pinned issuer; chain passes, publisher CRL check fails. |
| `innerspace_sha256.cer`, signed with SHA-256 | 21 April 2016 | 12 November 2037 | Different certificate/serial, same SPKI and subject-key identifier; same failure. |

Their SPKI SHA-256 is identical:
`0b6c802cc65a4244db692815eeab06deb9441b0c84b54217bcaf5b8fb1709a04`.
The alternative is a re-certification of the issuer key, not a new KGV signing
key or a migrated leaf-status policy. Merely changing the trust-store file
would also depart from the bundle script's exact issuer-file pin. Neither
certificate was substituted into CVK configuration.

Additional queries tested the publisher at the intermediate's `pkicvs` OCSP
endpoint as a **diagnostic**, not an assumed supported migration. Both SHA-1
and SHA-256 CertID requests returned OCSP `unauthorized (6)`. The default
intermediate with SHA-256 CertID and the alternative intermediate with SHA-1
CertID returned the same error. The publisher's advertised endpoint again
returned HTTP 503. These responses provide no signed good/revoked status, nor
proof of why the service is unavailable. See [issuer-options.json](issuer-options.json).

Both OpenSSL versions reproduced the chain/expired-CRL results. DER certificate
fingerprints were checked independently with Python SHA-256 and OpenSSL 3/4;
download-file hashes are recorded separately from DER fingerprints.

### What should be renewed or issued?

1. **First seek current status for the existing leaf.** A fresh authenticated
   Innerspace CRL or an authorized, current OCSP response could resolve this
   without replacing a certificate. An expired CRL is not evidence that the
   still-valid publisher leaf needs renewal. See the CRL `nextUpdate` model in
   [RFC 5280](https://www.rfc-editor.org/rfc/rfc5280.html#section-5.1.2.5).
2. **If Cisco has migrated the service or signing hierarchy**, obtain Cisco's
   official replacement KGV certificate/chain and migration instructions.
   A new signing key requires a matching new bundle signature. A same-key
   reissue must still have a supported trust/status policy; reissuing under the
   same unavailable service alone does not solve the problem.
3. **Do not generate a customer replacement for the Cisco signing identity.**
   CVK cannot make its own certificate or status response authoritative for
   Cisco-published KGV signatures. A separately approved operator reference is
   a different assurance profile, not a renewal of Cisco trust.

Cisco's [Trusted Root Stores README](https://www.cisco.com/security/pki/trs/readme.html)
does describe issuing a new signing certificate per bundle version. That is
the **TRS** service and a different issuer, not documented KGV behavior. It is
a useful lifecycle question for Cisco, not a basis for substituting TRS
certificates or applying its expiry handling to KGV.

## LNI: catalog matching is not a complete boot policy

The public CiscoDevNet BootIntegrityValidator source was inspected at commit
`efbcab5417852cd73a4ded266ff5ca2a4d2d6eee`. Its
[v2 OS matching function](https://github.com/CiscoDevNet/BootIntegrityValidator/blob/efbcab5417852cd73a4ded266ff5ca2a4d2d6eee/BootIntegrityValidator/__init__.py#L1542-L1578)
builds a KGV filename/digest mapping and checks the **supplied** measurements.
It does not require every catalog package to appear. In this non-monolithic
path the mapping spans OS-image entries; it is not itself a strict per-device
SKU/release allowlist. This is a public reference implementation, not evidence
of Catalyst Center's deployed validator or the pilot's boot-selection code.

Four isolated checks ran the unmodified matching function with controlled
dependencies and the downloaded reference: seven correct packages accepted;
six correct packages accepted; incorrect digest rejected; unknown filename
rejected. [matching-contract.json](matching-contract.json) pins the source and
data hashes. These are **matching-function tests**, not the complete Cisco
validator, device authentication or our pilot's v1 attestation path. They
demonstrate this function's catalog-matching behavior without certifying
completeness or LNI policy.

The image entry's eight package objects contain filenames, file checksums and
`biv_hash`; they contain no SKU/optional-role/exclusion rule. Its LNI digest is
an ordinary reference entry. The 9,216-byte file and literal `fp_lni_optional`
metadata make a platform-specific optional-component or placeholder explanation
plausible. No payload-content inspection established an empty/non-executable
artifact, and no public rule explaining its measurement selection was found.

The published [C9300 17.18 release notes](https://www.cisco.com/c/en/us/td/docs/switches/lan/catalyst9300/software/release/17-18/release_notes/ol-17-18-9300.html)
do not identify a corresponding LNI/BIV caveat or fix in the reviewed list;
this is not proof that no internal issue exists. Cisco also publishes BIV
examples measuring LNI on other hardware/image families, so a universal
exclusion is unsupported. The prior WLC/non-running and cc_srdriver/non-bootable
counterexamples remain relevant.

**Recommended policy direction for review:** treat KGV as a measurement
catalog, validate every reported digest and the signed PCR sequence, and
define any required minimum components/coverage in a separately approved
platform profile. Do not equate image-catalog length with required boot
measurement count, or let unsigned runtime metadata create exclusions. The
exact C9300-24UX/17.18.01 LNI inclusion rule remains a Cisco qualification
question before claiming complete coverage for workload enrollment.

## Review outcome

The branch should continue to distinguish:

- Authentic device evidence and diagnostic matches for all reported hashes.
- Successful KGV chain/signature verification under the published procedure.
- Publisher revocation unqualified under the proposed CVK assurance policy.
- Platform measurement completeness not yet approved for workload enrollment.

Ask Cisco PKI/KGV owners whether the intended model uses current per-leaf
status, controlled offline trust-anchor withdrawal, or a replacement signer;
request the authoritative procedure and current material. Ask IOS XE owners
for the expected measurement sequence and conditional inclusion rule covering
LNI and WLC on the exact pilot. No external message or support case was sent.
Product implementation remains gated; these findings are for policy review.
