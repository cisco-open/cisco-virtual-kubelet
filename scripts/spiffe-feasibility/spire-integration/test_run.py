"""Evidence must never turn missing, skipped or failed tests into a passing run."""
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("integration_run", Path(__file__).with_name("run.py"))
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)


def events(*items):
    return b"\n".join(json.dumps(item).encode() for item in items)


class EvidenceTests(unittest.TestCase):
    def test_package_success_without_expected_test_is_failure(self):
        result = runner.summarize_tests(events({"Action": "pass"}), ["TestCVKBinding"])
        self.assertFalse(result["passed"])
        self.assertEqual(result["missing_expected_tests"], ["TestCVKBinding"])

    def test_regression_packages_require_actual_tests_and_all_packages(self):
        first = "github.com/spiffe/spire/pkg/first"
        raw = events({"Package": first, "Test": "TestExisting/private-fixture", "Action": "pass"},
                     {"Package": first, "Action": "pass"})
        result = runner.summarize_regressions(raw, ["./pkg/first", "./pkg/second"])
        self.assertFalse(result["passed"])
        self.assertNotIn("private", json.dumps(result))
        self.assertTrue(runner.summarize_regressions(raw, ["./pkg/first"])["passed"])
        self.assertFalse(runner.summarize_regressions(
            events({"Package": first, "Action": "pass"}), ["./pkg/first"])["passed"])

    def test_skipped_subtest_is_not_qualification(self):
        result = runner.summarize_tests(events(
            {"Test": "TestCVKBinding/control", "Action": "skip"},
            {"Test": "TestCVKBinding", "Action": "pass"},
            {"Action": "pass"}), ["TestCVKBinding", "TestCVKBinding/control"])
        self.assertFalse(result["passed"])

    def test_package_failure_wins_over_passing_tests(self):
        result = runner.summarize_tests(events(
            {"Test": "TestCVKBinding", "Action": "pass"},
            {"Action": "fail"}), ["TestCVKBinding"])
        self.assertFalse(result["passed"])

    def test_raw_output_and_diagnostics_are_not_published(self):
        result = runner.summarize_tests(events(
            {"Test": "TestCVKBinding", "Action": "output", "Output": "private-key-fixture"},
            {"Test": "TestCVKBinding", "Action": "pass"},
            {"Action": "pass"}) + b"\nprivate-tool-diagnostic", ["TestCVKBinding"])
        self.assertTrue(result["passed"])
        self.assertNotIn("private", json.dumps(result))

    def test_no_terminal_package_result_is_failure(self):
        result = runner.summarize_tests(events(
            {"Test": "TestCVKBinding", "Action": "pass"}), ["TestCVKBinding"])
        self.assertFalse(result["passed"])

    def test_unrecognized_test_names_cannot_publish_fixture_values(self):
        for name in ["TestCVKBinding/private key", "TestCVKBinding/secret_token_0123456789abcdef"]:
            result = runner.summarize_tests(events(
                {"Test": name, "Action": "pass"},
                {"Test": "TestCVKBinding", "Action": "pass"},
                {"Action": "pass"}), ["TestCVKBinding"])
            self.assertFalse(result["passed"])
            self.assertEqual(result["unexpected_test_count"], 1)
            self.assertNotIn(name, json.dumps(result))

    def test_wrong_source_pin_rejected_before_export(self):
        with mock.patch.object(runner, "checked", return_value=b"wrong-commit\n"), \
                mock.patch.object(runner.subprocess, "run") as archive:
            with self.assertRaisesRegex(runner.ExperimentError, "source_commit_mismatch"):
                runner.export_source(Path("unused"), Path("unused-destination"))
            archive.assert_not_called()

    def test_command_error_suppresses_raw_output(self):
        with mock.patch.object(runner, "command", return_value=(1, b"private fixture")):
            with self.assertRaises(runner.ExperimentError) as caught:
                runner.checked(["unused"])
            self.assertEqual(str(caught.exception), "command_failed")

    def test_timeout_kills_owned_process_group_and_suppresses_output(self):
        process = mock.Mock(pid=1234)
        process.wait.side_effect = [subprocess.TimeoutExpired(["private-command"], 1), -9]
        with mock.patch.object(runner.subprocess, "Popen", return_value=process), \
                mock.patch.object(runner.os, "killpg") as kill:
            with self.assertRaisesRegex(runner.ExperimentError, "command_timeout"):
                runner.command(["unused"], timeout=1)
            kill.assert_called_once_with(1234, runner.signal.SIGKILL)
            self.assertEqual(process.wait.call_count, 2)

    def test_manifest_rejects_wrong_pin_and_traversal(self):
        valid = {"schema_version": 1, "upstream_commit": runner.COMMIT,
                 "packages": {"./pkg/server/api/agent/v1": ["TestCVKBinding"]},
                 "patches": ["binding.patch"]}
        with tempfile.TemporaryDirectory() as temporary:
            path = Path(temporary) / "manifest.json"
            path.write_text(json.dumps(valid))
            self.assertEqual(runner.read_manifest(path), valid)
            for invalid in [dict(valid, upstream_commit="wrong"),
                            dict(valid, patches=["../binding.patch"]),
                            dict(valid, packages={"./pkg/../outside": ["TestCVKBinding"]})]:
                path.write_text(json.dumps(invalid))
                with self.assertRaises(runner.ExperimentError):
                    runner.read_manifest(path)

    def test_cleanup_error_cannot_preserve_a_passing_verdict(self):
        manifest = {"schema_version": 1, "upstream_commit": runner.COMMIT,
                    "packages": {"./pkg/control": ["TestCVKControl"]},
                    "patches": ["control.patch"]}
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            owned = directory / "owned"
            owned.mkdir()
            (directory / "manifest.json").write_text(json.dumps(manifest))
            (directory / "control.patch").write_text("fixture")

            class FailedCleanup:
                def __enter__(self):
                    return str(owned)

                def __exit__(self, *_):
                    raise RuntimeError("private cleanup details")

            def export(_, tree):
                (tree / "go.mod").write_text("module fixture")
                (tree / "go.sum").write_text("")

            def checked(args, **_):
                return b"go version go1.27.3 darwin/arm64" if args[1] == "version" else b""

            raw = events({"Test": "TestCVKControl", "Action": "pass"}, {"Action": "pass"})
            with mock.patch.object(runner, "HERE", directory), \
                    mock.patch.object(runner.tempfile, "TemporaryDirectory", return_value=FailedCleanup()), \
                    mock.patch.object(runner, "export_source", side_effect=export), \
                    mock.patch.object(runner, "checked", side_effect=checked), \
                    mock.patch.object(runner, "command", return_value=(0, raw)), \
                    mock.patch("builtins.print"):
                code = runner.run(SimpleNamespace(output=directory / "result.json", source=directory, go="go"))
            result = json.loads((directory / "result.json").read_text())
            self.assertEqual(code, 1)
            self.assertEqual(result["result"], "failed")
            self.assertFalse(result["cleanup_completed"])
            self.assertNotIn("private", json.dumps(result))


if __name__ == "__main__":
    unittest.main()
