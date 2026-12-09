#!/usr/bin/env python3
# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Keep the reserved identity gate closed with and without Helm schema validation."""
import pathlib
import subprocess
import unittest

CHART = pathlib.Path(__file__).resolve().parents[1]


def render(*args):
    return subprocess.run(
        ["helm", "template", "cvk", str(CHART), "--namespace", "cisco-vk-system", *args],
        capture_output=True, text=True, timeout=60, check=False,
    )


class WorkloadIdentityChartTests(unittest.TestCase):
    def test_default_and_explicit_disabled_are_identical(self):
        default = render()
        disabled = render("--set", "workloadIdentity.enabled=false")
        self.assertEqual(default.returncode, 0, default.stderr)
        self.assertEqual(disabled.returncode, 0, disabled.stderr)
        self.assertEqual(default.stdout, disabled.stdout)

    def test_unsupported_enablement_and_unknown_keys_rejected(self):
        for value in ("workloadIdentity.enabled=true",
                      "workloadIdentity.enabled=unsupported",
                      "workloadIdentity.issuer=https://untrusted.invalid",
                      "workloadIdentity.enabld=true"):
            with self.subTest(value=value):
                result = render("--set", value)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("workloadIdentity", result.stderr)
                self.assertEqual(result.stdout.strip(), "")

    def test_schema_bypass_does_not_enable_issuance(self):
        result = render("--skip-schema-validation", "--set", "workloadIdentity.enabled=true")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("protected SPIFFE enrollment and lifecycle are not implemented", result.stderr)
        self.assertEqual(result.stdout.strip(), "")


if __name__ == "__main__":
    unittest.main()
