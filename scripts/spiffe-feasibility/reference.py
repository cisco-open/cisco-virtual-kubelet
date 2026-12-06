#!/usr/bin/env python3
"""Disposable SPIRE reference; prints/persists sanitized evidence only.

Requires Docker Desktop/Linux Docker and Go. Does not connect to Cisco devices.
The agent with host PID/cgroup/runtime access is part of the trusted computing base.
"""
import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import uuid

AGENT = 'ghcr.io/spiffe/spire-agent@sha256:095d14bfdcd81388d2ca443e7f7be3584a23b5cef09008b1872ac2645d9e0cbc'
SERVER = 'ghcr.io/spiffe/spire-server@sha256:8deb76f389ce5dcdcc3dd2feba014c382459764a6727699acd2445d89d527f98'
DOMAIN = 'cvk-reference.test'

class ExperimentError(Exception):
    """An intentional, credential-free diagnostic message."""

def command(args, check=True, **kwargs):
    kwargs.setdefault('timeout', 30)
    try:
        p = subprocess.run(args, text=True, capture_output=True, **kwargs)
    except subprocess.TimeoutExpired:
        raise ExperimentError('External command timed out; command/output suppressed') from None
    if check and p.returncode:
        # Never echo command/output: administrative output can contain enrollment material.
        raise ExperimentError(f'{Path(args[0]).name} {args[1]} command failed (exit {p.returncode})')
    return p

def error_details(exc):
    return {'error_category': type(exc).__name__, 'error': str(exc) if isinstance(exc, ExperimentError)
            else 'Unexpected harness error; raw exception suppressed'}

def cleanup_created(docker, containers, resources):
    removed = True
    operations = [('rm', '-f', name) for name in reversed(containers)]
    operations += [(resource, 'rm', name) for resource, name in reversed(resources)]
    for operation in operations:
        try:
            result = docker(*operation, check=False, timeout=15)
            missing = 'no such' in result.stderr.lower() or 'not found' in result.stderr.lower()
            removed = (result.returncode == 0 or missing) and removed
        except Exception:
            # Continue cleaning our other resources without serializing exception text.
            removed = False
    return removed

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    run = 'cvk-spiffe-' + uuid.uuid4().hex[:12]
    tmp = Path(tempfile.mkdtemp(prefix=run + '-'))
    os.chmod(tmp, 0o700)
    containers = []
    created_resources = []
    network, volume, image = run + '-net', run + '-socket', run + '-probe:local'
    evidence = {'schema_version': 1, 'run_id': run, 'started_at': dt.datetime.now(dt.timezone.utc).isoformat(),
        'scope': 'Disposable Docker Desktop Linux reference; no Cisco device contacted; not physical-device qualification.',
        'spire_version': '1.16.0', 'spire_commit': '872c1d55b4d5ac7fc1bf05f0760f2ca740ab37aa',
        'release_published_at': '2026-11-05T18:37:05Z',
        'sources': ['https://github.com/spiffe/spire/releases/tag/v1.16.0',
            'https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_agent_workloadattestor_docker.md',
            'https://github.com/spiffe/spire/blob/v1.16.0/doc/plugin_agent_workloadattestor_unix.md'],
        'images': {'agent': AGENT, 'server': SERVER},
        'probe_sdk': {'module': 'github.com/spiffe/go-spiffe/v2', 'version': 'v2.10.0',
            'release': 'https://github.com/spiffe/go-spiffe/releases/tag/v2.10.0',
            'commit': '5abbbd987c15ac4371e4c5c9e0f4abcc34864aec',
            'published_at': '2026-11-27T17:17:41Z', 'go': '1.26.11'},
        'image_verification': 'Official GHCR platform manifests pinned by digest; binary --version checked. No cosign verification claim.',
        'tests': {}, 'limitations': []}
    docker = lambda *a, **kw: command(['docker', *a], **kw)
    server_name, agent_name = run + '-server', run + '-agent'
    def server(*a):
        return docker('exec', server_name, '/opt/spire/bin/spire-server', *a, '-socketPath', '/run/server/api.sock')
    def probe(name):
        p = docker('exec', name, '/probe', 'fetch', check=False)
        if not p.stdout.strip():
            return {'status': 'probe_error', 'exit_code': p.returncode}
        return json.loads(p.stdout)
    def launch(role, uid, label):
        name = run + '-' + role
        # A failed start may leave a created container, so record the attempted name first.
        containers.append(name)
        docker('run', '-d', '--name', name, '--label', 'cvk.spiffe.experiment=' + run,
            '--label', 'cvk.spiffe.instance=' + label, '--network', 'none', '--user', f'{uid}:{uid}',
            '--cap-drop', 'ALL', '--security-opt', 'no-new-privileges', '--read-only',
            '--mount', f'type=volume,src={volume},dst=/workload,readonly', image_digest)
        return name
    def identities(result):
        return [v['spiffe_id'] for v in result.get('identities', [])]
    def sample_rss():
        # Only numeric RSS is requested: process arguments can contain enrollment material.
        samples = evidence.setdefault('memory_samples', [])
        sample = {'elapsed_seconds': round(time.monotonic() - started, 3), 'process_rss_kib': {}}
        for role, name in [('server', server_name), ('agent', agent_name), ('a', run + '-a'), ('b', run + '-b')]:
            result = docker('top', name, '-eo', 'pid,rss', check=False)
            rows = [line.split() for line in result.stdout.splitlines()]
            values = [int(row[1]) for row in rows if len(row) == 2 and row[0].isdigit() and row[1].isdigit()]
            if result.returncode == 0 and values:
                sample['process_rss_kib'][role] = sum(values)
        samples.append(sample)
    started = time.monotonic()
    try:
        engine = json.loads(docker('version', '--format', '{{json .Server}}').stdout)
        evidence['engine'] = {k: engine[k] for k in ['Version', 'Os', 'Arch']}
        evidence['engine']['kernel'] = engine['Components'][0]['Details']['KernelVersion']
        if engine['Arch'] != 'arm64':
            raise ExperimentError('This pinned reference recipe currently requires a Linux ARM64 Docker engine')
        for ref, binary in [(AGENT, 'spire-agent'), (SERVER, 'spire-server')]:
            docker('pull', ref, timeout=180)
            version_result = docker('run', '--rm', '--entrypoint', '/opt/spire/bin/' + binary, ref, '--version')
            version = (version_result.stdout + version_result.stderr).strip()
            if version != '1.16.0': raise ExperimentError('SPIRE binary version mismatch')
        client_dir = Path(__file__).resolve().parent / 'reference-client'
        env = os.environ.copy()
        env.update({'GOTOOLCHAIN': 'auto', 'CGO_ENABLED': '0', 'GOOS': 'linux', 'GOARCH': 'arm64'})
        command(['go', 'build', '-trimpath', '-o', str(tmp / 'probe'), '.'], cwd=client_dir, env=env, timeout=240)
        (tmp / 'Dockerfile').write_text('FROM scratch\nCOPY probe /probe\nENTRYPOINT ["/probe","idle"]\n')
        created_resources.append(('image', image))
        docker('build', '-q', '-t', image, str(tmp), timeout=180)
        image_digest = docker('image', 'inspect', image, '--format', '{{.Id}}').stdout.strip()
        evidence['probe_image_config_digest'] = image_digest
        created_resources.append(('network', network))
        docker('network', 'create', '--internal', '--label', 'cvk.spiffe.experiment=' + run, network)
        created_resources.append(('volume', volume))
        docker('volume', 'create', '--label', 'cvk.spiffe.experiment=' + run, volume)
        server_config = '''server {
 bind_address = "0.0.0.0"
 bind_port = "8081"
 trust_domain = "cvk-reference.test"
 data_dir = "/run/server/data"
 socket_path = "/run/server/api.sock"
 default_x509_svid_ttl = "60s"
 ca_ttl = "1h"
 log_level = "WARN"
}
plugins {
 DataStore "sql" { plugin_data { database_type = "sqlite3" connection_string = "/run/server/store.sqlite3" } }
 KeyManager "memory" { plugin_data {} }
 NodeAttestor "join_token" { plugin_data {} }
}
'''
        (tmp / 'server.conf').write_text(server_config)
        os.chmod(tmp / 'server.conf', 0o644)
        containers.append(server_name)
        docker('run', '-d', '--name', server_name, '--label', 'cvk.spiffe.experiment=' + run, '--network', network,
            '--read-only', '--tmpfs', '/run/server:rw,mode=0700,uid=1000,gid=1000',
            '--mount', f'type=bind,src={tmp / "server.conf"},dst=/config/server.conf,readonly', SERVER,
            '-config', '/config/server.conf')
        for _ in range(30):
            p = docker('exec', server_name, '/opt/spire/bin/spire-server', 'healthcheck', '-socketPath', '/run/server/api.sock', check=False)
            if p.returncode == 0: break
            time.sleep(1)
        else: raise ExperimentError('SPIRE server failed to become ready')
        parent = 'spiffe://' + DOMAIN + '/host/reference'
        token_output = json.loads(server('token', 'generate', '-spiffeID', parent, '-ttl', '120', '-output', 'json').stdout)
        token = token_output['value']
        (tmp / 'join.token').write_text(token)
        os.chmod(tmp / 'join.token', 0o600)
        (tmp / 'bundle.pem').write_text(server('bundle', 'show', '-format', 'pem').stdout)
        agent_config = f'''agent {{
 data_dir = "/run/agent/data"
 server_address = "{server_name}"
 server_port = "8081"
 trust_domain = "{DOMAIN}"
 trust_bundle_path = "/config/bundle.pem"
 socket_path = "/workload/agent.sock"
 log_level = "WARN"
}}
plugins {{
 KeyManager "memory" {{ plugin_data {{}} }}
 NodeAttestor "join_token" {{ plugin_data {{}} }}
 WorkloadAttestor "docker" {{ plugin_data {{}} }}
 WorkloadAttestor "unix" {{ plugin_data {{}} }}
}}
'''
        (tmp / 'agent.conf').write_text(agent_config)
        validation = docker('run', '--rm', '--mount', f'type=bind,src={tmp / "agent.conf"},dst=/config/agent.conf,readonly', '--entrypoint', '/opt/spire/bin/spire-agent', AGENT, 'validate', '-config', '/config/agent.conf', check=False)
        if validation.returncode:
            raise ExperimentError('Credential-free agent configuration validation failed')
        containers.append(agent_name)
        docker('run', '-d', '--name', agent_name, '--label', 'cvk.spiffe.experiment=' + run, '--network', network,
            '--pid', 'host', '--cgroupns', 'host', '--read-only', '--tmpfs', '/run/agent:rw,mode=0700', '--tmpfs', '/tmp:rw,mode=1777',
            '--mount', 'type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock,readonly',
            '--mount', f'type=volume,src={volume},dst=/workload',
            '--mount', f'type=bind,src={tmp},dst=/config,readonly', AGENT,
            '-config', '/config/agent.conf', '-joinTokenFile', '/config/join.token')
        print(json.dumps({'stage': 'server_and_agent_started', 'run_id': run}), flush=True)
        a, b = launch('a', 10001, 'instance-a'), launch('b', 10002, 'instance-b')
        entries = {}
        for who, uid in [('a', 10001), ('b', 10002)]:
            entry_id = str(uuid.uuid4())
            server('entry', 'create', '-entryID', entry_id, '-parentID', parent,
                '-spiffeID', 'spiffe://' + DOMAIN + '/workload/' + who, '-x509SVIDTTL', '60',
                '-selector', 'unix:uid:' + str(uid), '-selector', 'docker:label:cvk.spiffe.instance:instance-' + who,
                '-selector', 'docker:image_config_digest:' + image_digest, '-output', 'json')
            entries[who] = entry_id
        evidence['registration_ids'] = entries
        evidence['selectors'] = {'a': ['unix:uid:10001', 'docker:label:cvk.spiffe.instance:instance-a', 'docker:image_config_digest:' + image_digest],
                                 'b': ['unix:uid:10002', 'docker:label:cvk.spiffe.instance:instance-b', 'docker:image_config_digest:' + image_digest]}
        for _ in range(10):
            ar, br = probe(a), probe(b)
            if ar['status'] == br['status'] == 'ok': break
            time.sleep(2)
        else:
            evidence['initial_probe_results'] = {'a': ar, 'b': br}
            # Keep sanitized diagnostics only: exit state, not logs containing agent enrollment identity.
            evidence['container_states'] = {n.rsplit('-', 1)[-1]: json.loads(docker('inspect', n, '--format', '{{json .State}}').stdout)['Status'] for n in [server_name, agent_name]}
            raise ExperimentError('Workload attestation did not yield identities before timeout')
        evidence['initial'] = {'a': ar, 'b': br}
        expected_a, expected_b = 'spiffe://' + DOMAIN + '/workload/a', 'spiffe://' + DOMAIN + '/workload/b'
        evidence['tests']['a_gets_only_a'] = identities(ar) == [expected_a]
        evidence['tests']['b_gets_only_b_not_a'] = identities(br) == [expected_b]
        evidence['tests']['distinct_instance_keys'] = ar['identities'][0]['public_key_sha256'] != br['identities'][0]['public_key_sha256']
        evidence['tests']['keys_match_certificates'] = all(x['key_matches_certificate'] for r in [ar, br] for x in r['identities'])
        for who in [a, b]:
            inspection = json.loads(docker('inspect', who).stdout)[0]
            evidence['tests'][who.rsplit('-', 1)[-1] + '_no_runtime_or_credential_mounts'] = all(m['Destination'] == '/workload' for m in inspection['Mounts']) and inspection['HostConfig']['PidMode'] != 'host' and inspection['HostConfig']['Privileged'] is False
            evidence['tests'][who.rsplit('-', 1)[-1] + '_immutable_image_binding'] = inspection['Config']['Image'] == inspection['Image'] == image_digest
        evidence['limitations'].append('SPIRE 1.16 Docker image_config_digest inspects Config.Image rather than the running Image field. This recipe launches by immutable image ID and verifies both fields; a mutable-tag launch is not qualified.')
        copied = launch('copied-label', 10002, 'instance-a')
        copied_result = probe(copied)
        evidence['copied_label'] = copied_result
        evidence['tests']['copied_a_label_with_b_uid_denied'] = copied_result.get('grpc_code') == 'PermissionDenied'
        # Deliberately model the trusted Docker creator's stronger authority.
        creator = launch('creator-forgery', 10001, 'instance-a')
        creator_result = probe(creator)
        evidence['trusted_creator_forgery'] = creator_result
        evidence['tests']['trusted_runtime_creator_can_impersonate_observed'] = identities(creator_result) == [expected_a]
        evidence['limitations'].append('A Docker creator who assigns both UID and labels can match the same entry and receive its key. Runtime creation authority is trusted; selectors do not independently prove a unique container ID.')
        print(json.dumps({'stage': 'isolation_checks_complete', 'tests': evidence['tests']}), flush=True)
        sample_rss()
        seen = {ar['identities'][0]['certificate_sha256']: ar['identities'][0]}
        until = time.monotonic() + 180
        while time.monotonic() < until and len(seen) < 4:
            result = probe(a)
            if identities(result) == [expected_a]:
                item = result['identities'][0]
                seen[item['certificate_sha256']] = item
            sample_rss()
            time.sleep(5)
        evidence['rotation_observations'] = list(seen.values())
        evidence['tests']['three_successive_certificate_rotations'] = len(seen) >= 4
        evidence['tests']['three_successive_key_rotations'] = len({v['public_key_sha256'] for v in seen.values()}) >= 4
        print(json.dumps({'stage': 'rotation_checks_complete', 'distinct_certificates': len(seen)}), flush=True)
        server('entry', 'delete', '-entryID', entries['a'], '-output', 'json')
        deletion_start = time.monotonic()
        while time.monotonic() - deletion_start < 30:
            deleted = probe(a)
            if deleted.get('grpc_code') == 'PermissionDenied': break
            time.sleep(1)
        evidence['deleted_a_fetch'] = deleted
        evidence['deletion_denial_seconds'] = round(time.monotonic() - deletion_start, 3)
        evidence['tests']['deleted_registration_stops_new_fetch'] = deleted.get('grpc_code') == 'PermissionDenied'
        evidence['tests']['sibling_b_unaffected_by_deletion'] = identities(probe(b)) == [expected_b]
        samples = evidence['memory_samples']
        evidence['memory_summary'] = {role: {'last_process_rss_kib': samples[-1]['process_rss_kib'].get(role),
            'observed_max_process_rss_kib': max((s['process_rss_kib'][role] for s in samples if role in s['process_rss_kib']), default=None)}
            for role in ['server', 'agent', 'a', 'b']}
        evidence['limitations'].append('Memory samples are sums of process RSS reported by docker top, not guaranteed peak RSS or a physical-device budget. Idle probe containers do not model an application workload or transient fetch-process peaks.')
        evidence['limitations'].append('Deleting a registration prevents subsequent issuance/fetch after propagation; previously issued certificates and sessions are not retroactively revoked. Issuer trust rollover, stream withdrawal, reboot and physical platform enforcement remain unqualified.')
        evidence['result'] = 'pass' if all(evidence['tests'].values()) else 'failed_assertions'
    except Exception as exc:
        evidence['result'] = 'experiment_error'
        evidence.update(error_details(exc))
        diagnostics = {}
        for role, name in [('server', server_name), ('agent', agent_name)]:
            try:
                logs = docker('logs', name, check=False, timeout=10)
            except Exception:
                diagnostics[role] = {'diagnostic_unavailable': True}
                continue
            content = (logs.stdout + logs.stderr).lower()
            diagnostics[role] = {label: needle in content for label, needle in {
                'readonly_filesystem': 'read-only file system', 'permission_denied': 'permission denied',
                'configuration_error': 'configuration', 'join_token_error': 'join token',
                'connection_refused': 'connection refused', 'cgroup_error': 'cgroup',
                'bundle_error': 'bundle', 'docker_api_error': 'docker',
                'missing_file': 'no such file or directory', 'attestation_error': 'attest',
            }.items()}
        evidence['allowlisted_diagnostic_flags'] = diagnostics
    finally:
        removed = cleanup_created(docker, containers, created_resources)
        try:
            shutil.rmtree(tmp)
        except OSError:
            removed = False
        evidence['cleanup_completed'] = removed
        evidence['completed_at'] = dt.datetime.now(dt.timezone.utc).isoformat()
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(json.dumps(evidence, indent=2) + '\n')
        print(json.dumps({'result': evidence['result'], 'cleanup_completed': removed, 'evidence': str(args.output)}), flush=True)
    return 0 if evidence['result'] == 'pass' and evidence['cleanup_completed'] else 1

if __name__ == '__main__':
    raise SystemExit(main())
