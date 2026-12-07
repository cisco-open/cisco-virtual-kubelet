#!/usr/bin/env python3
"""Run pinned upstream-package feasibility tests without changing a supplied checkout."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import signal
import subprocess
import tarfile
import tempfile
import time

HERE = Path(__file__).resolve().parent
UPSTREAM = "https://github.com/spiffe/spire.git"
COMMIT = "872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa"
MAX_OUTPUT = 64 * 1024 * 1024


class ExperimentError(Exception):
    """Fixed, non-sensitive failure category."""


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def command(args, cwd=None, timeout=120, env=None):
    """Discard raw diagnostics on errors, and kill owned descendants on timeout."""
    with tempfile.TemporaryFile() as output:
        proc = subprocess.Popen(args, cwd=cwd, env=env, stdout=output,
                                stderr=subprocess.STDOUT, start_new_session=True)
        try:
            code = proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            proc.wait()
            raise ExperimentError("command_timeout") from None
        if output.tell() > MAX_OUTPUT:
            raise ExperimentError("command_output_limit")
        output.seek(0)
        return code, output.read()


def checked(args, **kwargs):
    code, output = command(args, **kwargs)
    if code:
        raise ExperimentError("command_failed")
    return output


def read_manifest(path, raw=None):
    manifest = json.loads(path.read_bytes() if raw is None else raw)
    if manifest.get("schema_version") != 1 or manifest.get("upstream_commit") != COMMIT:
        raise ExperimentError("invalid_manifest_pin")
    packages = manifest.get("packages", {})
    if not packages or any(not re.fullmatch(r"\./pkg/[a-zA-Z0-9_/]+", p) for p in packages):
        raise ExperimentError("invalid_packages")
    for roots in packages.values():
        if not roots or len(roots) != len(set(roots)) or any(
                not re.fullmatch(r"TestCVK[A-Za-z0-9_]+(?:/[A-Za-z0-9_=-]+)*", root) for root in roots):
            raise ExperimentError("invalid_expected_tests")
    patches = manifest.get("patches", [])
    if not patches or len(patches) != len(set(patches)) or any(
            not re.fullmatch(r"[a-z][a-z0-9_-]*\.patch", name) for name in patches):
        raise ExperimentError("invalid_patch_names")
    regressions = manifest.get("regression_packages", [])
    if len(regressions) != len(set(regressions)) or any(
            not re.fullmatch(r"\./pkg/[a-zA-Z0-9_/]+", p) for p in regressions):
        raise ExperimentError("invalid_regression_packages")
    return manifest


def summarize_tests(raw, expected):
    """Never retain Go Output fields: test failures may print credential fixtures."""
    terminal = {}
    allowlist = set(expected)
    unexpected = set()
    package_pass = False
    package_fail = False
    for line in raw.splitlines():
        try:
            event = json.loads(line)
        except (ValueError, UnicodeDecodeError):
            continue
        if not isinstance(event, dict):
            continue
        action = event.get("Action")
        name = event.get("Test")
        if isinstance(name, str) and name.startswith("TestCVK") and action in {"pass", "fail", "skip"}:
            if name in allowlist:
                terminal[name] = action
            else:
                unexpected.add(sha256(name.encode()))
        elif not name and action == "pass":
            package_pass = True
        elif not name and action == "fail":
            package_fail = True
    missing = sorted(set(expected) - set(terminal))
    success = (package_pass and not package_fail and not missing and not unexpected and bool(terminal)
               and all(value == "pass" for value in terminal.values()))
    return {"passed": success, "tests": dict(sorted(terminal.items())),
            "missing_expected_tests": missing, "package_pass": package_pass,
            "unexpected_test_count": len(unexpected),
            "package_fail": package_fail, "raw_output_sha256": sha256(raw)}


def export_source(source, destination):
    actual = checked(["git", "rev-parse", "HEAD"], cwd=source).decode().strip()
    if actual != COMMIT:
        raise ExperimentError("source_commit_mismatch")
    # Export the commit, never a caller's dirty worktree or their local test patches.
    with tempfile.TemporaryFile() as archive:
        proc = subprocess.run(["git", "archive", "--format=tar", COMMIT], cwd=source,
                              stdout=archive, stderr=subprocess.DEVNULL, timeout=120)
        if proc.returncode:
            raise ExperimentError("archive_failed")
        archive.seek(0)
        with tarfile.open(fileobj=archive) as stream:
            stream.extractall(destination, filter="data")


def summarize_regressions(raw, packages):
    expected = {"github.com/spiffe/spire/" + p[2:]: p for p in packages}
    result = {p: {"status": "missing", "passed_test_events": 0,
                  "skipped_test_events": 0, "failed_test_events": 0} for p in packages}
    for line in raw.splitlines():
        try:
            event = json.loads(line)
        except (ValueError, UnicodeDecodeError):
            continue
        if not isinstance(event, dict) or event.get("Package") not in expected:
            continue
        item = result[expected[event["Package"]]]
        action = event.get("Action")
        if action in {"pass", "fail", "skip"}:
            if event.get("Test"):
                field = {"pass": "passed", "fail": "failed", "skip": "skipped"}[action]
                item[field + "_test_events"] += 1
            else:
                item["status"] = action
    passed = all(item["status"] == "pass" and item["passed_test_events"] > 0
                 and item["failed_test_events"] == 0 for item in result.values())
    return {"passed": passed, "packages": result, "raw_output_sha256": sha256(raw)}


def run(args):
    if args.output.exists():
        raise ExperimentError("output_already_exists")
    manifest_path = HERE / "manifest.json"
    manifest_bytes = manifest_path.read_bytes()
    manifest = read_manifest(manifest_path, manifest_bytes)
    evidence = {
        "schema_version": 1,
        "scope": "isolated_pinned_upstream_package_tests_not_product_or_device_qualification",
        "started_at_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "upstream": {"repository": UPSTREAM, "commit": COMMIT, "tag": "v1.16.0"},
        "host": {"system": platform.system(), "machine": platform.machine()},
        "inputs_sha256": {"run.py": sha256(Path(__file__).read_bytes()),
                          "manifest.json": sha256(manifest_bytes)},
        "race_enabled": True, "result": "failed", "checks": {},
        "cleanup_completed": False,
    }
    env = dict(os.environ, GOTOOLCHAIN="auto", GOWORK="off", GOFLAGS="",
               CGO_ENABLED="1", GOMAXPROCS="2")
    root = None
    try:
        with tempfile.TemporaryDirectory(prefix="cvk-spire-integration-") as temporary:
            root = Path(temporary)
            source = args.source
            if source is None:
                source = root / "source"
                checked(["git", "clone", "--depth", "1", "--branch", "v1.16.0",
                         UPSTREAM, str(source)], timeout=180)
            tree = root / "tree"
            tree.mkdir()
            export_source(source, tree)
            evidence["upstream"]["go_mod_sha256"] = sha256((tree / "go.mod").read_bytes())
            evidence["upstream"]["go_sum_sha256"] = sha256((tree / "go.sum").read_bytes())
            snapshots = root / "patches"
            snapshots.mkdir()
            for name in manifest["patches"]:
                patch_bytes = (HERE / name).read_bytes()
                patch = snapshots / name
                patch.write_bytes(patch_bytes)
                evidence["inputs_sha256"][name] = sha256(patch_bytes)
                checked(["git", "apply", "--check", str(patch)], cwd=tree)
                checked(["git", "apply", str(patch)], cwd=tree)
            version = checked([args.go, "version"], cwd=tree, env=env, timeout=300).decode().strip()
            if not re.fullmatch(r"go version go[0-9.]+ [a-z0-9]+/[a-z0-9]+", version):
                raise ExperimentError("unexpected_go_version")
            evidence["go_version"] = version
            for package, expected in manifest["packages"].items():
                print(json.dumps({"stage": "testing", "package": package}), flush=True)
                argv = [args.go, "test", "-mod=readonly", "-race", "-count=1", "-p", "2",
                        "-timeout", "10m", "-json", "-run", "^TestCVK", package]
                code, raw = command(argv, cwd=tree, env=env, timeout=900)
                check = summarize_tests(raw, expected)
                check["exit_code"] = code
                check["passed"] = check["passed"] and code == 0
                evidence["checks"][package] = check
                print(json.dumps({"stage": "tested", "package": package,
                                  "passed": check["passed"], "tests": len(check["tests"])}), flush=True)
            regressions = manifest.get("regression_packages", [])
            if regressions:
                print(json.dumps({"stage": "regression_testing", "packages": regressions}), flush=True)
                code, raw = command([args.go, "test", "-mod=readonly", "-race", "-count=1", "-p", "2",
                                     "-timeout", "10m", "-json", "-skip", "^TestCVK", *regressions],
                                    cwd=tree, env=env, timeout=900)
                evidence["regressions"] = summarize_regressions(raw, regressions)
                evidence["regressions"]["exit_code"] = code
                evidence["regressions"]["passed"] &= code == 0
            print(json.dumps({"stage": "vetting"}), flush=True)
            code, raw = command([args.go, "vet", "-mod=readonly", "-p", "2",
                                 *dict.fromkeys([*manifest["packages"], *regressions])], cwd=tree, env=env, timeout=900)
            evidence["vet"] = {"passed": code == 0, "exit_code": code,
                               "raw_output_sha256": sha256(raw)}
            evidence["result"] = "passed" if code == 0 and all(
                item["passed"] for item in evidence["checks"].values()) and evidence.get(
                    "regressions", {"passed": True})["passed"] else "failed"
    except Exception as error:
        evidence["result"] = "failed"
        evidence["error_category"] = str(error) if isinstance(error, ExperimentError) else type(error).__name__
    finally:
        evidence["cleanup_completed"] = root is not None and not root.exists()
        if not evidence["cleanup_completed"]:
            evidence["result"] = "failed"
    evidence["completed_at_utc"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    args.output.parent.mkdir(parents=True, exist_ok=True)
    descriptor = os.open(args.output, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    with os.fdopen(descriptor, "w") as stream:
        json.dump(evidence, stream, indent=2)
        stream.write("\n")
    print(json.dumps({"result": evidence["result"], "cleanup_completed": evidence["cleanup_completed"]}), flush=True)
    return 0 if evidence["result"] == "passed" and evidence["cleanup_completed"] else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, help="Existing pinned SPIRE checkout (exported read-only)")
    parser.add_argument("--go", default="go")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        return run(args)
    except Exception as error:
        print(json.dumps({"result": "failed", "error_category":
                          str(error) if isinstance(error, ExperimentError) else type(error).__name__}), flush=True)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
