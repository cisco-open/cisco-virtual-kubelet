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

from __future__ import annotations

import hashlib
import json
import os
import pathlib
import re
import shutil
import sys
import subprocess
import tempfile
import unittest

from generate_mkdocs_licenses import (
    LicenseBundleError,
    verify_mermaid_runtime_notice,
)
from render_github_release_notes import ReleaseNotesError, render_release_notes
import wait_for_release_ci as release_ci
from test_wait_for_release_ci import (
    COMMIT as CI_COMMIT, CUTOFF as CI_CUTOFF, REPOSITORY as CI_REPOSITORY,
    make_run as make_ci_run,
)


ROOT = pathlib.Path(__file__).resolve().parents[2]


class ReleaseContractTests(unittest.TestCase):
    def test_chart_license_is_exact_project_license(self) -> None:
        self.assertEqual(
            (ROOT / "LICENSE").read_bytes(),
            (ROOT / "charts/cisco-virtual-kubelet/LICENSE").read_bytes(),
        )

    def test_docker_context_excludes_local_build_and_secret_material(self) -> None:
        dockerignore = (ROOT / ".dockerignore").read_text(encoding="utf-8")
        for pattern in (
            ".git",
            ".env.*",
            "**/*.key",
            "**/*.pem",
            "bin/",
            "build/",
            "dist/",
            "site/",
            "docs/website/.next/",
            "docs/website/node_modules/",
            "docs/website/out/",
        ):
            self.assertIn(pattern, dockerignore.splitlines())

    def test_release_toolchain_and_provenance_are_pinned(self) -> None:
        dockerfile = (ROOT / "Dockerfile").read_text(encoding="utf-8")
        lint_dockerfile = (ROOT / "Dockerfile.config-lint").read_text(encoding="utf-8")
        release = (ROOT / ".github/workflows/release.yml").read_text(encoding="utf-8")
        pinned_builder = (
            "golang:1.26.12-alpine@sha256:"
            "d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd"
        )
        self.assertIn(pinned_builder, dockerfile)
        self.assertIn(pinned_builder, lint_dockerfile)
        self.assertNotIn("apk add", dockerfile + lint_dockerfile)
        self.assertIn("main.Version=${VERSION}", dockerfile)
        self.assertIn("main.GitCommit=${GIT_COMMIT}", dockerfile)
        self.assertIn("main.BuildTime=${BUILD_TIME}", dockerfile)
        self.assertIn("github.com/google/go-licenses/v2@v2.0.1", dockerfile)
        self.assertIn("github.com/moby/spdystream/spdy/PATENTS", dockerfile)
        self.assertIn("go-version: '1.26.12'", release)
        lab_static = (ROOT / ".github/workflows/lab-ci-static.yaml").read_text()
        self.assertIn("go-version: '1.26.12'", lab_static)
        self.assertLess(
            lab_static.index("go-version: '1.26.12'"),
            lab_static.index("name: Test Lab CI scripts"),
        )
        self.assertIn("version: v3.21.4", release)
        self.assertEqual(release.count("version: v0.36.1"), 2)
        self.assertEqual(
            release.count(
                "image=moby/buildkit:v0.32.2@sha256:"
                "28a898719c18a33f4e8000685287fa36fd0dd9560c6440227d3a732d79bb41d8"
            ),
            2,
        )
        self.assertNotIn("moby/buildkit:buildx-stable-1", release)
        self.assertNotIn("buildkit-syft-scanner", release)
        self.assertNotIn("sbom: true", release)
        sbom_action_commit = "3ad7283483fc7af8ff2b4ea19663c2d5ca935e26"
        self.assertEqual(
            release.count(f"anchore/sbom-action@{sbom_action_commit} # v0.24.2"),
            1,
        )
        self.assertEqual(
            release.count(
                "anchore/sbom-action/download-syft@" f"{sbom_action_commit} # v0.24.2"
            ),
            1,
        )
        self.assertEqual(release.count("syft-version: v1.51.1"), 1)
        self.assertNotIn("e22c389904149dbc22b58101806040fa8d37a610", release)
        self.assertNotIn("syft-version: v1.50.0", release)
        self.assertEqual(release.count("cosign-release: v3.1.3"), 3)
        self.assertNotRegex(release, r"cosign-release: v(?:2\.|3\.1\.[0-2]$)")
        self.assertIn("Execute exact signed image and verify provenance", release)
        self.assertIn("Exactly one non-prerelease draft", release)
        self.assertIn("name: Require exact curated draft", release)
        preflight = release[
            release.index("  release-preflight:") : release.index(
                "\n  build-and-sign:"
            )
        ]
        self.assertIn("contents: write", preflight)
        self.assertEqual(release.count("contents: write"), 2)
        self.assertNotIn("actions/checkout", preflight)
        self.assertNotIn("--method", preflight)
        self.assertNotIn(" -f ", preflight)
        self.assertNotIn(" -F ", preflight)
        self.assertNotIn("--input", preflight)
        self.assertNotIn("curl ", preflight)
        self.assertNotIn("git push", preflight)
        self.assertNotIn("gh release", preflight)
        self.assertGreaterEqual(release.count(".target_commitish == $commit"), 3)
        self.assertNotIn("ubuntu-latest", release)
        self.assertNotIn("1.25", dockerfile + lint_dockerfile + release)
        for module in (
            "go.mod",
            "examples/ap-metrics/go.mod",
            "tools/terraform-provider-iosxeconfig/go.mod",
        ):
            with self.subTest(module=module):
                self.assertRegex((ROOT / module).read_text(), r"(?m)^go 1\.26\.12$")
        for workflow in ("smoke.yml", "release.yml", "krew-index.yml", "lab-ci-static.yaml"):
            with self.subTest(workflow=workflow):
                versions = re.findall(
                    r"go-version: ['\"]([^'\"]+)['\"]",
                    (ROOT / ".github/workflows" / workflow).read_text(),
                )
                self.assertTrue(versions)
                self.assertEqual(set(versions), {"1.26.12"})

    def test_main_ci_is_required_before_release_tagging(self) -> None:
        release = (ROOT / ".github/workflows/release.yml").read_text()
        preflight = release[release.index("  release-preflight:") : release.index("\n  build-and-sign:")]
        self.assertIn("actions: read", preflight)
        self.assertIn("name: Require main CI completed before tagging", preflight)
        runbook = (ROOT / "RELEASE.md").read_text()
        tag = runbook.index('git tag -s "$release_version"')
        wait = runbook.rfind("python3 .github/scripts/wait_for_release_ci.py", 0, tag)
        self.assertGreater(wait, 0)
        self.assertIn('--commit "$release_commit" --check', runbook[wait:tag])
        smoke = (ROOT / ".github/workflows/smoke.yml").read_text()
        self.assertIn("-p 'test_wait_for_release_ci.py'", smoke)

    def test_high_critical_image_scans_are_hard_gates(self) -> None:
        action = (
            "aquasecurity/trivy-action@"
            "ed142fd0673e97e23eac54620cfb913e5ce36c25 # v0.36.0"
        )
        smoke = (ROOT / ".github/workflows/smoke.yml").read_text(encoding="utf-8")
        release = (ROOT / ".github/workflows/release.yml").read_text(
            encoding="utf-8"
        )
        tiers = (ROOT / ".github/workflows/tiers.yml").read_text(encoding="utf-8")

        def workflow_step(workflow: str, name: str) -> str:
            start = workflow.index(f"      - name: {name}")
            end = workflow.find("\n      - name:", start + 1)
            return workflow[start:] if end == -1 else workflow[start:end]

        smoke_scans = {
            platform: workflow_step(
                smoke,
                f"Require zero fixed HIGH/CRITICAL image CVEs ({platform})",
            )
            for platform in ("linux/amd64", "linux/arm64")
        }
        release_scans = {
            platform: workflow_step(
                release,
                f"Scan image for HIGH/CRITICAL CVEs ({platform})",
            )
            for platform in ("linux/amd64", "linux/arm64")
        }

        for platform, scan in [*smoke_scans.items(), *release_scans.items()]:
            self.assertIn(action, scan)
            self.assertIn("version: v0.70.0", scan)
            self.assertIn("exit-code: '1'", scan)
            self.assertIn("severity: HIGH,CRITICAL", scan)
            self.assertIn("ignore-unfixed: true", scan)
            self.assertIn(f"TRIVY_PLATFORM: {platform}", scan)
            self.assertNotIn("continue-on-error", scan)
        self.assertEqual((smoke + release).count(action), 4)
        self.assertNotIn("vulnerability scan is advisory", release)
        self.assertIn("fixed HIGH/CRITICAL controller-image Trivy scan", tiers)
        self.assertLess(
            smoke.index("      - name: Build controller image (linux/arm64)"),
            smoke.index(
                "      - name: Require zero fixed HIGH/CRITICAL image CVEs (linux/amd64)"
            ),
        )
        self.assertLess(
            smoke.index(
                "      - name: Require zero fixed HIGH/CRITICAL image CVEs (linux/arm64)"
            ),
            smoke.index("      - name: Side-load image into kind"),
        )
        self.assertLess(
            release.index("      - name: Build and push image"),
            release.index(
                "      - name: Scan image for HIGH/CRITICAL CVEs (linux/amd64)"
            ),
        )
        for platform in ("linux/amd64", "linux/arm64"):
            upload = workflow_step(
                release,
                f"Upload Trivy SARIF to code-scanning ({platform})",
            )
            self.assertIn("continue-on-error: true", upload)
            self.assertIn(f"trivy-{platform.replace('/', '-')}.sarif", upload)
            self.assertIn(f"category: trivy-release-{platform.replace('/', '-')}", upload)
        self.assertNotIn("type=semver,pattern={{major}}.{{minor}}", release)
        self.assertIn("flavor: latest=false", release)
        metadata = release[
            release.index("      - name: Derive image metadata") : release.index(
                "\n      - name: Derive reproducible image build metadata"
            )
        ]
        self.assertEqual(metadata.count("latest"), 1)
        self.assertIn("flavor: latest=false", metadata)
        self.assertNotIn("type=raw,value=latest", metadata)
        promotion_start = release.index("  promote-image-aliases:")
        promotion = release[promotion_start:]
        self.assertGreater(promotion_start, release.index("  stage-plugin-release:"))
        self.assertIn("needs: [build-and-sign, stage-plugin-release]", promotion)
        self.assertIn("group: release-image-aliases", promotion)
        self.assertIn("cancel-in-progress: false", promotion)
        self.assertIn(
            "IMAGE_DIGEST: ${{ needs.build-and-sign.outputs.image-digest }}",
            promotion,
        )
        self.assertIn('for alias_tag in "$minor" latest; do', promotion)
        self.assertIn('if [[ "$existing_key" > "$candidate_key" ]]; then', promotion)
        self.assertIn("--format '{{json .Manifest}}'", promotion)
        self.assertIn("| jq -er .digest", promotion)
        self.assertIn("image-digest: ${{ steps.build.outputs.digest }}", release)
        self.assertEqual(
            (smoke + release).count('if [ -e "$dependency_licenses" ]; then'),
            2,
        )
        publish_chart_start = release.index("  publish-chart:")
        publish_chart_end = release.index("\n  stage-plugin-release:")
        publish_chart = release[publish_chart_start:publish_chart_end]
        self.assertIn("needs: build-and-sign", publish_chart)

    def test_github_release_notes_are_tag_pinned_without_changing_mkdocs(self) -> None:
        source_relative = pathlib.PurePosixPath("docs/releases/v2026.9.2.md")
        source = (ROOT / source_relative).read_text(encoding="utf-8")
        rendered = render_release_notes(
            source,
            source_relative=source_relative,
            tag="v2026.9.2",
            repository="cisco-open/cisco-virtual-kubelet",
        )
        pinned = (
            "https://github.com/cisco-open/cisco-virtual-kubelet/"
            "blob/v2026.9.2/docs/controller-extension-guide.md"
        )
        self.assertIn(f"[Network Controller Extension Guide]({pinned})", rendered)
        self.assertNotIn("](../", rendered)
        self.assertIn(
            "https://github.com/cisco-open/cisco-virtual-kubelet/releases",
            rendered,
        )
        self.assertIn("](../controller-extension-guide.md)", source)
        runbook = (ROOT / "RELEASE.md").read_text(encoding="utf-8")
        self.assertIn("render_github_release_notes.py", runbook)
        self.assertIn('--rawfile body "$release_notes"', runbook)
        self.assertIn("approved release-signing identity", runbook)
        with self.assertRaises(ReleaseNotesError):
            render_release_notes(
                "[escape](../../../outside.md)",
                source_relative=source_relative,
                tag="v2026.9.2",
                repository="cisco-open/cisco-virtual-kubelet",
            )

    def test_release_preparation_metadata_and_upgrade_scope(self) -> None:
        chart = (ROOT / "charts/cisco-virtual-kubelet/Chart.yaml").read_text()
        runbook = (ROOT / "RELEASE.md").read_text()
        self.assertRegex(chart, r"(?m)^version: 0\.1\.0$")
        candidate = re.search(r'(?m)^appVersion: "(v[0-9.]+)"$', chart)
        self.assertIsNotNone(candidate)
        tag = candidate.group(1)
        version = tag[1:]
        baseline = "v2026.12.0"
        self.assertIn(f"release_version={tag}", runbook)
        self.assertIn(f"{baseline}..HEAD", runbook)
        self.assertIn(f"--version {version} --untar", runbook)
        major_minor, patch = version.rsplit(".", 1)
        self.assertIn(f"v{major_minor}.{int(patch) + 1}", runbook)
        for action in (r"apply", r"wait --for=condition=Established"):
            self.assertRegex(runbook, rf"kubectl {action}[^\n]*\\\n\s+-f cisco-virtual-kubelet/crds/")
        for name in ("README.md", "docs/getting-started.md", "docs/installation-maintenance.md"):
            guide = (ROOT / name).read_text()
            with self.subTest(guide=name):
                self.assertEqual(set(re.findall(r"--version ([0-9]+\.[0-9]+\.[0-9]+)", guide)), {version})
                self.assertIn(baseline[1:], guide)
                self.assertNotIn("until December", guide)
        relative = pathlib.PurePosixPath(f"docs/releases/{tag}.md")
        source = (ROOT / relative).read_text()
        readiness = (ROOT / f"docs/releases/{tag}-readiness.md").read_text()
        for suffix, text in (("", source), ("-readiness", readiness)):
            self.assertIn(f"docs/releases/{tag}{suffix}.md", runbook)
            self.assertIn(f"releases/{tag}{suffix}.md", (ROOT / "mkdocs.yml").read_text())
            self.assertIn(tag, text)
            self.assertIn(baseline, text)
        self.assertIn(f"]({tag}-readiness.md)", source)
        self.assertIn(f"]({tag}.md)", readiness)
        rendered = render_release_notes(
            source, source_relative=relative, tag=tag, repository="cisco-open/cisco-virtual-kubelet",
        )
        self.assertNotIn("](../", rendered)
        for link in ("topology-awareness", "installation-maintenance", "worker-endpoint-access"):
            self.assertIn(f"blob/{tag}/docs/{link}.md", rendered)
        self.assertIn("](../topology-awareness.md)", source)

    def test_upgrade_rehearsal_uses_scanned_image_and_published_baseline(self) -> None:
        smoke = (ROOT / ".github/workflows/smoke.yml").read_text()
        script = "charts/cisco-virtual-kubelet/tests/january-upgrade-kind-test.sh"
        self.assertIn(f"run: {script}", smoke)
        self.assertIn("CVK_TEST_IMAGE: cisco-vk:smoke", smoke)
        self.assertLess(smoke.index("Verify controller image provenance"), smoke.index(f"run: {script}"))
        self.assertIn("promtool test rules app-convergence.test.yaml", smoke)
        rehearsal = (ROOT / script).read_text()
        self.assertIn('export KUBECONFIG="$tmp/kubeconfig"', rehearsal)
        self.assertIn("ghcr.io/cisco-open/cisco-virtual-kubelet:v2026.12.0", rehearsal)
        self.assertIn("--version 2026.12.0", rehearsal)
        self.assertIn('continuity "$baseline"', rehearsal)

    def test_january_year_boundary(self) -> None:
        def render(tag):
            return render_release_notes(
                "[guide](../status.md)", source_relative=pathlib.PurePosixPath(f"docs/releases/{tag}.md"),
                tag=tag, repository="cisco-open/cisco-virtual-kubelet",
            )
        for tag in ("v2026.12.0", "v2027.1.0", "v2027.1.1"):
            self.assertIn(f"/blob/{tag}/docs/status.md", render(tag))
        for tag in ("v2027.01.0", "v2027.0.0", "v2026.13.0"):
            with self.assertRaises(ReleaseNotesError):
                render(tag)

    def test_rejected_november_candidate_is_preserved_not_reused(self) -> None:
        notes = (ROOT / "docs/releases/v2026.11.0.md").read_text()
        readiness = (ROOT / "docs/releases/v2026.11.0-readiness.md").read_text()
        current = (ROOT / "docs/releases/v2026.11.1.md").read_text()
        runbook = (ROOT / "RELEASE.md").read_text()
        for history in (notes, readiness):
            self.assertIn("Rejected and unpublished", history)
            self.assertIn("immutable", history)
            self.assertIn("MPL-labelled embedded SD-WAN JSON", history)
            self.assertIn("v2026.10.0", history)
            self.assertIn("](v2026.11.1.md)", history)
        self.assertIn("Prepared **29 October 2026** for **v2026.11.0**", readiness)
        self.assertIn("Target release date: 1 November 2026", notes)
        self.assertIn("Proposed corrected November candidate", current)
        self.assertIn("Until it is public", current)
        self.assertIn("/licenses/embedded-source/", current)
        self.assertIn("byte-for-byte", runbook)
        self.assertIn("Never publish its draft", runbook)
        self.assertIn("089c5c4a2f13e09c2b1ef462da230841184a30f5", runbook)

    def test_historical_october_release_notes_remain_tag_pinned(self) -> None:
        relative = pathlib.PurePosixPath("docs/releases/v2026.10.0.md")
        source = (ROOT / relative).read_text()
        rendered = render_release_notes(
            source,
            source_relative=relative,
            tag="v2026.10.0",
            repository="cisco-open/cisco-virtual-kubelet",
        )
        self.assertNotIn("](../", rendered)
        self.assertIn("blob/v2026.10.0/docs/topology-awareness.md", rendered)
        self.assertIn("unpublished release candidate", rendered)

    def test_landing_foundations_link_to_task_guides_and_feature_status(self) -> None:
        # Landing pages introduce the foundations; detailed prerequisites and
        # qualification limits belong in reachable task and reference pages.
        features = (ROOT / "docs/website/src/components/Features.tsx").read_text()
        destinations = set(re.findall(
            r'(?:href:\s*|href=)["\'](/cisco-virtual-kubelet/docs/[^"\']+)["\']',
            features,
        ))
        for route in ("getting-started", "netascode-config", "operator-guide", "status"):
            with self.subTest(route=route):
                self.assertIn(f"/cisco-virtual-kubelet/docs/{route}/", destinations)
                self.assertTrue((ROOT / "docs" / f"{route}.md").is_file())

        home = (ROOT / "docs/index.md").read_text()
        home_links = {link.split("#", 1)[0] for link in re.findall(r"\]\(([^)\s]+)\)", home)}
        for path in (
            "getting-started.md", "concepts.md", "guides.md", "operator-guide.md",
            "security.md", "status.md", "reference/index.md",
        ):
            with self.subTest(path=path):
                self.assertIn(path, home_links)
                self.assertTrue((ROOT / "docs" / path).is_file())

    def test_navigation_exposes_task_guides_and_release_records(self) -> None:
        navigation = (ROOT / "mkdocs.yml").read_text().split("nav:\n", 1)[1].split("\ntheme:", 1)[0]
        routes = set(re.findall(
            r":\s*['\"]?([\w/.-]+\.md)['\"]?\s*$", navigation, re.MULTILINE,
        ))
        required = {
            "index.md", "guides.md", "operator-guide.md", "reference/index.md",
            "status.md", "configuration-ap.md", "releases/2026-12-ap-readiness.md",
            "releases/index.md", "releases/v2026.12.0.md",
            "releases/v2026.12.0-readiness.md", "releases/v2026.11.1.md",
            "releases/v2026.11.1-readiness.md", "releases/v2026.11.0.md",
            "releases/v2026.11.0-readiness.md", "releases/v2026.10.0.md",
            "installation-maintenance.md", "device-diagnostics.md", "device-actions.md",
            "nxos-recovery.md", "security.md", "security-credentials.md",
            "security-tls.md", "security-authorization.md", "topology-awareness.md",
            "topology-enable.md", "topology-scheduling.md", "topology-campaigns.md",
            "topology-drain.md", "topology-troubleshooting.md", "topology-recovery.md",
            "topology-reference.md",
        }
        self.assertFalse(required - routes, f"Missing navigation routes: {required - routes}")
        for path in routes:
            with self.subTest(path=path):
                self.assertTrue((ROOT / "docs" / path).is_file())

    def test_detailed_guides_retain_maturity_and_authorization_boundaries(self) -> None:
        status = (ROOT / "docs/status.md").read_text()
        for maturity in ("Stable", "Beta", "Alpha", "Development preview", "Experimental"):
            self.assertIn(maturity, status)
        self.assertRegex(status, r"Managed topology[^\n]*Kubernetes 1\.35\+")
        self.assertRegex(
            status,
            r"PDB-aware drain[^\n]*Disabled by default[^\n]*No zero-downtime or continuity guarantee",
        )

        topology = (ROOT / "docs/topology-awareness.md").read_text()
        for guide in ("enable", "scheduling", "campaigns", "drain", "recovery", "reference"):
            self.assertIn(f"](topology-{guide}.md)", topology)
        enable = " ".join((ROOT / "docs/topology-enable.md").read_text().split())
        self.assertIn("Kubernetes 1.35 or newer", enable)
        self.assertIn("NodeRestriction", enable)
        self.assertIn("failurePolicy: Fail", enable)
        self.assertIn("validationActions: [Deny]", enable)

        drain = " ".join((ROOT / "docs/topology-drain.md").read_text().split())
        self.assertIn("disabled at both administrator and campaign layers", drain)
        self.assertIn("BlockIfRunning", drain)
        self.assertIn("not general-purpose", drain)
        self.assertIn("continuity guarantee", drain)
        self.assertIn("](topology-campaigns.md)", drain)

        authorization = (ROOT / "docs/security-authorization.md").read_text()
        for boundary in ("RBAC", "ServiceAccount", "cluster-wide Secret reads"):
            self.assertIn(boundary, authorization)
        security = (ROOT / "docs/security.md").read_text()
        self.assertIn("](security-authorization.md)", security)

    def test_workflow_runtimes_are_current_and_do_not_use_mutable_binfmt(
        self,
    ) -> None:
        workflows = {
            path.name: path.read_text(encoding="utf-8")
            for path in sorted((ROOT / ".github/workflows").glob("*.y*ml"))
        }
        python_pin_counts = {
            name: len(re.findall(r"python-version:\s*['\"]3\.13\.15['\"]", text))
            for name, text in workflows.items()
            if "python-version:" in text
        }
        self.assertEqual(
            python_pin_counts,
            {
                "develop.yml": 1,
                "docs-smoke.yml": 1,
                "krew-index.yml": 1,
                "recover-v2026.8.1-release-assets.yml": 1,
                "release.yml": 4,
                "smoke.yml": 1,
            },
        )
        combined = "\n".join(workflows.values())
        self.assertNotIn("ubuntu-latest", combined)
        self.assertNotIn("3.13.14", combined)
        self.assertNotIn("docker/setup-qemu-action", combined)
        self.assertNotIn("tonistiigi/binfmt", combined)
        self.assertNotIn("binfmt:latest", combined)
        self.assertNotIn("golang/govulncheck-action", combined)
        self.assertNotIn("govulncheck@latest", combined)
        self.assertEqual(
            combined.count("go run golang.org/x/vuln/cmd/govulncheck@v1.7.0 ./..."),
            3,
        )
        self.assertIn(
            '"$RUNNER_TEMP/krew-release-bot/krew-release-bot" action',
            workflows["krew-index.yml"],
        )
        self.assertNotIn("count=$(ls config/crd/*.yaml", workflows["smoke.yml"])
        self.assertNotIn("for i in $(seq", workflows["smoke.yml"])
        self.assertIn(
            "for ((attempt = 1; attempt <= 30; attempt++))", workflows["smoke.yml"]
        )
        self.assertIn(
            "for ((attempt = 1; attempt <= 60; attempt++))", workflows["smoke.yml"]
        )

    def test_go_redistribution_files_match_go_1_26_7(self) -> None:
        expected = {
            "LICENSE": "911f8f5782931320f5b8d1160a76365b83aea6447ee6c04fa6d5591467db9dad",
            "PATENTS": "96f408bfae65bf137fc2525d3ecb030271c50c1e90799f87abf8846d8dd505cc",
        }
        for name, digest in expected.items():
            content = (ROOT / "third_party/go" / name).read_bytes()
            self.assertEqual(hashlib.sha256(content).hexdigest(), digest)

    def test_installer_is_syntactically_valid_and_current(self) -> None:
        installer = ROOT / "scripts/install.sh"
        subprocess.run(["bash", "-n", str(installer)], check=True)
        help_result = subprocess.run(
            ["bash", str(installer), "--help"],
            check=True,
            capture_output=True,
            text=True,
        )
        text = installer.read_text(encoding="utf-8")
        self.assertIn('PINNED_GO_VERSION="1.26.12"', text)
        for required in (
            "625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f",
            "f9d17b1a3568a74cf5ff519f43de64dd6b90460fb0fc875324b3df8aba991428",
            "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91",
            "6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb",
            "go1.26.12+ or go1.27.5+",
        ):
            self.assertIn(required, text)
        self.assertNotIn("1.25", text)
        self.assertIn("Usage: bash", help_result.stdout)
        bad_option = subprocess.run(
            ["bash", str(installer), "--definitely-not-an-option"],
            check=False,
            capture_output=True,
            text=True,
        )
        self.assertEqual(bad_option.returncode, 2)
        self.assertIn("Unknown option", bad_option.stderr)

        with tempfile.TemporaryDirectory() as temp_dir:
            fake_go = pathlib.Path(temp_dir) / "go"
            fake_go.write_text(
                "#!/bin/sh\n"
                'if [ "$1 $2" = "env GOVERSION" ]; then\n'
                "  printf 'go1.26.12\\n'\n"
                "  exit 0\n"
                "fi\n"
                "exit 64\n",
                encoding="utf-8",
            )
            fake_go.chmod(0o755)
            env = os.environ.copy()
            env.pop("GO_VERSION", None)
            env["PATH"] = f"{temp_dir}{os.pathsep}{env['PATH']}"
            explicit_override = subprocess.run(
                ["bash", str(installer), "--go-version", "1.27.5"],
                cwd=ROOT,
                env=env,
                check=False,
                capture_output=True,
                text=True,
            )
        self.assertEqual(explicit_override.returncode, 1)
        self.assertIn(
            "exact Go 1.27.5 was requested",
            explicit_override.stdout,
        )

        # An exact override must reach install_go even when PATH already has a
        # different Go version that is independently supported. Exercise the
        # real dependency-selection and missing-dependency blocks with only
        # the privileged/download functions stubbed.
        supported_function = re.search(
            r"^go_version_is_supported\(\) \{.*?^\}",
            text,
            re.MULTILINE | re.DOTALL,
        )
        selection_function = re.search(
            r"^go_version_satisfies_request\(\) \{.*?^\}",
            text,
            re.MULTILINE | re.DOTALL,
        )
        self.assertIsNotNone(supported_function)
        self.assertIsNotNone(selection_function)
        go_check = text.split(
            "# Check for a patched, module-compatible Go toolchain.", 1
        )[1].split("# Check for kubectl (optional)", 1)[0]
        missing_handler = text.split("# Handle missing dependencies", 1)[1].split(
            "# Verify the selected Go remains compatible", 1
        )[0]
        with tempfile.TemporaryDirectory() as temp_dir:
            fake_go = pathlib.Path(temp_dir) / "go"
            fake_go.write_text(
                "#!/bin/sh\n"
                'if [ "$1 $2" = "env GOVERSION" ]; then\n'
                "  printf 'go1.26.12\\n'\n"
                "  exit 0\n"
                "fi\n"
                "exit 64\n",
                encoding="utf-8",
            )
            fake_go.chmod(0o755)
            env = os.environ.copy()
            env["PATH"] = f"{temp_dir}{os.pathsep}{env['PATH']}"
            forced_install = subprocess.run(
                [
                    "bash",
                    "-c",
                    "set -euo pipefail\n"
                    + supported_function.group(0)
                    + "\n"
                    + selection_function.group(0)
                    + "\n"
                    + "GO_VERSION=1.27.5\n"
                    + "GO_VERSION_EXPLICIT=true\n"
                    + "MISSING_DEPS=false\n"
                    + "NEED_GO=false\n"
                    + "RED= GREEN= YELLOW= BLUE= NC=\n"
                    + go_check
                    + "\n"
                    + 'test "$NEED_GO" = true\n'
                    + 'test "$MISSING_DEPS" = true\n'
                    + "install_build_deps() { :; }\n"
                    + 'install_go() { INSTALLED_GO_VERSION="$GO_VERSION"; }\n'
                    + "INSTALL_DEPS=true\n"
                    + 'INSTALLED_GO_VERSION=""\n'
                    + missing_handler
                    + "\n"
                    + 'test "$INSTALLED_GO_VERSION" = "1.27.5"\n'
                    + 'printf "installed=%s\\n" "$INSTALLED_GO_VERSION"\n',
                ],
                cwd=ROOT,
                env=env,
                check=True,
                capture_output=True,
                text=True,
            )
        self.assertIn("installed=1.27.5", forced_install.stdout)
        # The privileged toolchain must always be replaced from the freshly
        # verified archive; an executable left by an earlier user is not a
        # trust signal. Keep the exact-target, root ownership, and no-group/
        # other-write contract visible in this non-privileged unit test.
        for ownership_contract in (
            'toolchain_base="/usr/local/lib/cisco-vk"',
            'harden_staged_toolchain "$staged_root"',
            'sudo chmod 0755 "$root"',
            'sudo rm -rf -- "$toolchain_root"',
            "stat -c '%u:%g'",
            "-perm /022",
        ):
            self.assertIn(ownership_contract, text)
        self.assertNotIn('test -x "$toolchain_root/bin/go" ||', text)

        hardener = re.search(
            r"^harden_staged_toolchain\(\) \{.*?^\}",
            text,
            re.MULTILINE | re.DOTALL,
        )
        self.assertIsNotNone(hardener)
        with tempfile.TemporaryDirectory() as temp_dir:
            staged = pathlib.Path(temp_dir) / "staged"
            binary = staged / "bin" / "go"
            binary.parent.mkdir(parents=True)
            binary.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            staged.chmod(0o700)  # sudo mktemp's starting mode
            binary.chmod(0o777)
            subprocess.run(
                [
                    "bash",
                    "-c",
                    hardener.group(0)
                    + '\nsudo() { if [[ "$1" = chown ]]; then return 0; fi; "$@"; }\n'
                    + 'harden_staged_toolchain "$1"\n'
                    + 'test -x "$1/bin/go"',
                    "installer-hardener-test",
                    str(staged),
                ],
                check=True,
            )
            self.assertEqual(staged.stat().st_mode & 0o777, 0o755)
            for item in (staged, binary.parent, binary):
                self.assertEqual(item.stat().st_mode & 0o022, 0)
        for obsolete in (
            "1.21.13",
            "docs/INSTALL.md",
            "cmd/virtual-kubelet",
            "examples/systemd",
        ):
            self.assertNotIn(obsolete, text)

        function = re.search(
            r"^go_version_is_supported\(\) \{.*?^\}", text, re.MULTILINE | re.DOTALL
        )
        self.assertIsNotNone(function)
        supported_versions = ("go1.26.12", "go1.26.99", "go1.27.5", "go1.27.9")
        unsupported_versions = (
            "go1.25.14", "go1.26.8", "go1.26.10", "go1.26.11",
            "go1.27.1", "go1.27.3", "go1.27.4",
            "go1.28.0", "devel",
        )
        for version in supported_versions + unsupported_versions:
            with self.subTest(version=version):
                result = subprocess.run(
                    [
                        "bash", "-c",
                        function.group(0) + '\ngo_version_is_supported "$1"',
                        "installer-version-check", version,
                    ],
                    check=False,
                )
                self.assertEqual(result.returncode, 0 if version in supported_versions else 1)

    def test_makefile_respects_the_callers_go_binary(self) -> None:
        makefile = (ROOT / "Makefile").read_text(encoding="utf-8")
        self.assertIn("GO_BIN?=go", makefile)
        for obsolete in ("SNAP_GO_PATH", "GO_SNAP_DETECTED", "export GOROOT"):
            self.assertNotIn(obsolete, makefile)

        with tempfile.TemporaryDirectory() as temp_dir:
            fake_go = pathlib.Path(temp_dir) / "go"
            fake_go.write_text(
                "#!/bin/sh\nprintf 'go version go9.9.9 linux/amd64\\n'\n",
                encoding="utf-8",
            )
            fake_go.chmod(0o755)
            env = os.environ.copy()
            env.pop("GO_BIN", None)
            env["PATH"] = f"{temp_dir}{os.pathsep}{env['PATH']}"
            result = subprocess.run(
                ["make", "--no-print-directory", "version"],
                cwd=ROOT,
                env=env,
                check=True,
                capture_output=True,
                text=True,
            )
        self.assertIn("Go Version: go9.9.9", result.stdout)
        self.assertIn("Go Binary: go", result.stdout)

    def test_mermaid_runtime_notice_fields_are_fail_closed(self) -> None:
        license_text = (
            "Copyright (c) Example Authors\n\n"
            "Permission is hereby granted to use this test fixture."
        )
        inventory = [
            {
                "name": "example-runtime",
                "version": "1.2.3",
                "license": "MIT",
                "integrity": "sha512-fixture",
                "licenseFiles": [
                    {
                        "path": "package/LICENSE",
                        "sha256": hashlib.sha256(
                            license_text.encode("utf-8")
                        ).hexdigest(),
                    }
                ],
            }
        ]
        divider = "=" * 80
        notice = "\n".join(
            [
                "MkDocs vendored browser-runtime licenses",
                "",
                "Regression fixture.",
                "",
                divider,
                "Package: example-runtime 1.2.3",
                "License: MIT",
                "npm integrity: sha512-fixture",
                "",
                "--- package/LICENSE ---",
                "",
                license_text,
            ]
        )
        self.assertEqual(
            verify_mermaid_runtime_notice(notice, inventory),
            {("example-runtime", "1.2.3")},
        )

        mutated_notices = {
            "license label": (
                notice.replace("License: MIT", "License: Apache-2.0"),
                "license label differs",
            ),
            "npm integrity": (
                notice.replace("sha512-fixture", "sha512-changed"),
                "integrity differs",
            ),
            "license-file path": (
                notice.replace("package/LICENSE", "package/NOTICE"),
                "license-file paths differ",
            ),
            "license text": (
                notice.replace("Permission is hereby", "Permission was formerly"),
                "license text differs",
            ),
            "unparsed prefix": (
                notice.replace(
                    "--- package/LICENSE ---",
                    "unrecognized content\n\n--- package/LICENSE ---",
                ),
                "license-file layout",
            ),
        }
        for field, (mutated, error) in mutated_notices.items():
            with self.subTest(field=field):
                with self.assertRaisesRegex(LicenseBundleError, error):
                    verify_mermaid_runtime_notice(mutated, inventory)

        bad_hash_inventory = json.loads(json.dumps(inventory))
        bad_hash_inventory[0]["licenseFiles"][0]["sha256"] = "0" * 64
        with self.assertRaisesRegex(LicenseBundleError, "license text differs"):
            verify_mermaid_runtime_notice(notice, bad_hash_inventory)

    def test_documentation_closures_are_locked_licensed_and_premerge_gated(
        self,
    ) -> None:
        lock = (ROOT / "requirements.txt").read_text(encoding="utf-8")
        self.assertIn("mkdocs-material==9.7.7", lock)
        self.assertIn("--hash=sha256:", lock)
        self.assertIn("mkdocs-material==9.7.7", (ROOT / "requirements.in").read_text())

        locked = {
            (re.sub(r"[-_.]+", "-", name).lower(), version)
            for name, version in re.findall(
                r"^([A-Za-z0-9][A-Za-z0-9._-]*)==([^\s\\]+)",
                lock,
                re.MULTILINE,
            )
        }
        bundle = (ROOT / "docs/MKDOCS_THIRD_PARTY_LICENSES.txt").read_text(
            encoding="utf-8"
        )
        python_bundle = bundle.split("MkDocs browser-runtime dependency licenses", 1)[0]
        bundled = {
            (re.sub(r"[-_.]+", "-", name).lower(), version)
            for name, version in re.findall(
                r"^Package: (.+) ([^ ]+)$", python_bundle, re.MULTILINE
            )
        }
        self.assertEqual(bundled, locked)
        for required_notice in (
            "Font Awesome Free License",
            "Pictogrammers Free License",
            "CC0 1.0 Universal",
            "clipboard 2.0.11",
            "good-listener 1.2.2",
            "rxjs 7.8.2",
            "tslib 2.7.0",
        ):
            self.assertIn(required_notice, bundle)

        smoke = (ROOT / ".github/workflows/smoke.yml").read_text(encoding="utf-8")
        docs_smoke = (ROOT / ".github/workflows/docs-smoke.yml").read_text(encoding="utf-8")
        deploy = (ROOT / ".github/workflows/develop.yml").read_text(encoding="utf-8")
        for workflow in (docs_smoke, deploy):
            self.assertIn("--require-hashes -r requirements.txt", workflow)
            self.assertIn("--strict --disable-pip --require-hashes -r requirements.txt", workflow)
            self.assertIn("pip-audit==2.10.1", workflow)
            self.assertIn('python -m venv "$RUNNER_TEMP/cvk-docs-audit"', workflow)
            self.assertIn("generate_mkdocs_licenses.py --check", workflow)
            self.assertIn("--check --site site", workflow)
            self.assertIn("mkdocs build --strict", workflow)
            self.assertIn("npm audit --audit-level=high", workflow)
            self.assertIn("npm run lint", workflow)

        website_bundle = (
            ROOT / "docs/website/public/THIRD_PARTY_LICENSES.txt"
        ).read_text(encoding="utf-8")
        website_generator = (
            ROOT / "docs/website/scripts/generate-third-party-licenses.mjs"
        ).read_text(encoding="utf-8")
        website_package = (ROOT / "docs/website/package.json").read_text(
            encoding="utf-8"
        )
        website_manifest = json.loads(website_package)
        self.assertIn("tailwindcss@4.1.18", website_bundle)
        self.assertIn("Copyright (c) Tailwind Labs, Inc.", website_bundle)
        self.assertIn(
            "fa2d5ae43ae561061b7ce348b89636dbdc6cd71ab5992d4e1cdd046d0b4f28f9",
            website_generator,
        )
        self.assertIn("tailwindPreflightMarker", website_generator)
        self.assertIn("next build && npm run licenses:check-build", website_package)
        core_js_entry = website_generator.split('name: "core-js"', 1)[1].split(
            "  },", 1
        )[0]
        self.assertEqual(core_js_entry.count('license: "MIT"'), 1)

        for package, version in (
            ("mermaid", "12.2.0"),
            ("resize-observer-polyfill", "1.5.1"),
        ):
            self.assertEqual(website_manifest["devDependencies"][package], version)
            self.assertNotIn(package, website_manifest["dependencies"])

        runtime_manifest_path = (
            ROOT / "third_party/mkdocs-material/9.7.7/RUNTIME_ASSETS.json"
        )
        runtime_manifest = json.loads(runtime_manifest_path.read_text())
        runtime_audit = runtime_manifest["mermaidBundleAudit"]
        for path_key, hash_key in (
            ("inventory", "inventorySha256"),
            ("licenses", "licensesSha256"),
        ):
            audited_path = ROOT / runtime_audit[path_key]
            self.assertEqual(
                hashlib.sha256(audited_path.read_bytes()).hexdigest(),
                runtime_audit[hash_key],
            )
        inventory = json.loads((ROOT / runtime_audit["inventory"]).read_text())
        exact_runtime = {
            (package["name"], package["version"]) for package in inventory["packages"]
        }
        self.assertEqual(len(exact_runtime), 80)
        for required_runtime in (
            ("mermaid", "12.2.0"),
            ("@mermaid-js/parser", "2.0.1"),
            ("katex", "0.18.11"),
            ("elkjs", "0.9.3"),
            ("@chevrotain/cst-dts-gen", "13.2.0"),
            ("js-yaml", "4.3.0"),
            ("vscode-uri", "3.1.0"),
            ("hachure-fill", "0.5.2"),
            ("path-data-parser", "0.1.0"),
            ("points-on-curve", "0.2.0"),
            ("points-on-path", "0.2.1"),
            ("resize-observer-polyfill", "1.5.1"),
        ):
            self.assertIn(required_runtime, exact_runtime)
        runtime_licenses = (ROOT / runtime_audit["licenses"]).read_text()
        self.assertEqual(
            verify_mermaid_runtime_notice(
                runtime_licenses.strip(), inventory["packages"]
            ),
            exact_runtime,
        )
        licensed_runtime = set(
            re.findall(r"^Package: (.+) ([^ ]+)$", runtime_licenses, re.MULTILINE)
        )
        self.assertEqual(licensed_runtime, exact_runtime)

        self.assertIn("pull_request:\n    branches: [main]", smoke)
        self.assertIn("version: v3.21.4", smoke)
        self.assertIn("version: v4.2.4", smoke)
        self.assertIn("run: go test -race -count=1 ./...", smoke)
        self.assertNotIn("Website lint, audit, build, and license gate", smoke)
        self.assertNotIn("MkDocs strict build and license gate", smoke)
        self.assertLess(
            docs_smoke.index("Website lint, audit, build, and license gate"),
            docs_smoke.index("MkDocs strict build and license gate"),
        )
        self.assertLess(
            deploy.index("Build React website"),
            deploy.index("Build MkDocs documentation"),
        )
        mkdocs_config = (ROOT / "mkdocs.yml").read_text()
        self.assertIn(".github/scripts/mkdocs_hooks.py", mkdocs_config)
        self.assertIn("  font: false", mkdocs_config)
        hook = (ROOT / ".github/scripts/mkdocs_hooks.py").read_text()
        self.assertIn('deployed_name = f"bundle.{digest[:16]}.min.js"', hook)
        self.assertIn("Material local loader must preserve source-map offsets", hook)
        mkdocs_gate = (ROOT / ".github/scripts/generate_mkdocs_licenses.py").read_text()
        self.assertIn("installed_mermaid_runtime_inventory", mkdocs_gate)
        self.assertIn("verify_mermaid_runtime_notice", mkdocs_gate)
        self.assertIn(
            "Mermaid runtime license text differs from inventory", mkdocs_gate
        )
        self.assertIn("verify_no_remote_runtime_resources", mkdocs_gate)
        self.assertIn("Material bundle is not SHA-256 content-addressed", mkdocs_gate)
        makefile = (ROOT / "Makefile").read_text()
        self.assertIn("mkdocs-build:", makefile)
        self.assertIn("cd docs/website && $(NPM) ci --include=dev", makefile)

    def test_docs_publish_only_from_immutable_release(self) -> None:
        workflow = (ROOT / ".github/workflows/develop.yml").read_text(encoding="utf-8")
        self.assertIn("release:\n    types: [published]", workflow)
        self.assertIn(".immutable == true", workflow)
        self.assertIn("persist-credentials: false", workflow)
        self.assertNotRegex(
            workflow, r"uses:\s+[^\s#]+@(v\d+|main|master|latest)(?:\s|$)"
        )

    def test_runbook_requires_draft_before_tag_and_schema_provenance_checks(
        self,
    ) -> None:
        runbook = (ROOT / "RELEASE.md").read_text(encoding="utf-8")
        draft = runbook.index("## 3. Create the draft before the tag")
        tag = runbook.index("## 4. Push the tag")
        self.assertLess(draft, tag)
        self.assertIn('release_inventory="$(mktemp)"', runbook)
        self.assertIn('"$release_inventory")" -eq 0', runbook)
        self.assertNotIn(
            '--slurp "repos/${repo}/releases?per_page=100" \\\n    --jq',
            runbook,
        )
        self.assertIn("recorded upstream provenance", runbook)
        self.assertIn("Cisco API License 1.1", runbook)
        self.assertIn("applicable license and notice bundles", runbook)
        self.assertNotIn("OSPO", runbook)
        self.assertIn("networkcontrollers.cisco.vk", runbook)
        self.assertIn("networkcontrollerconfigs.config.cisco.vk", runbook)
        self.assertIn("go1.26.12", runbook)
        self.assertNotIn("go1.25", runbook)

    def test_all_actions_are_commit_pinned(self) -> None:
        mutable = re.compile(r"uses:\s+[^\s#]+@(v\d+|main|master|latest)(?:\s|$)")
        offenders: list[str] = []
        for workflow in sorted((ROOT / ".github/workflows").glob("*.y*ml")):
            for number, line in enumerate(workflow.read_text().splitlines(), 1):
                if mutable.search(line):
                    offenders.append(f"{workflow.name}:{number}: {line.strip()}")
        self.assertEqual(offenders, [])


class ReleasePreflightShellTests(unittest.TestCase):
    """Execute the actual preflight shell offline, with only fake gh and real jq."""

    @classmethod
    def setUpClass(cls) -> None:
        workflow = (ROOT / ".github/workflows/release.yml").read_text()
        lines = workflow.splitlines()
        start = lines.index("      - name: Require main CI completed before tagging")
        body = lines.index("        run: |", start) + 1
        script = []
        for line in lines[body:]:
            if line and not line.startswith("          "):
                break
            script.append(line[10:] if line else "")
        cls.script = "\n".join(script) + "\n"
        cls.jq = shutil.which("jq")
        if not cls.jq:
            raise RuntimeError("jq is required to execute the release preflight contract")

    def run_guard(
        self, runs, *, origin_overrides=None, pages=None, refetch=None, fail_stage=None,
        docs_run=None
    ):
        origin = {
            "id": 900,
            "run_attempt": 1,
            "repository": {"full_name": CI_REPOSITORY},
            "head_sha": CI_COMMIT,
            "head_branch": "v2026.11.2",
            "event": "push",
            "path": ".github/workflows/release.yml",
            "created_at": CI_CUTOFF.strftime("%Y-%m-%dT%H:%M:%SZ"),
        }
        origin.update(origin_overrides or {})
        summaries = [
            {"id": run.get("id"), "run_attempt": run.get("run_attempt")}
            if isinstance(run, dict) else run
            for run in runs
        ]
        if pages is None:
            pages = [{"total_count": len(summaries), "workflow_runs": summaries}]
        current_runs = {
            str(run.get("id")): run
            for run in runs if isinstance(run, dict)
        }
        if refetch is not None:
            current_runs.update(refetch)
        docs = make_ci_run(id=654, path=".github/workflows/docs-smoke.yml")
        if docs_run is not None:
            docs.update(docs_run)
        current_runs["654"] = docs
        fixture = {
            "origin": origin, "pages": pages, "current_runs": current_runs,
            "repository": CI_REPOSITORY, "commit": CI_COMMIT,
            "fail_stage": fail_stage,
        }
        with tempfile.TemporaryDirectory(prefix="cvk-release-preflight-") as directory:
            temporary = pathlib.Path(directory)
            bin_dir = temporary / "bin"
            bin_dir.mkdir()
            (bin_dir / "jq").symlink_to(self.jq)
            fake_gh = bin_dir / "gh"
            fake_gh.write_text(f"#!{sys.executable}\n" + FAKE_RELEASE_GH)
            fake_gh.chmod(0o755)
            fixture_path = temporary / "fixture.json"
            fixture_path.write_text(json.dumps(fixture))
            calls_path = temporary / "calls.jsonl"
            runner_temp = temporary / "runner"
            runner_temp.mkdir()
            # No real gh, curl, git or inherited credentials are available.
            environment = {
                "PATH": str(bin_dir), "RUNNER_TEMP": str(runner_temp),
                "GITHUB_REPOSITORY": CI_REPOSITORY, "RELEASE_COMMIT": CI_COMMIT,
                "RELEASE_VERSION": "v2026.11.2", "RELEASE_RUN_ID": "900",
                "RELEASE_RUN_ATTEMPT": "1", "GH_TOKEN": "offline-test-token",
                "FAKE_GH_FIXTURE": str(fixture_path), "FAKE_GH_CALLS": str(calls_path),
            }
            result = subprocess.run(
                ["/bin/bash", "-c", self.script], cwd=temporary, env=environment,
                text=True, capture_output=True, timeout=10,
            )
            calls = [json.loads(line) for line in calls_path.read_text().splitlines()]
        return result, calls

    def test_shell_matches_readiness_helper_on_candidate_outcomes(self) -> None:
        cases = [
            ("unique success", [make_ci_run()], True),
            ("completion at cutoff", [make_ci_run(updated_at="2026-10-30T12:00:00Z")], True),
            ("old failure plus success", [make_ci_run(
                id=1, conclusion="failure", updated_at="2026-10-30T11:58:00Z"
            ), make_ci_run()], True),
            ("new failure after success", [make_ci_run(
                id=2, conclusion="failure", updated_at="2026-10-30T11:59:01Z"
            ), make_ci_run()], False),
            ("ambiguous same-second failure", [make_ci_run(), make_ci_run(
                id=2, conclusion="failure"
            )], False),
            ("dynamic name and path suffix", [make_ci_run(
                name="renamed display title", path=".github/workflows/smoke.yml@refs/heads/main"
            )], True),
            ("missing", [], False),
            ("failed", [make_ci_run(conclusion="failure")], False),
            ("duplicate successes", [make_ci_run(), make_ci_run(id=2)], False),
            ("duplicate IDs", [make_ci_run(), make_ci_run()], False),
            ("malformed entry", [None], False),
            ("late failure beside success", [make_ci_run(), make_ci_run(
                id=2, conclusion="failure", updated_at="2026-10-30T12:00:01Z"
            )], False),
        ]
        for status in release_ci.ACTIVE:
            cases.append((status, [make_ci_run(), make_ci_run(
                id=2, status=status, conclusion=None
            )], False))
        for field, value in [
            ("head_sha", "a" * 40), ("head_branch", "topic"),
            ("event", "pull_request"), ("repository", {"full_name": "other/repo"}),
            ("repository", []), ("path", ".github/workflows/release.yml"),
            ("path", None), ("id", True), ("id", 0), ("run_attempt", 1.5),
            ("status", "unknown"), ("conclusion", "unknown"),
            ("conclusion", None), ("conclusion", []),
        ]:
            cases.append((f"invalid {field}={value!r}", [make_ci_run(**{field: value})], False))
        for value in [
            "2026-10-30T12:00:01Z", "2026-02-30T11:00:00Z",
            "2026-10-30T25:00:00Z", "2026-10-30T11:00:00",
            "2026-10-30T11:00:00+01:00", None, "bad",
        ]:
            cases.append((f"invalid timestamp {value!r}", [make_ci_run(updated_at=value)], False))
        for name, runs, accepted in cases:
            with self.subTest(case=name):
                try:
                    ready = release_ci.evaluate_runs(
                        CI_REPOSITORY, CI_COMMIT, runs, completed_before=CI_CUTOFF
                    ).state == "ready"
                except release_ci.ReleaseCIError:
                    ready = False
                self.assertEqual(ready, accepted)
                result, calls = self.run_guard(runs)
                self.assertEqual(result.returncode == 0, ready, result.stderr)
                if accepted:
                    self.assertEqual(
                        sum(call["stage"] == "refetch" for call in calls), len(runs) + 1
                    )

    def test_shell_requires_docs_on_the_frozen_commit_before_tagging(self) -> None:
        for overrides in (
            {"conclusion": "failure"}, {"head_sha": "a" * 40},
            {"updated_at": "2026-10-30T12:00:01Z"},
            {"path": ".github/workflows/smoke.yml"},
        ):
            with self.subTest(docs=overrides):
                result, calls = self.run_guard([make_ci_run()], docs_run=overrides)
                self.assertNotEqual(result.returncode, 0)
                self.assertTrue(any("docs-smoke.yml/runs" in call["path"] for call in calls))

    def test_shell_rejects_invalid_release_origin(self) -> None:
        for field, value in [
            ("id", 901), ("id", True), ("run_attempt", 2),
            ("repository", {"full_name": "other/repo"}), ("head_sha", "a" * 40),
            ("head_branch", "main"), ("event", "workflow_dispatch"),
            ("path", ".github/workflows/smoke.yml"),
            ("created_at", "2026-02-30T11:00:00Z"), ("created_at", None),
        ]:
            with self.subTest(field=field, value=value):
                result, calls = self.run_guard([make_ci_run()], origin_overrides={field: value})
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual([call["stage"] for call in calls], ["origin"])

    def test_shell_rejects_truncated_drifting_or_malformed_search(self) -> None:
        summary = {"id": 123, "run_attempt": 1}
        first_page = [{"id": n, "run_attempt": 1} for n in range(1, 101)]
        cases = [
            [],
            [{"total_count": 2, "workflow_runs": [summary]}],
            [{"total_count": 0, "workflow_runs": [summary]}],
            [{"total_count": True, "workflow_runs": [summary]}],
            [{"total_count": 1.5, "workflow_runs": [summary]}],
            [{"total_count": 501, "workflow_runs": []}],
            [{"total_count": 1, "workflow_runs": None}],
            [{"total_count": 0, "workflow_runs": []}] * 6,
            [{"total_count": 101, "workflow_runs": first_page},
             {"total_count": 102, "workflow_runs": [summary]}],
            [{"total_count": 101, "workflow_runs": first_page + [summary]}],
            [{"total_count": 2, "workflow_runs": [summary]},
             {"total_count": 2, "workflow_runs": [{"id": 124, "run_attempt": 1}]}],
        ]
        for pages in cases:
            with self.subTest(pages=pages):
                result, calls = self.run_guard([make_ci_run()], pages=pages)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("refetch", [call["stage"] for call in calls])

    def test_shell_rejects_refetch_mismatch_or_api_failure(self) -> None:
        for replacement in [make_ci_run(id=999), make_ci_run(run_attempt=2), None]:
            with self.subTest(replacement=replacement):
                result, _ = self.run_guard([make_ci_run()], refetch={"123": replacement})
                self.assertNotEqual(result.returncode, 0)
        for stage in ("origin", "search", "refetch"):
            with self.subTest(failed_api=stage):
                result, _ = self.run_guard([make_ci_run()], fail_stage=stage)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("simulated metadata API failure", result.stderr)


FAKE_RELEASE_GH = r'''
import json
import os
import pathlib
import sys
import urllib.parse

args = sys.argv[1:]
assert args and args[0] == "api", "only metadata API reads are allowed"
assert not any(arg in args for arg in ["--method", "-X", "--input", "-f", "-F"])
paths = [arg for arg in args[1:] if arg.startswith("repos/")]
assert len(paths) == 1, "unexpected metadata API arguments"
path = paths[0]
fixture = json.loads(pathlib.Path(os.environ["FAKE_GH_FIXTURE"]).read_text())
repo = fixture["repository"]
if path == f"repos/{repo}/actions/runs/900/attempts/1":
    stage = "origin"
    response = lambda: fixture["origin"]
elif path.startswith((
    f"repos/{repo}/actions/workflows/smoke.yml/runs?",
    f"repos/{repo}/actions/workflows/docs-smoke.yml/runs?",
)):
    stage = "search"
    assert "--paginate" in args and "--slurp" in args
    query = urllib.parse.parse_qs(path.split("?", 1)[1])
    assert query == {
        "branch": ["main"], "event": ["push"],
        "head_sha": [fixture["commit"]], "per_page": ["100"],
    }, "search must pin source and include pending/failed runs"
    if "/docs-smoke.yml/" in path:
        response = lambda: [{"total_count": 1, "workflow_runs": [{"id": 654, "run_attempt": 1}]}]
    else:
        response = lambda: fixture["pages"]
else:
    stage = "refetch"
    prefix = f"repos/{repo}/actions/runs/"
    assert path.startswith(prefix), "unexpected metadata API endpoint"
    run_id = path.removeprefix(prefix)
    assert run_id.isdecimal(), "refetch must check the current run attempt"
    response = lambda: fixture["current_runs"][run_id]
with pathlib.Path(os.environ["FAKE_GH_CALLS"]).open("a") as output:
    output.write(json.dumps({"stage": stage, "path": path}) + "\n")
if fixture["fail_stage"] == stage:
    print("simulated metadata API failure", file=sys.stderr)
    sys.exit(1)
print(json.dumps(response()))
'''


if __name__ == "__main__":
    unittest.main()
