# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Archive-only checks; no compiler, Docker or device access."""

import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest

from build_device_packages import digest, json_bytes, package


class PackageFixtureTests(unittest.TestCase):
    def test_each_public_fixture_has_own_and_sibling_challenges(self):
        run = '012345abcdef'
        challenges = {'a': 'a' * 32, 'b': 'b' * 32}
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory)
            for role, sibling in (('a', 'b'), ('b', 'a')):
                metadata = package(b'fixed-test-binary', output, run, role,
                                   challenges[role], challenges[sibling], 'cvk-spiffe-probe-' + run)
                expected = {'run_id': run, 'own_challenge': challenges[role], 'sibling_challenge': challenges[sibling]}
                with tarfile.open(output / metadata['filename']) as archive:
                    manifest = json.load(archive.extractfile('manifest.json'))[0]
                    config = json.load(archive.extractfile(manifest['Config']))
                    self.assertEqual(config['config']['Entrypoint'], ['/probe'])
                    self.assertEqual(config['config']['Cmd'][0], 'idle')
                    with tarfile.open(fileobj=io.BytesIO(archive.extractfile(manifest['Layers'][0]).read())) as layer:
                        self.assertEqual(set(layer.getnames()), {'probe', 'probe-fixture.json'})
                        member = layer.getmember('probe-fixture.json')
                        self.assertTrue(member.isfile())
                        self.assertEqual((member.uid, member.gid, member.mode), (0, 0, 0o644))
                        self.assertEqual(json.load(layer.extractfile(member)), expected)
                        self.assertEqual(layer.extractfile('probe').read(), b'fixed-test-binary')
                self.assertEqual(metadata['inspection_config'], {'path': '/probe-fixture.json', 'sha256': digest(json_bytes(expected))})


if __name__ == '__main__':
    unittest.main()
