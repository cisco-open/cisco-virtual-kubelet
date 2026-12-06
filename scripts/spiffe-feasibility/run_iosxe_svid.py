#!/usr/bin/env python3
# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Explicit disposable IOS XE SVID pilot; private connection JSON on stdin only.

This program does contact the authorized device when executed. Importing it does
not. The measured substrate gate, owned lifecycle and root review are required.
No device credentials, join tokens, agent logs or private keys are persisted.
"""

import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import sys
import tempfile
import time
import uuid

import reference
from iosxe_svid import IOSXESVIDLifecycle, ProbeError, qualified_substrate, require


HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
BIND = '192.168.129.199'
DEVICE = '10.1.1.1'
SERVER = reference.SERVER
LABEL = 'cvk.spiffe.experiment'
MAX_CONNECTION_BYTES = 65536
FAILURE_CODES = frozenset('''expected_exactly_one_svid svid_scope_or_key_mismatch invalid_svid_expiry
svid_expiry_outside_requested_ttl invalid_issuer_join_token initial_svid_fetch_not_ready instance_keys_shared
rotation_or_instance_scope_failed withdrawal_not_verified native_agent_readiness_timeout
pinned_issuer_requires_linux_arm64_engine issuer_name_collision network_name_collision
issuer_publish_scope_not_exact issuer_port_invalid issuer_network_scope_not_exact issuer_readiness_timeout
issuer_version_mismatch device_rejected_operation owned_application_failed owned_operation_not_settled
insufficient_spare_resources existing_platform_policy_not_qualified insufficient_or_unknown_flash_space
existing_application_trunk_not_qualified fixture_name_or_configuration_collision staging_file_not_proven_absent
staged_checksum_not_verified fixture_ownership_changed_before_install resource_admission_changed
baseline_application_state_changed private_bootstrap_readback_mismatch owned_app_not_running
sdk_probe_guard_not_verified sdk_probe_failed agent_process_restrictions_not_verified owned_cleanup_incomplete
ssh_operation_timeout'''.split())


def now():
    return dt.datetime.now(dt.timezone.utc)


def public_identity(report, expected, observed_at=None):
    require(report.get('status') == 'ok' and isinstance(report.get('identities'), list)
            and len(report['identities']) == 1, 'expected_exactly_one_svid')
    item = report['identities'][0]
    require(item['spiffe_id'] == expected and item['key_matches_certificate'] is True, 'svid_scope_or_key_mismatch')
    try:
        expiry = dt.datetime.fromisoformat(item['not_after'].replace('Z', '+00:00'))
        remaining = (expiry - (observed_at or now())).total_seconds()
    except (ValueError, TypeError):
        raise ProbeError('invalid_svid_expiry') from None
    require(0 < remaining <= 75, 'svid_expiry_outside_requested_ttl')
    return item


def wait_native_agent(lab, role, *, clock=time.monotonic, sleep=time.sleep):
    deadline = clock() + 30
    while clock() < deadline:
        try:
            return lab.agent_status(role)
        except ProbeError as error:
            if str(error) != 'agent_process_restrictions_not_verified':
                raise
            observations = lab.evidence.get('agent_statuses', [])
            pid = observations[-1]['report']['pid1'] if observations else {}
            # Only a launcher that has not exec'd the native agent may settle.
            # An agent with wrong restrictions or an emulator is a real failure.
            if pid.get('executable_is_agent') is True or pid.get('executable_is_emulator') is True:
                raise
            sleep(2)
    raise ProbeError('native_agent_readiness_timeout')


def exercise_issuance(lab, server_cmd, evidence, domain, run_id, *, clock=time.monotonic, sleep=time.sleep):
    """Called only inside the activated lifecycle; all tokens stay in memory."""
    entries, initial, seen = {}, {}, {}
    expected = {role: f'spiffe://{domain}/workload/{run_id}/{role}' for role in ('a', 'b')}
    for role in ('a', 'b'):
        evidence['stage'] = 'bootstrap_' + role
        parent = f'spiffe://{domain}/instance/{run_id}/{role}'
        entry = str(uuid.uuid4())
        # SPIRE 1.16's default printer fails on per-entry batch errors;
        # its JSON printer can return exit 0 even for a failed result.
        server_cmd('entry', 'create', '-entryID', entry, '-parentID', parent,
            '-spiffeID', expected[role], '-selector', 'unix:uid:0', '-x509SVIDTTL', '60')
        entries[role] = entry
        # Generate each token immediately before its own private bootstrap.
        token_reply = server_cmd('token', 'generate', '-spiffeID', parent, '-ttl', '120', '-output', 'json')
        token = json.loads(token_reply.stdout).get('value')
        require(isinstance(token, str) and re.fullmatch(r'[A-Za-z0-9_.-]{1,4096}', token), 'invalid_issuer_join_token')
        token_reply = None
        try:
            lab.bootstrap(role, token.encode('ascii'))
        finally:
            token = None  # No durable token copy; Python memory is not zeroization.
        lab.start(role)
        evidence['stage'] = 'native_agent_' + role
        wait_native_agent(lab, role, clock=clock, sleep=sleep)
        evidence['stage'] = 'initial_fetch_' + role
        deadline = clock() + 60
        result = None
        while clock() < deadline:
            result = lab.fetch(role)
            if result.get('status') == 'ok':
                initial[role] = public_identity(result, expected[role])
                break
            sleep(2)
        else:
            raise ProbeError('initial_svid_fetch_not_ready')
        seen[role] = {initial[role]['certificate_sha256']: initial[role]}
        evidence['tests'][role + '_only_own_identity'] = True
        evidence['tests'][role + '_native_agent_restrictions_verified'] = True
    evidence['registration_ids'] = entries
    evidence['initial'] = initial
    evidence['tests']['different_initial_instance_keys'] = initial['a']['public_key_sha256'] != initial['b']['public_key_sha256']
    require(evidence['tests']['different_initial_instance_keys'], 'instance_keys_shared')
    print(json.dumps({'stage': 'both_hardware_agents_enrolled', 'run_id': run_id}), flush=True)
    evidence['stage'] = 'rotation'
    deadline = clock() + 240
    while clock() < deadline and any(len(values) < 4 for values in seen.values()):
        for role in ('a', 'b'):
            item = public_identity(lab.fetch(role), expected[role])
            seen[role][item['certificate_sha256']] = item
        if any(len(values) < 4 for values in seen.values()):
            sleep(5)
    evidence['rotations'] = {role: list(values.values()) for role, values in seen.items()}
    evidence['tests']['both_agents_three_certificate_rotations'] = all(len(values) >= 4 for values in seen.values())
    evidence['tests']['both_agents_three_key_rotations'] = all(len({item['public_key_sha256'] for item in values.values()}) >= 4 for values in seen.values())
    evidence['tests']['instance_keys_remain_distinct'] = not (
        {item['public_key_sha256'] for item in seen['a'].values()} & {item['public_key_sha256'] for item in seen['b'].values()})
    require(all(evidence['tests'].values()), 'rotation_or_instance_scope_failed')
    for role in ('a', 'b'):
        lab.agent_status(role)
    evidence['stage'] = 'withdrawal'
    server_cmd('entry', 'delete', '-entryID', entries['a'])
    deadline = clock() + 45
    denied = None
    while clock() < deadline:
        denied = lab.fetch('a')
        if denied.get('status') == 'denied' and denied.get('grpc_code') == 'PermissionDenied':
            break
        if denied.get('status') == 'ok':
            public_identity(denied, expected['a'])
        sleep(2)
    evidence['withdrawal'] = {'a': denied, 'b': public_identity(lab.fetch('b'), expected['b'])}
    evidence['tests']['a_withdrawn_new_fetch_permission_denied'] = (
        denied is not None and denied.get('status') == 'denied' and denied.get('grpc_code') == 'PermissionDenied')
    evidence['tests']['b_new_fetch_remains_valid'] = True
    require(all(evidence['tests'].values()), 'withdrawal_not_verified')


def cleanup_docker(docker, resources, run):
    """Remove only our exact labelled resources; never adopt a name collision."""
    clean = True
    for kind, name in reversed(resources):
        try:
            field = '{{json .Config.Labels}}' if kind == 'container' else '{{json .Labels}}'
            observed = docker(kind, 'inspect', name, '--format', field, check=False)
            if observed.returncode:
                if 'no such' in observed.stderr.lower() or 'not found' in observed.stderr.lower():
                    continue
                clean = False
                continue
            if json.loads(observed.stdout).get(LABEL) != run:
                clean = False
                continue
            operation = (kind, 'rm', '-f', name) if kind == 'container' else (kind, 'rm', name)
            removed = docker(*operation, check=False, timeout=30)
            clean = removed.returncode == 0 and clean
        except Exception:
            clean = False
    return clean


def run(args, connection, *, command=reference.command, lifecycle_factory=IOSXESVIDLifecycle):
    gate_path = Path(args.substrate_gate)
    gate_bytes = gate_path.read_bytes()
    gate = json.loads(gate_bytes)
    require(qualified_substrate(gate) == '/data/join.token', 'unexpected_qualified_bootstrap_path')
    require(connection.get('Address') == DEVICE and args.bind_address == BIND, 'pilot_target_or_bind_not_authorized')
    output = Path(args.output).resolve()
    packages = Path(args.packages_dir).resolve()
    lifecycle_output = output.with_name(output.stem + '-lifecycle.json')
    require(not output.exists() and not lifecycle_output.exists() and not packages.exists(), 'output_or_packages_already_exist')
    require(packages != REPO and REPO not in packages.parents, 'packages_must_be_outside_repository')
    run_id = uuid.uuid4().hex[:12]
    run_name = 'cvk-iosxe-svid-' + run_id
    domain = run_name + '.test'
    temporary = Path(tempfile.mkdtemp(prefix=run_name + '-'))
    os.chmod(temporary, 0o700)
    server, network = run_name + '-server', run_name + '-net'
    owned = []
    lab = None
    docker = lambda *a, **kw: command(['docker', *a], **kw)
    def server_cmd(*a, **kwargs):
        return docker('exec', server, '/opt/spire/bin/spire-server', *a, '-socketPath', '/run/server/api.sock', **kwargs)
    evidence = {'schema_version': 1, 'run_id': run_id, 'started_at': now().isoformat(),
        'scope': 'Disposable native IOS XE per-app SPIRE pilot; trusted runtime creator and CAF administrators remain in the TCB',
        'harness_sha256': hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
        'substrate_gate_sha256': hashlib.sha256(gate_bytes).hexdigest(), 'server_image': SERVER,
        'spire_version': '1.16.0', 'tests': {}, 'result': 'not_started', 'stage': 'prepare_issuer',
        'limitations': ['Per-app Unix UID selector with independently bootstrapped parents; no Docker selector or remote process attestation claim.',
            'Process launcher NNP is inherited by the agent; this is not a platform-wide arbitrary-workload NNP policy.',
            'Withdrawal checks new Workload API issuance, not revocation of existing certificates or long-lived TLS sessions.',
            'No application TLS enforcement or TAM-based agent enrollment is tested.']}
    try:
        engine = json.loads(docker('version', '--format', '{{json .Server}}').stdout)
        require(engine.get('Os') == 'linux' and engine.get('Arch') == 'arm64', 'pinned_issuer_requires_linux_arm64_engine')
        docker('pull', SERVER, timeout=180)
        require(not docker('container', 'ls', '-a', '--filter', 'name=^/' + server + '$', '--format', '{{.Names}}').stdout.strip(), 'issuer_name_collision')
        require(not docker('network', 'ls', '--filter', 'name=^' + network + '$', '--format', '{{.Name}}').stdout.strip(), 'network_name_collision')
        owned.append(('network', network))
        docker('network', 'create', '--driver', 'bridge', '--label', LABEL + '=' + run_name, network)
        config = temporary / 'server.conf'
        config.write_text(f'''server {{
 bind_address = "0.0.0.0"
 bind_port = "8081"
 trust_domain = "{domain}"
 data_dir = "/run/server/data"
 socket_path = "/run/server/api.sock"
 default_x509_svid_ttl = "60s"
 ca_ttl = "1h"
 log_level = "ERROR"
}}
plugins {{
 DataStore "sql" {{ plugin_data {{ database_type = "sqlite3" connection_string = "/run/server/store.sqlite3" }} }}
 KeyManager "memory" {{ plugin_data {{}} }}
 NodeAttestor "join_token" {{ plugin_data {{}} }}
}}
''')
        os.chmod(config, 0o644)
        owned.append(('container', server))
        docker('run', '-d', '--name', server, '--label', LABEL + '=' + run_name, '--network', network,
            '--publish', BIND + '::8081/tcp', '--log-driver', 'none', '--read-only', '--cap-drop', 'ALL',
            '--security-opt', 'no-new-privileges', '--tmpfs', '/run/server:rw,mode=0700,uid=1000,gid=1000',
            '--mount', f'type=bind,src={config},dst=/config/server.conf,readonly', SERVER, '-config', '/config/server.conf')
        ports = json.loads(docker('inspect', server, '--format', '{{json .NetworkSettings.Ports}}').stdout)
        bindings = ports.get('8081/tcp')
        require(set(ports) == {'8081/tcp'} and isinstance(bindings, list) and len(bindings) == 1
                and bindings[0].get('HostIp') == BIND, 'issuer_publish_scope_not_exact')
        port = int(bindings[0]['HostPort'])
        require(1 <= port <= 65535, 'issuer_port_invalid')
        networks = json.loads(docker('inspect', server, '--format', '{{json .NetworkSettings.Networks}}').stdout)
        require(set(networks) == {network}, 'issuer_network_scope_not_exact')
        evidence['issuer_listener'] = {'host_ip': BIND, 'host_port': port, 'container_port': 8081}
        for _ in range(30):
            if server_cmd('healthcheck', check=False).returncode == 0:
                break
            time.sleep(1)
        else:
            raise ProbeError('issuer_readiness_timeout')
        version = docker('exec', server, '/opt/spire/bin/spire-server', '--version')
        require((version.stdout + version.stderr).strip() == '1.16.0', 'issuer_version_mismatch')
        bundle = temporary / 'bundle.pem'
        bundle.write_text(server_cmd('bundle', 'show', '-format', 'pem').stdout)
        evidence['stage'] = 'build_packages'
        command([sys.executable, str(HERE / 'build_svid_packages.py'), '--output-dir', str(packages),
            '--agent-binary', str(args.agent_binary), '--public-bundle', str(bundle), '--server-ip', BIND,
            '--server-port', str(port), '--trust-domain', domain, '--bootstrap-file', '/data/join.token',
            '--run-id', run_id, '--go', str(args.go)], timeout=240)
        lab = lifecycle_factory(packages, connection, BIND, gate, lifecycle_output)
        # This context prepares BOTH apps fully before the first token exists.
        evidence['stage'] = 'activate_apps'
        with lab:
            exercise_issuance(lab, server_cmd, evidence, domain, run_id)
        evidence['result'] = 'pass' if all(evidence['tests'].values()) else 'failed_assertions'
        evidence['stage'] = 'completed'
    except BaseException as error:
        evidence['result'] = 'experiment_error'
        evidence['error_category'] = ('ProbeError' if isinstance(error, ProbeError) else
            'external_command_error' if isinstance(error, reference.ExperimentError) else 'unexpected_error')
        evidence['error_code'] = str(error) if isinstance(error, ProbeError) and str(error) in FAILURE_CODES else 'details_suppressed'
    finally:
        # Context cleanup completes or records retained app resources BEFORE
        # destroying the issuer. Removing its tmpfs also invalidates unused tokens.
        device_clean = lab is None or lab.evidence.get('cleanup_completed') is True
        evidence['device_cleanup_completed'] = device_clean
        evidence['issuer_cleanup_completed'] = cleanup_docker(docker, owned, run_name)
        try:
            shutil.rmtree(temporary)
            evidence['temporary_directory_removed'] = not temporary.exists()
        except Exception:
            evidence['temporary_directory_removed'] = False
        evidence['cleanup_completed'] = device_clean and evidence['issuer_cleanup_completed'] and evidence['temporary_directory_removed']
        evidence['completed_at'] = now().isoformat()
        evidence['public_packages_directory'] = str(packages)
        if lifecycle_output.exists():
            evidence['lifecycle_evidence_sha256'] = hashlib.sha256(lifecycle_output.read_bytes()).hexdigest()
        output.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        descriptor = os.open(output, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        with os.fdopen(descriptor, 'w') as stream:
            json.dump(evidence, stream, indent=2)
            stream.write('\n')
        print(json.dumps({'result': evidence['result'], 'cleanup_completed': evidence['cleanup_completed'], 'evidence': str(output)}), flush=True)
    return 0 if evidence['result'] == 'pass' and evidence['cleanup_completed'] else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--substrate-gate', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--packages-dir', type=Path, required=True)
    parser.add_argument('--agent-binary', type=Path, required=True)
    parser.add_argument('--go', type=Path, required=True)
    parser.add_argument('--bind-address', default=BIND, choices=[BIND])
    args = parser.parse_args()
    private = sys.stdin.buffer.read(MAX_CONNECTION_BYTES + 1)
    require(0 < len(private) <= MAX_CONNECTION_BYTES, 'connection_input_size_invalid')
    connection = json.loads(private)
    private = None
    require(isinstance(connection, dict), 'connection_input_invalid')
    return run(args, connection)


if __name__ == '__main__':
    raise SystemExit(main())
