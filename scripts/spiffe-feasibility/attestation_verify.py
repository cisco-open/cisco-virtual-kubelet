#!/usr/bin/env python3
# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Offline, test-only verification of Cisco SUDI and BIV version-1 evidence.

No device/network access. Requires OpenSSL 3 and independently authenticated
root/intermediate PEM files; never trusts a root just because a device sent it.
Wire format and PCR extension algorithm are documented in Cisco's reference:
https://github.com/CiscoDevNet/verifybiv-tool/blob/9dc31dd166f150cd7ab129f98212a2c510fdba2d/VerifySignature.py
The helper intentionally accepts only RSA-2048/SHA256 evidence signatures.
Successful evidence verification does not approve firmware or attest a container.
"""

import argparse
import base64
import hashlib
import json
from pathlib import Path
import re
import struct
import subprocess
import tempfile


class VerificationError(ValueError):
    """A bounded, non-sensitive failure category suitable for public evidence."""


def require(condition, reason):
    if not condition:
        raise VerificationError(reason)


def nonce_bytes(value):
    require(isinstance(value, str) and re.fullmatch(r"[0-9]{1,20}", value), "invalid_nonce")
    number = int(value)
    require(0 <= number < 2**64, "nonce_out_of_range")
    return struct.pack(">Q", number)


def run_openssl(openssl, arguments, data=None):
    try:
        result = subprocess.run([openssl, *arguments], input=data, capture_output=True, timeout=20)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise VerificationError("openssl_unavailable_or_timeout") from exc
    # Never emit OpenSSL stderr: certificate subjects can contain device serials.
    require(result.returncode == 0, "openssl_verification_failed")
    return result.stdout


def certificates(text):
    bodies = re.findall(r"-----BEGIN CERTIFICATE-----\s*([A-Za-z0-9+/=\s]+?)\s*-----END CERTIFICATE-----", text)
    require(len(bodies) == 3, "expected_exactly_three_certificates")
    try:
        return [base64.b64decode(re.sub(r"\s", "", body), validate=True) for body in bodies]
    except ValueError as exc:
        raise VerificationError("invalid_certificate_encoding") from exc


def pem(der):
    body = base64.b64encode(der).decode()
    return ("-----BEGIN CERTIFICATE-----\n" + "\n".join(body[i:i+64] for i in range(0, len(body), 64)) + "\n-----END CERTIFICATE-----\n").encode()


def hex_value(value, sizes):
    require(bool(re.fullmatch(r"[0-9A-Fa-f]+", value)), "invalid_hex_value")
    require(len(value) in sizes, "unexpected_hash_or_signature_length")
    return bytes.fromhex(value)


def field(text, label, pattern):
    values = re.findall(r"^" + re.escape(label) + r":[ \t]*(" + pattern + r")[ \t]*$", text, re.M)
    require(len(values) == 1, "missing_or_duplicate_" + label.lower().replace(" ", "_"))
    return values[0]


def signature(text):
    version = field(text, "Signature version", r"[0-9]+")
    require(version == "1", "unsupported_signature_version")
    lines = text.splitlines()
    indices = [i for i, line in enumerate(lines) if line.strip() == "Signature:"]
    require(len(indices) == 1, "missing_or_duplicate_signature")
    chunks = []
    for line in lines[indices[0]+1:]:
        if not re.fullmatch(r"[ \t]*[0-9A-Fa-f]+[ \t]*", line):
            break
        chunks.append(line.strip())
    return hex_value("".join(chunks), {512})


def measurement_hashes(text):
    boot0 = hex_value(field(text, "Boot 0 Hash", r"[0-9A-Fa-f]+"), {64, 128})
    bootloader = hex_value(field(text, "Boot Loader Hash", r"[0-9A-Fa-f]+"), {64, 128})
    singular = re.findall(r"^OS Hash:[ \t]*([0-9A-Fa-f]+)[ \t]*$", text, re.M)
    plural = re.findall(r"^OS Hashes:[ \t]*\n(.*?)^PCR0:", text, re.M | re.S)
    require((len(singular), len(plural)) in {(1, 0), (0, 1)}, "ambiguous_os_measurements")
    if singular:
        return [boot0, bootloader], [hex_value(singular[0], {64, 128})]
    hashes = []
    names = set()
    for line in plural[0].splitlines():
        require(bool(line.strip()), "empty_os_measurement")
        match = re.fullmatch(r"([A-Za-z0-9_.+/-]+):[ \t]+([0-9A-Fa-f]+)[ \t]*", line)
        require(match is not None, "unsupported_os_measurement_format")
        require(match[1] not in names, "duplicate_os_measurement")
        names.add(match[1])
        hashes.append(hex_value(match[2], {64, 128}))
    require(0 < len(hashes) <= 128, "invalid_os_measurement_count")
    return [boot0, bootloader], hashes


def expected_pcr(measurements):
    current = bytes(32)
    for value in measurements:
        current = hashlib.sha256(current + hashlib.sha256(value).digest()).digest()
    return current


def capture_output(capture, command, expected_nonce):
    nonce_bytes(expected_nonce)
    require(capture.get("nonce") == expected_nonce, "capture_nonce_mismatch")
    require(capture.get("command") == command + " " + expected_nonce, "capture_command_mismatch")
    output = capture.get("output")
    require(isinstance(output, str) and 0 < len(output) <= 1024*1024, "invalid_capture_output")
    return output.replace("\r\n", "\n").replace("\r", "\n")


def verify(sudi_capture, integrity_capture, identity, sudi_nonce, integrity_nonce,
           root_file, intermediate_file, openssl="openssl", crl_files=()):
    version = run_openssl(openssl, ["version"]).decode().strip()
    require(version.startswith("OpenSSL 3."), "openssl_3_required")
    sudi = capture_output(sudi_capture, "show platform sudi certificate sign nonce", sudi_nonce)
    integrity = capture_output(integrity_capture, "show platform integrity sign nonce", integrity_nonce)
    require(nonce_bytes(sudi_nonce) != nonce_bytes(integrity_nonce), "distinct_challenges_required")
    der = certificates(sudi)
    trusted_root = run_openssl(openssl, ["x509", "-in", str(root_file), "-outform", "DER"])
    trusted_intermediate = run_openssl(openssl, ["x509", "-in", str(intermediate_file), "-outform", "DER"])
    require(der[0] == trusted_root and der[1] == trusted_intermediate, "independent_ca_mismatch")
    require(len(crl_files) in {0, 2}, "both_issuer_crls_required")
    expected_pid, expected_serial = identity.get("pid"), identity.get("serial")
    require(all(isinstance(v, str) and re.fullmatch(r"[A-Za-z0-9_.-]{1,128}", v)
                for v in (expected_pid, expected_serial)), "invalid_expected_identity")

    with tempfile.TemporaryDirectory(prefix="cvk-biv-verify-") as temp:
        work = Path(temp)
        leaf = work / "leaf.pem"
        leaf.write_bytes(pem(der[2]))
        leaf.chmod(0o600)
        # openssl x509 reads one certificate, whereas verify trusts every
        # certificate in a PEM bundle. Use only the exact DER pins compared
        # above so appended certificates cannot broaden either issuer input.
        pinned_root = work / "root.pem"
        pinned_intermediate = work / "intermediate.pem"
        pinned_root.write_bytes(pem(trusted_root))
        pinned_intermediate.write_bytes(pem(trusted_intermediate))
        chain_args = ["verify", "-no-CApath", "-no-CAstore", "-CAfile", str(pinned_root),
                      "-untrusted", str(pinned_intermediate)]
        # Pinning both issuers limits trust to these explicit Cisco certificates.
        # No auth_level downgrade is performed for their legacy SHA1 signatures.
        run_openssl(openssl, [*chain_args, str(leaf)])
        # The full path must also use the expected intermediate: a leaf signed
        # directly by the root must not leave the captured intermediate unused.
        run_openssl(openssl, ["verify", "-no-CAfile", "-no-CApath", "-no-CAstore", "-partial_chain",
                             "-trusted", str(pinned_intermediate), str(leaf)])
        run_openssl(openssl, ["verify", "-no-CApath", "-no-CAstore", "-check_ss_sig",
                             "-CAfile", str(pinned_root), str(pinned_root)])
        crl_dates = []
        if crl_files:
            crls = []
            for path in crl_files:
                data = Path(path).read_bytes()
                form = "PEM" if b"-----BEGIN X509 CRL-----" in data else "DER"
                crls.append(run_openssl(openssl, ["crl", "-inform", form, "-in", str(path), "-outform", "PEM"]))
                dates = run_openssl(openssl, ["crl", "-inform", form, "-in", str(path),
                                              "-noout", "-lastupdate", "-nextupdate"]).decode().strip()
                crl_dates.append(dates.splitlines())
            bundle = work / "crls.pem"
            bundle.write_bytes(b"".join(crls))
            run_openssl(openssl, [*chain_args, "-CRLfile", str(bundle), "-crl_check_all", str(leaf)])
        subject = run_openssl(openssl, ["x509", "-in", str(leaf), "-noout", "-subject", "-nameopt", "RFC2253"]).decode().strip()
        identities = re.findall(r"(?:^subject=|,)serialNumber=PID:([A-Za-z0-9_.-]+) SN:([A-Za-z0-9_.-]+)(?:,|$)", subject)
        require(identities == [(expected_pid, expected_serial)], "expected_device_identity_mismatch")
        leaf_text = run_openssl(openssl, ["x509", "-in", str(leaf), "-noout", "-text"]).decode()
        require("CA:FALSE" in leaf_text, "sudi_leaf_must_not_be_ca")
        require(set(re.findall(r"Signature Algorithm: ([^\r\n]+)", leaf_text)) == {"sha256WithRSAEncryption"}, "unsupported_sudi_certificate_algorithm")
        usage_text = run_openssl(openssl, ["x509", "-in", str(leaf), "-noout", "-ext", "keyUsage"]).decode()
        usage = re.fullmatch(r"X509v3 Key Usage:(?: critical)?\r?\n[ \t]*([^\r\n]+)\r?\n?", usage_text)
        require(usage is not None and "Digital Signature" in {value.strip() for value in usage[1].split(",")},
                "sudi_leaf_requires_digital_signature")
        public_key = work / "public.pem"
        public_key.write_bytes(run_openssl(openssl, ["x509", "-in", str(leaf), "-pubkey", "-noout"]))
        key_text = run_openssl(openssl, ["rsa", "-pubin", "-in", str(public_key), "-text", "-noout"]).decode()
        require("Public-Key: (2048 bit)" in key_text, "unsupported_sudi_key_size")
        pcr0 = hex_value(field(integrity, "PCR0", r"[0-9A-Fa-f]+"), {64})
        pcr8 = hex_value(field(integrity, "PCR8", r"[0-9A-Fa-f]+"), {64})
        signed = [
            (sudi, nonce_bytes(sudi_nonce) + struct.pack(">I", 1) + b"".join(der)),
            (integrity, nonce_bytes(integrity_nonce) + struct.pack(">I", 1) + pcr0 + pcr8),
        ]
        for index, (report, payload) in enumerate(signed):
            sig = work / f"signature-{index}.bin"
            sig.write_bytes(signature(report))
            run_openssl(openssl, ["dgst", "-sha256", "-verify", str(public_key), "-signature", str(sig)], payload)
        boot, os_hashes = measurement_hashes(integrity)
        require(expected_pcr(boot) == pcr0, "pcr0_measurement_replay_mismatch")
        require(expected_pcr(os_hashes) == pcr8, "pcr8_measurement_replay_mismatch")

    return {
        "schema_version": 1,
        "scope": "offline_sudi_and_biv_evidence_only",
        "cryptographic_evidence_valid": True,
        "independent_cisco_ca_match": True,
        "certificate_chain_valid": True,
        "certificate_revocation": "valid_against_supplied_crls" if crl_files else "not_assessed",
        "crl_validity_windows": crl_dates,
        "expected_device_identity_matched": True,
        "nonce_binding_verified": True,
        "distinct_challenges": True,
        "fresh_challenge_issuance_and_single_use": "collector_responsibility_not_proven_by_offline_reverification",
        "evidence_signature_algorithm": "RSA-2048-PKCS1v1.5-SHA256",
        "pcr0_measurement_replay_valid": True,
        "pcr8_measurement_replay_valid": True,
        "os_measurement_count": len(os_hashes),
        "known_good_software_policy": "not_assessed",
        "device_ownership_and_remote_channel_binding": "not_proven_by_sudi_alone",
        "container_identity_and_isolation": "not_assessed",
        "overall_attestation_authorization": "not_granted",
        "openssl": version,
        "sudi_output_sha256": hashlib.sha256(sudi.encode()).hexdigest(),
        "integrity_output_sha256": hashlib.sha256(integrity.encode()).hexdigest(),
        "trusted_root_der_sha256": hashlib.sha256(trusted_root).hexdigest(),
        "trusted_intermediate_der_sha256": hashlib.sha256(trusted_intermediate).hexdigest(),
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sudi", required=True, type=Path, help="Private JSON capture: nonce, command, output")
    parser.add_argument("--integrity", required=True, type=Path)
    parser.add_argument("--identity", required=True, type=Path, help="Independent private JSON: pid, serial")
    parser.add_argument("--sudi-nonce", required=True, help="Expected challenge from verifier state")
    parser.add_argument("--integrity-nonce", required=True)
    parser.add_argument("--trusted-root", required=True, type=Path)
    parser.add_argument("--trusted-intermediate", required=True, type=Path)
    parser.add_argument("--crl", type=Path, action="append", default=[])
    parser.add_argument("--openssl", default="openssl")
    args = parser.parse_args()
    try:
        report = verify(json.loads(args.sudi.read_text()), json.loads(args.integrity.read_text()),
                        json.loads(args.identity.read_text()), args.sudi_nonce, args.integrity_nonce,
                        args.trusted_root, args.trusted_intermediate, args.openssl, args.crl)
    except (VerificationError, OSError, ValueError) as exc:
        reason = str(exc) if isinstance(exc, VerificationError) else "invalid_or_unreadable_input"
        print(json.dumps({"cryptographic_evidence_valid": False, "failure": reason}))
        raise SystemExit(1)
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
