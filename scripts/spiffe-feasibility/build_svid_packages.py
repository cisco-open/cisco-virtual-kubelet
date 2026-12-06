#!/usr/bin/env python3
# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Build disposable per-app SPIRE pilot archives OFF DEVICE; never bootstrap.

Public issuer bundle/config and binaries only. Separate private CAF bootstrap,
DHCP, runtime limits, capability policy and cleanup must be qualified first.
"""
import argparse
import hashlib
import io
import ipaddress
import json
import os
from pathlib import Path, PurePosixPath
import re
import secrets
import ssl
import subprocess
import tarfile
import tempfile

from build_device_packages import add_file, digest, json_bytes

HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
AGENT_IMAGE = "ghcr.io/spiffe/spire-agent@sha256:c50310c6a48796185a22e80b4575e0c50904ca401a855abe6d62f2e1b03ec8ac"
AGENT_SHA256 = "b5a35df17f4491c55e5f37d2e34e35bfa81f4199311c9932cd6b174145ced9ce"


def source_hashes():
    paths = [Path(__file__), HERE / "build_device_packages.py"]
    for module in ("agent-launcher", "reference-client"):
        paths += [path for path in (HERE / module).iterdir()
                  if path.name in ("go.mod", "go.sum") or (path.suffix == ".go" and not path.name.endswith("_test.go"))]
    return {str(path.relative_to(HERE)): digest(path.read_bytes()) for path in sorted(paths)}


def safe_path(value):
    path = PurePosixPath(value)
    if not path.is_absolute() or str(path) != value or value == "/" or any(part in (".", "..") for part in path.parts) or not re.fullmatch(r"/[A-Za-z0-9._/-]+", value):
        raise ValueError("An exact clean absolute path is required")
    return path


def build_package(output, run_id, role, files, bootstrap):
    layer_stream = io.BytesIO()
    with tarfile.open(fileobj=layer_stream, mode="w", format=tarfile.USTAR_FORMAT) as archive:
        for name, data, mode in files:
            add_file(archive, name, data, mode)
        for alias in ("svid-fetch", "agent-status"):
            member = tarfile.TarInfo(alias)
            member.type = tarfile.LNKTYPE
            member.linkname = "probe"
            member.mode = 0o755
            archive.addfile(member)
    layer = layer_stream.getvalue()
    layer_id = digest(layer)
    tag = f"cvk-spiffe-svid/{role}:{run_id}"
    config = {
        "architecture": "amd64", "os": "linux",
        "config": {"User": "0:0", "Entrypoint": ["/agent-launcher"],
            "Cmd": ["--bootstrap-file", bootstrap], "WorkingDir": "/",
            "Env": ["GOMEMLIMIT=64MiB", "GOMAXPROCS=1"], "StopSignal": "SIGTERM",
            "Labels": {"cvk.spiffe.svid.run": run_id, "cvk.spiffe.svid.instance": role}},
        "rootfs": {"type": "layers", "diff_ids": ["sha256:" + layer_id]},
        "history": [{"created_by": "CVK disposable per-app SPIRE pilot; public assets only"}],
    }
    config_bytes = json_bytes(config)
    config_id = digest(config_bytes)
    filename = f"cvk-spiffe-svid-{run_id}-{role}.tar"
    manifest = [{"Config": config_id + ".json", "RepoTags": [tag], "Layers": [layer_id + "/layer.tar"]}]
    with (output / filename).open("xb") as stream:
        with tarfile.open(fileobj=stream, mode="w", format=tarfile.USTAR_FORMAT) as archive:
            add_file(archive, "manifest.json", json_bytes(manifest))
            add_file(archive, config_id + ".json", config_bytes)
            add_file(archive, layer_id + "/VERSION", b"1.0\n")
            add_file(archive, layer_id + "/json", json_bytes({"id": layer_id}))
            add_file(archive, layer_id + "/layer.tar", layer)
    data = (output / filename).read_bytes()
    return {"instance": role, "app_id": f"spisvid_{run_id}_{role}", "filename": filename,
        "bytes": len(data), "sha256": digest(data), "sha512": digest(data, "sha512"),
        "image_config_id": "sha256:" + config_id}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output-dir", type=Path, required=True)
    parser.add_argument("--agent-binary", type=Path, required=True)
    parser.add_argument("--public-bundle", type=Path, required=True)
    parser.add_argument("--server-ip", required=True)
    parser.add_argument("--server-port", type=int, default=8081)
    parser.add_argument("--trust-domain", required=True)
    parser.add_argument("--data-root", default="/data")
    parser.add_argument("--bootstrap-file", required=True)
    parser.add_argument("--run-id", default=None)
    parser.add_argument("--go", default="go")
    args = parser.parse_args()
    run_id = args.run_id or secrets.token_hex(6)
    if not re.fullmatch(r"[a-f0-9]{8,16}", run_id): parser.error("Invalid run ID")
    try:
        ipaddress.ip_address(args.server_ip)
        root, bootstrap = safe_path(args.data_root), safe_path(args.bootstrap_file)
        if str(root) != "/data": raise ValueError("Argument-free pilot aliases require --data-root /data")
        if root not in bootstrap.parents or len(str(root / "agent.sock")) > 103:
            raise ValueError("Bootstrap must be inside the explicit data root; socket path must fit")
    except ValueError as exc:
        parser.error(str(exc))
    if not 1 <= args.server_port <= 65535: parser.error("Invalid server port")
    if not re.fullmatch(r"[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?", args.trust_domain): parser.error("Invalid trust domain")
    agent = args.agent_binary.read_bytes()
    if hashlib.sha256(agent).hexdigest() != AGENT_SHA256:
        parser.error("Agent does not match the pinned official Linux/amd64 SPIRE1.16.0 binary")
    bundle = args.public_bundle.read_bytes()
    certificates = re.findall(rb"-----BEGIN CERTIFICATE-----\s+[A-Za-z0-9+/=\s]+-----END CERTIFICATE-----", bundle)
    residue = bundle
    for certificate in certificates: residue = residue.replace(certificate, b"", 1)
    if not certificates or residue.strip() or len(bundle) > 65536:
        parser.error("Only a bounded public PEM certificate bundle is accepted")
    try:
        ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT).load_verify_locations(cadata=bundle.decode('ascii'))
    except (ValueError, ssl.SSLError, UnicodeDecodeError):
        parser.error("Public bundle is not a valid PEM X509 certificate bundle")
    output = args.output_dir.expanduser().resolve()
    if output == REPO or REPO in output.parents or output.exists():
        parser.error("Output must be a new directory outside the repository")
    env = os.environ.copy()
    env.update({"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64", "GOAMD64": "v1",
        "GOWORK": "off", "GOTOOLCHAIN": "local"})
    compiler = subprocess.check_output([args.go, "version"], env=env, text=True, timeout=30).strip()
    if not re.match(r"go version go1\.26\.11 ", compiler): parser.error("Select the exact Go1.26.11 compiler")
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    sources_before = source_hashes()
    binaries = {}
    with tempfile.TemporaryDirectory(prefix=".build-", dir=output) as temp:
        for module, name in [("agent-launcher", "agent-launcher"), ("reference-client", "probe")]:
            destination = Path(temp) / name
            subprocess.run([args.go, "build", "-trimpath", "-ldflags=-s -w", "-o", str(destination), "."],
                cwd=HERE / module, env=env, check=True, timeout=180)
            binary = destination.read_bytes()
            if binary[:6] != b"\x7fELF\x02\x01" or binary[18:20] != b"\x3e\x00": raise RuntimeError("Wrong executable platform")
            binaries[name] = binary
    if source_hashes() != sources_before: raise RuntimeError("Source changed during build; discard output and rebuild")
    config = f'''agent {{
 data_dir = "{root}/spire-agent"
 server_address = "{args.server_ip}"
 server_port = "{args.server_port}"
 trust_domain = "{args.trust_domain}"
 trust_bundle_path = "/config/bundle.pem"
 socket_path = "{root}/agent.sock"
 log_level = "ERROR"
}}
plugins {{
 KeyManager "memory" {{ plugin_data {{}} }}
 NodeAttestor "join_token" {{ plugin_data {{}} }}
 WorkloadAttestor "unix" {{ plugin_data {{}} }}
}}
'''.encode()
    files = [("spire-agent", agent, 0o755), ("config/agent.conf", config, 0o644), ("config/bundle.pem", bundle, 0o644)]
    files += [(name, data, 0o755) for name, data in binaries.items()]
    packages = [build_package(output, run_id, role, files, str(bootstrap)) for role in ("a", "b")]
    metadata = {"schema_version": 1, "purpose": "Unqualified hardware candidate; no credentials included; no device contacted",
        "run_id": run_id, "compiler": compiler, "agent_image": AGENT_IMAGE, "agent_sha256": AGENT_SHA256,
        "source_files_sha256": sources_before,
        "public_bundle_sha256": digest(bundle), "bootstrap_file": str(bootstrap), "data_root": str(root),
        "probe_command": ["/svid-fetch"], "agent_status_command": ["/agent-status"], "workload_api_socket": "/data/agent.sock",
        "binary_sha256": {name: digest(data) for name, data in binaries.items()},
        "required_runtime_options": [f"-v $(APP_DATA):{root}", "--cap-drop=net_admin"],
        "expected_absent_caps": ["net_admin", "sys_admin", "sys_ptrace"],
        "default_capabilities_assumed_zero": False, "private_bootstrap_mode": "0600 owned by runtime UID",
        "network_requirement": "Qualified CAF-provided DHCP on explicit VLAN129 guest0; no in-app network privilege",
        "proposed_resources_per_app": {"cpu_units": 100, "memory_mb": 128, "vcpu": 1, "persist_disk_mb": 10},
        "packages": packages, "serve_files": [item["filename"] for item in packages]}
    (output / "packages.json").write_text(json.dumps(metadata, indent=2) + "\n")
    print(json.dumps({"output_dir": str(output), "run_id": run_id, "packages": metadata["serve_files"]}))


if __name__ == "__main__":
    main()
