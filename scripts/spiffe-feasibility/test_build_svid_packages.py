#!/usr/bin/env python3
"""Offline artifact and path checks; no Docker, bootstrap or device access."""
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest

import build_svid_packages as builder


class PackageTests(unittest.TestCase):
    def test_exact_private_paths_without_hcl_injection(self):
        for value in ("/", "relative", "/data/../secret", "/data/./secret", "/data//secret", '/data/"secret', "/data/secret\n", "/data\\secret"):
            with self.subTest(value=value), self.assertRaises(ValueError):
                builder.safe_path(value)
        self.assertEqual(str(builder.safe_path("/data/appdata/join.token")), "/data/appdata/join.token")

    def test_archive_has_guarded_entrypoint_and_only_supplied_public_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            files = [("agent-launcher", b"public-launcher", 0o755), ("spire-agent", b"public-agent", 0o755),
                     ("probe", b"public-client", 0o755), ("config/agent.conf", b"public-config", 0o644),
                     ("config/bundle.pem", b"public-bundle", 0o644)]
            result = builder.build_package(root, "abcdef12", "a", files, "/data/appdata/join.token")
            with tarfile.open(root / result["filename"]) as package:
                manifest = json.load(package.extractfile("manifest.json"))[0]
                config = json.load(package.extractfile(manifest["Config"]))
                self.assertEqual(config["config"]["Entrypoint"], ["/agent-launcher"])
                self.assertEqual(config["config"]["Cmd"], ["--bootstrap-file", "/data/appdata/join.token"])
                with tarfile.open(fileobj=io.BytesIO(package.extractfile(manifest["Layers"][0]).read())) as layer:
                    self.assertEqual(layer.getnames(), [name for name, _, _ in files] + ["svid-fetch", "agent-status"])
                    self.assertFalse(any("join.token" in name for name in layer.getnames()))
                    self.assertEqual(layer.getmember("agent-launcher").mode, 0o755)
                    for alias in ("svid-fetch", "agent-status"):
                        member = layer.getmember(alias)
                        self.assertTrue(member.islnk())
                        self.assertEqual(member.linkname, "probe")
                        self.assertEqual(member.size, 0)
            self.assertEqual(result["sha256"], builder.digest((root / result["filename"]).read_bytes()))


if __name__ == "__main__":
    unittest.main()
