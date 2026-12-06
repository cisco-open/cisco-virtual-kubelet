#!/usr/bin/env python3
# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Build two disposable IOS XE substrate probes; never contact a device.

Archives use the Docker-save layout already qualified by the repository's
November 2026 IOS XE experiments. Outputs contain no identity credentials.
"""

import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import tarfile
import tempfile


HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
DATA_ROOT = "/data"


def digest(data, algorithm="sha256"):
    return hashlib.new(algorithm, data).hexdigest()


def json_bytes(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode()


def source_hashes(directory):
    return {path.name: digest(path.read_bytes()) for path in sorted(directory.glob("*.go"))
            if not path.name.endswith("_test.go")}


def add_file(archive, name, data, mode=0o644):
    member = tarfile.TarInfo(name)
    member.size = len(data)
    member.mode = mode
    member.uid = member.gid = member.mtime = 0
    archive.addfile(member, io.BytesIO(data))


def package(binary, output, run_id, instance, challenge, sibling_challenge, fixture):
    fixture_config = json_bytes({"run_id": run_id, "own_challenge": challenge,
                                 "sibling_challenge": sibling_challenge})
    layer_buffer = io.BytesIO()
    with tarfile.open(fileobj=layer_buffer, mode="w", format=tarfile.USTAR_FORMAT) as archive:
        add_file(archive, "probe", binary, 0o755)
        add_file(archive, "probe-fixture.json", fixture_config, 0o644)
    layer = layer_buffer.getvalue()
    layer_id = digest(layer)
    tag = f"cvk-spiffe-substrate/{instance}:{run_id}"
    argv = ["idle", "--root", DATA_ROOT, "--fixture", fixture, "--challenge", challenge]
    config = {
        "architecture": "amd64",
        "os": "linux",
        "config": {
            "User": "0:0",
            "Entrypoint": ["/probe"],
            "Cmd": argv,
            "WorkingDir": "/",
            "Env": ["GOMEMLIMIT=64MiB", "GOMAXPROCS=1"],
            "StopSignal": "SIGTERM",
            "Labels": {
                "cvk.spiffe.substrate.run": run_id,
                "cvk.spiffe.substrate.instance": instance,
            },
        },
        "rootfs": {"type": "layers", "diff_ids": ["sha256:" + layer_id]},
        "history": [{"created_by": "CVK disposable IOS XE substrate probe"}],
    }
    config_bytes = json_bytes(config)
    config_id = digest(config_bytes)
    manifest = [{"Config": config_id + ".json", "RepoTags": [tag], "Layers": [layer_id + "/layer.tar"]}]
    filename = f"cvk-spiffe-{run_id}-{instance}.tar"
    destination = output / filename
    with destination.open("xb") as stream:
        with tarfile.open(fileobj=stream, mode="w", format=tarfile.USTAR_FORMAT) as archive:
            add_file(archive, "manifest.json", json_bytes(manifest))
            add_file(archive, config_id + ".json", config_bytes)
            add_file(archive, layer_id + "/VERSION", b"1.0\n")
            add_file(archive, layer_id + "/json", json_bytes({"id": layer_id}))
            add_file(archive, layer_id + "/layer.tar", layer)
    data = destination.read_bytes()
    delivery_name = f"cvk-spiffe-{run_id}-{instance}.challenge"
    delivery_bytes = (challenge + "\n").encode()
    (output / delivery_name).write_bytes(delivery_bytes)
    return {
        "instance": instance,
        "app_id": f"spisub_{run_id}_{instance}",
        "filename": filename,
        "flash_path": "flash:" + filename,
        "bytes": len(data),
        "sha256": digest(data),
        "sha512": digest(data, "sha512"),
        "image_config_id": "sha256:" + config_id,
        "layer_diff_id": "sha256:" + layer_id,
        "repo_tag": tag,
        "challenge": challenge,
        "inspection_config": {"path": "/probe-fixture.json", "sha256": digest(fixture_config)},
        "entrypoint": ["/probe"],
        "args": argv,
        "delivery": {
            "filename": delivery_name,
            "bytes": len(delivery_bytes),
            "sha256": digest(delivery_bytes),
            "sha512": digest(delivery_bytes, "sha512"),
            "app_relative_destination": "delivery.challenge",
        },
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output-dir", type=Path, required=True, help="New directory outside the repository")
    parser.add_argument("--run-id", default=None, help="Exactly 12 lowercase hex characters; random by default")
    parser.add_argument("--go", default="go", help="Go compiler executable, passed without a shell")
    args = parser.parse_args()
    run_id = args.run_id or secrets.token_hex(6)
    if not re.fullmatch(r"[a-f0-9]{12}", run_id):
        parser.error("--run-id must contain exactly 12 lowercase hexadecimal characters")
    output = args.output_dir.expanduser().resolve()
    if output == REPO or REPO in output.parents:
        parser.error("--output-dir must be outside the repository")
    if output.exists():
        parser.error("--output-dir already exists; choose a fresh directory")
    source = HERE / "device-probe" / "main.go"
    if not source.is_file():
        parser.error("device-probe/main.go is not available")
    sources_before = source_hashes(source.parent)
    env = os.environ.copy()
    env.update({"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64", "GOAMD64": "v1",
                "GO111MODULE": "off", "GOWORK": "off", "GOTOOLCHAIN": "local"})
    compiler = subprocess.check_output([args.go, "version"], env=env, text=True, timeout=30).strip()
    version = re.match(r"go version go(\d+)\.(\d+)(?:\.(\d+))? ", compiler)
    if not version or tuple(int(part or 0) for part in version.groups()) < (1, 26, 11):
        parser.error("Go 1.26.11 or newer is required; pass the selected toolchain's bin/go with --go")
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    with tempfile.TemporaryDirectory(prefix=".build-", dir=output) as build_dir:
        executable = Path(build_dir) / "probe"
        env["GOCACHE"] = str(Path(build_dir) / "go-cache")
        subprocess.run([args.go, "build", "-trimpath", "-ldflags=-s -w", "-o", str(executable), "."],
                       env=env, check=True, timeout=180, cwd=source.parent)
        binary = executable.read_bytes()
    if source_hashes(source.parent) != sources_before:
        raise RuntimeError("probe source changed during compilation; discard this output and rebuild")
    # ELF64 little-endian, x86-64. Reject an accidentally native Darwin/ARM build.
    if binary[:6] != b"\x7fELF\x02\x01" or binary[18:20] != b"\x3e\x00":
        raise RuntimeError("compiler did not produce a Linux amd64 executable")
    fixture = "cvk-spiffe-probe-" + run_id
    challenges = {name: secrets.token_hex(16) for name in ("a", "b")}
    while challenges["a"] == challenges["b"]:
        challenges["b"] = secrets.token_hex(16)
    packages = [package(binary, output, run_id, name, challenges[name],
                        challenges["b" if name == "a" else "a"], fixture) for name in ("a", "b")]
    metadata = {
        "schema_version": 1,
        "purpose": "Disposable private-path substrate test; no SPIFFE issuance or device support claim",
        "run_id": run_id,
        "source_sha256": digest(json_bytes(sources_before)),
        "source_files_sha256": sources_before,
        "builder_sha256": digest(Path(__file__).read_bytes()),
        "binary_sha256": digest(binary),
        "compiler": compiler,
        "build": {"goos": "linux", "goarch": "amd64", "goamd64": "v1", "cgo_enabled": False},
        "data_root": DATA_ROOT,
        "fixture": fixture,
        "inspection_command": ["/probe"],
        "required_runtime_options": ["-v $(APP_DATA):/data", "--cap-drop=net_admin"],
        "capability_profile": {
            "id": "iosxe-caf-net-admin-drop",
            "expected_absent_caps": ["net_admin", "sys_admin", "sys_ptrace"],
            "default_capabilities_assumed_zero": False,
            "qualification": "Candidate platform policy; verify capability masks captured before the probe process guard",
        },
        "probe_process_restriction": "linux_all_threads_no_new_privs_verified",
        "required_process_guard": {
            "mechanism": "Linux PR_SET_NO_NEW_PRIVS via syscall.AllThreadsSyscall6, verified with PR_GET_NO_NEW_PRIVS",
            "operations": ["idle", "inspect", "inspect-fixture", "argument_free_inspect"],
            "failure_behavior": "fail closed before fixture file or socket operations",
            "scope": "probe process and descendants, not a container-wide runtime policy",
            "reason": "IOS XE pilot rejected Docker security-opt during activation",
            "cgo_enabled": False,
        },
        "proposed_resources_per_app": {"cpu_units": 100, "memory_mb": 128, "vcpu": 1, "persist_disk_mb": 10},
        "packages": packages,
        "serve_files": [p["filename"] for p in packages],
    }
    (output / "packages.json").write_text(json.dumps(metadata, indent=2) + "\n")
    for algorithm in ("sha256", "sha512"):
        (output / (algorithm.upper() + "SUMS")).write_text("".join(
            f"{item[algorithm]}  {item['filename']}\n" for p in packages for item in (p, p["delivery"])))
    print(json.dumps({"output_dir": str(output), "run_id": run_id, "packages": [p["filename"] for p in packages]}))


if __name__ == "__main__":
    main()
