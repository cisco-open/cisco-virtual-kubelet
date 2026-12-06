# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Synthetic offline evidence only: no lab access or real device identities."""

import copy
import hashlib
import os
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile
import unittest

import attestation_verify as verifier


OPENSSL = os.environ.get("OPENSSL", shutil.which("openssl") or "openssl")
if Path("/opt/homebrew/opt/openssl@3/bin/openssl").exists() and "OPENSSL" not in os.environ:
    OPENSSL = "/opt/homebrew/opt/openssl@3/bin/openssl"


class EvidenceTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        version = subprocess.run([OPENSSL, "version"], capture_output=True, text=True)
        if version.returncode or not version.stdout.startswith("OpenSSL 3."):
            raise unittest.SkipTest("OpenSSL 3 required for offline certificate tests")
        cls.temp = tempfile.TemporaryDirectory(prefix="cvk-synthetic-biv-")
        cls.work = Path(cls.temp.name)
        cls.cmd(["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "root.key",
                 "-out", "root.pem", "-subj", "/CN=Synthetic Test Root", "-days", "2", "-sha256",
                 "-addext", "basicConstraints=critical,CA:TRUE",
                 "-addext", "keyUsage=critical,keyCertSign,cRLSign"])
        cls.issue("intermediate", "root", "/CN=Synthetic Test Issuer", "critical,CA:TRUE,pathlen:0", "keyCertSign,cRLSign", 2)
        cls.issue("leaf", "intermediate", "/CN=Synthetic Device/serialNumber=PID:C9300-24UX SN:TESTSERIAL01",
                  "critical,CA:FALSE", "digitalSignature", 3)
        cls.der = [cls.cmd(["x509", "-in", name + ".pem", "-outform", "DER"]) for name in ("root", "intermediate", "leaf")]
        cls.boot = [bytes([1])*32, bytes([2])*64]
        cls.os_hashes = [bytes([3])*64, bytes([4])*64]
        cls.pcr0 = verifier.expected_pcr(cls.boot)
        cls.pcr8 = verifier.expected_pcr(cls.os_hashes)
        sudi_payload = struct.pack(">QI", 100, 1) + b"".join(cls.der)
        integrity_payload = struct.pack(">QI", 101, 1) + cls.pcr0 + cls.pcr8
        sudi_sig = cls.sign(sudi_payload)
        integrity_sig = cls.sign(integrity_payload)
        cls.sudi = {"nonce": "100", "command": "show platform sudi certificate sign nonce 100",
                    "output": "".join(verifier.pem(x).decode() for x in cls.der) + "Signature version: 1\nSignature:\n" + sudi_sig + "\n"}
        cls.integrity = {"nonce": "101", "command": "show platform integrity sign nonce 101", "output":
                         "Boot 0 Hash: " + cls.boot[0].hex() + "\nBoot Loader Hash: " + cls.boot[1].hex() +
                         "\nOS Hashes:\none.pkg: " + cls.os_hashes[0].hex() + "\ntwo.pkg: " + cls.os_hashes[1].hex() +
                         "\nPCR0: " + cls.pcr0.hex() + "\nPCR8: " + cls.pcr8.hex() +
                         "\nSignature version: 1\nSignature:\n" + integrity_sig + "\n"}

    @classmethod
    def cmd(cls, arguments, data=None):
        return subprocess.run([OPENSSL, *arguments], cwd=cls.work, input=data, capture_output=True, check=True).stdout

    @classmethod
    def issue(cls, name, issuer, subject, constraints, usage, serial):
        cls.cmd(["req", "-new", "-newkey", "rsa:2048", "-nodes", "-keyout", name + ".key",
                 "-out", name + ".csr", "-subj", subject])
        usage_extension = "keyUsage=critical," + usage + "\n" if usage else ""
        (cls.work / (name + ".ext")).write_text("basicConstraints=" + constraints + "\n" + usage_extension + "subjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid,issuer\n")
        cls.cmd(["x509", "-req", "-in", name + ".csr", "-CA", issuer + ".pem", "-CAkey", issuer + ".key",
                 "-set_serial", str(serial), "-out", name + ".pem", "-days", "2", "-sha256", "-extfile", name + ".ext"])

    @classmethod
    def sign(cls, data, key="leaf.key"):
        return cls.cmd(["dgst", "-sha256", "-sign", key], data).hex()

    @classmethod
    def tearDownClass(cls):
        cls.temp.cleanup()

    def verify(self, sudi=None, integrity=None, **changes):
        args = dict(sudi_capture=sudi or self.sudi, integrity_capture=integrity or self.integrity,
                    identity={"pid": "C9300-24UX", "serial": "TESTSERIAL01"}, sudi_nonce="100", integrity_nonce="101",
                    root_file=self.work / "root.pem", intermediate_file=self.work / "intermediate.pem", openssl=OPENSSL)
        args.update(changes)
        return verifier.verify(**args)

    def evidence_for_leaf(self, name):
        der = [*self.der[:2], self.cmd(["x509", "-in", name + ".pem", "-outform", "DER"])]
        sudi = copy.deepcopy(self.sudi)
        sudi["output"] = "".join(verifier.pem(x).decode() for x in der) + "Signature version: 1\nSignature:\n" + self.sign(
            struct.pack(">QI", 100, 1) + b"".join(der), name + ".key") + "\n"
        integrity = copy.deepcopy(self.integrity)
        integrity["output"] = integrity["output"].split("Signature:\n")[0] + "Signature:\n" + self.sign(
            struct.pack(">QI", 101, 1) + self.pcr0 + self.pcr8, name + ".key") + "\n"
        return sudi, integrity

    def test_valid_evidence_is_not_firmware_or_container_authorization(self):
        report = self.verify()
        self.assertTrue(report["cryptographic_evidence_valid"])
        self.assertEqual(report["known_good_software_policy"], "not_assessed")
        self.assertEqual(report["certificate_revocation"], "not_assessed")
        self.assertEqual(report["container_identity_and_isolation"], "not_assessed")
        self.assertEqual(report["overall_attestation_authorization"], "not_granted")
        self.assertNotIn("TESTSERIAL01", str(report))

    def test_wrong_nonce_fails_even_when_capture_metadata_is_rewritten(self):
        for kind in ("sudi", "integrity"):
            with self.subTest(kind=kind):
                capture = copy.deepcopy(getattr(self, kind))
                capture["nonce"] = "102"
                capture["command"] = capture["command"].rsplit(" ", 1)[0] + " 102"
                with self.assertRaisesRegex(verifier.VerificationError, "openssl_verification_failed"):
                    self.verify(**{kind: capture, kind + "_nonce": "102"})

    def test_sudi_leaf_requires_explicit_digital_signature_key_usage(self):
        for usage in ("keyEncipherment", None):
            with self.subTest(key_usage=usage):
                self.issue("no_signing_usage", "intermediate", "/CN=Synthetic Device/serialNumber=PID:C9300-24UX SN:TESTSERIAL01",
                           "critical,CA:FALSE", usage, 4)
                sudi, integrity = self.evidence_for_leaf("no_signing_usage")
                with self.assertRaisesRegex(verifier.VerificationError, "sudi_leaf_requires_digital_signature"):
                    self.verify(sudi=sudi, integrity=integrity)

    def test_appended_trust_anchor_cannot_broaden_pinned_issuers(self):
        self.cmd(["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", "other_root.key",
                  "-out", "other_root.pem", "-subj", "/CN=Unrelated Test Root", "-days", "2", "-sha256",
                  "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign,cRLSign"])
        self.issue("foreign_leaf", "other_root", "/CN=Synthetic Device/serialNumber=PID:C9300-24UX SN:TESTSERIAL01",
                   "critical,CA:FALSE", "digitalSignature", 5)
        bundle = self.work / "root_bundle.pem"
        bundle.write_bytes((self.work / "root.pem").read_bytes() + (self.work / "other_root.pem").read_bytes())
        self.assertTrue(self.verify(root_file=bundle)["cryptographic_evidence_valid"])
        sudi, integrity = self.evidence_for_leaf("foreign_leaf")
        with self.assertRaisesRegex(verifier.VerificationError, "openssl_verification_failed"):
            self.verify(sudi=sudi, integrity=integrity, root_file=bundle)

    def test_leaf_must_chain_through_expected_intermediate(self):
        self.issue("direct_root_leaf", "root", "/CN=Synthetic Device/serialNumber=PID:C9300-24UX SN:TESTSERIAL01",
                   "critical,CA:FALSE", "digitalSignature", 6)
        sudi, integrity = self.evidence_for_leaf("direct_root_leaf")
        with self.assertRaisesRegex(verifier.VerificationError, "openssl_verification_failed"):
            self.verify(sudi=sudi, integrity=integrity)

    def test_appended_intermediate_cannot_replace_pinned_intermediate(self):
        self.issue("other_intermediate", "root", "/CN=Unrelated Test Issuer",
                   "critical,CA:TRUE,pathlen:0", "keyCertSign,cRLSign", 7)
        self.issue("other_issuer_leaf", "other_intermediate", "/CN=Synthetic Device/serialNumber=PID:C9300-24UX SN:TESTSERIAL01",
                   "critical,CA:FALSE", "digitalSignature", 8)
        bundle = self.work / "intermediate_bundle.pem"
        bundle.write_bytes((self.work / "intermediate.pem").read_bytes() + (self.work / "other_intermediate.pem").read_bytes())
        self.assertTrue(self.verify(intermediate_file=bundle)["cryptographic_evidence_valid"])
        sudi, integrity = self.evidence_for_leaf("other_issuer_leaf")
        with self.assertRaisesRegex(verifier.VerificationError, "openssl_verification_failed"):
            self.verify(sudi=sudi, integrity=integrity, intermediate_file=bundle)

    def test_changed_signed_pcr_is_rejected(self):
        changed = copy.deepcopy(self.integrity)
        changed["output"] = changed["output"].replace(self.pcr0.hex(), bytes(32).hex())
        with self.assertRaisesRegex(verifier.VerificationError, "openssl_verification_failed"):
            self.verify(integrity=changed)

    def test_equal_uint64_challenges_are_rejected_despite_different_decimal_spelling(self):
        sudi = copy.deepcopy(self.sudi)
        integrity = copy.deepcopy(self.integrity)
        for capture, nonce in ((sudi, "01"), (integrity, "1")):
            capture["nonce"] = nonce
            capture["command"] = capture["command"].rsplit(" ", 1)[0] + " " + nonce
        with self.assertRaisesRegex(verifier.VerificationError, "distinct_challenges_required"):
            self.verify(sudi=sudi, integrity=integrity, sudi_nonce="01", integrity_nonce="1")

    def test_unsigned_measurement_change_is_rejected_by_pcr_replay(self):
        changed = copy.deepcopy(self.integrity)
        changed["output"] = changed["output"].replace(self.boot[0].hex(), bytes(32).hex())
        with self.assertRaisesRegex(verifier.VerificationError, "pcr0_measurement_replay_mismatch"):
            self.verify(integrity=changed)

    def test_os_order_is_part_of_pcr_replay(self):
        changed = copy.deepcopy(self.integrity)
        changed["output"] = changed["output"].replace("one.pkg: " + self.os_hashes[0].hex() + "\ntwo.pkg: " + self.os_hashes[1].hex(),
                                                    "two.pkg: " + self.os_hashes[1].hex() + "\none.pkg: " + self.os_hashes[0].hex())
        with self.assertRaisesRegex(verifier.VerificationError, "pcr8_measurement_replay_mismatch"):
            self.verify(integrity=changed)

    def test_identity_ca_version_and_duplicates_fail_closed(self):
        with self.assertRaisesRegex(verifier.VerificationError, "expected_device_identity_mismatch"):
            self.verify(identity={"pid": "C9300-24UX", "serial": "DIFFERENT"})
        with self.assertRaisesRegex(verifier.VerificationError, "independent_ca_mismatch"):
            self.verify(root_file=self.work / "intermediate.pem")
        changed = copy.deepcopy(self.integrity)
        changed["output"] = changed["output"].replace("Signature version: 1", "Signature version: 2")
        with self.assertRaisesRegex(verifier.VerificationError, "unsupported_signature_version"):
            self.verify(integrity=changed)
        changed = copy.deepcopy(self.integrity)
        changed["output"] += "PCR0: " + self.pcr0.hex() + "\n"
        with self.assertRaisesRegex(verifier.VerificationError, "missing_or_duplicate_pcr0"):
            self.verify(integrity=changed)

    def test_uint64_boundaries(self):
        self.assertEqual(verifier.nonce_bytes("0"), bytes(8))
        self.assertEqual(verifier.nonce_bytes(str(2**64-1)), bytes([255])*8)
        for value in (str(2**64), "-1", "+1", "1.0", "", " 1"):
            with self.subTest(value=value), self.assertRaises(verifier.VerificationError):
                verifier.nonce_bytes(value)


if __name__ == "__main__":
    unittest.main()
