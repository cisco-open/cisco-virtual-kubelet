# Copyright 2026 Cisco Systems Inc.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Check the downloads shared by MkDocs, the landing page and the README."""
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[2]
DOCS = ROOT / "docs"
EXAMPLES = DOCS / "examples"
MANIFESTS = EXAMPLES / "manifests"


class ExampleManifests(unittest.TestCase):
    def test_downloads_match_walkthroughs(self):
        # Keep the actual YAML visible in source browsers as well as MkDocs.
        pages = [*EXAMPLES.glob("*.md"), DOCS / "configuration-ap.md",
                 DOCS / "image-distribution.md", DOCS / "topology-scheduling.md"]
        shown = set()
        for page in pages:
            for filename, code in re.findall(
                r"\[Download ([\w-]+\.yaml)\]\([^)]+\)\n\n```yaml\n(.*?)```",
                page.read_text(), re.DOTALL,
            ):
                with self.subTest(page=page.name, file=filename):
                    self.assertEqual(code, (MANIFESTS / filename).read_text())
                    shown.add(filename)
        self.assertEqual(shown, {path.name for path in MANIFESTS.glob("*.yaml")})

    def test_shared_configuration_examples(self):
        for family in ("interface_loopback", "ntp", "vlan"):
            with self.subTest(family=family):
                body = (MANIFESTS / (family.replace("_", "-") + ".yaml")).read_text()
                page = DOCS / "reference" / "families" / (family + ".md")
                self.assertIn(body, page.read_text())
                if family == "interface_loopback":
                    self.assertIn(body, (ROOT / "README.md").read_text())

    def test_banner_uses_the_resolved_source_contract(self):
        banner = ROOT / "examples/configs/sdwan/banner-config.yaml"
        self.assertIn(banner.read_text().strip(), (DOCS / "controllers/sdwan.md").read_text())
