#!/usr/bin/env python3
"""Off-device two-agent resource/parent-scoping test; never connects to Cisco.

This is not an IOx deployment recipe. Docker supplies the network and NNP;
CAF private bootstrap, guest DHCP and an on-device guarded launcher are gates.
Only fingerprints and bounded resource observations are retained.
"""
import argparse
import datetime as dt
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import tarfile
import time
import uuid

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('reference', HERE / 'reference.py')
reference = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reference)
AGENT = 'ghcr.io/spiffe/spire-agent@sha256:c50310c6a48796185a22e80b4575e0c50904ca401a855abe6d62f2e1b03ec8ac'
SERVER = reference.SERVER
DOMAIN = 'cvk-per-app.test'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--guarded', action='store_true', help='Use the pilot launcher without Docker-supplied NNP')
    parser.add_argument('--guard-smoke', action='store_true', help='Guard/agent-status smoke only; no rotation assertions')
    args = parser.parse_args()
    if args.guard_smoke and not args.guarded: parser.error('--guard-smoke requires --guarded')
    run = 'cvk-per-app-' + uuid.uuid4().hex[:10]
    temp = Path(tempfile.mkdtemp(prefix=run + '-'))
    os.chmod(temp, 0o700)
    containers, resources = [], []
    server, network, image = run + '-server', run + '-net', run + '-probe:local'
    evidence = {'run_id': run, 'started_at': dt.datetime.now(dt.timezone.utc).isoformat(),
        'scope': 'Off-device Linux/amd64 per-app SPIRE agents under Docker limits; not IOS XE, DHCP, CAF delivery or TAM qualification',
        'images': {'agent': AGENT, 'server': SERVER}, 'spire_version': '1.16.0',
        'guarded_launcher': args.guarded,
        'rotation_qualification': not args.guard_smoke,
        'limits_per_app': {'memory_bytes': 134217728, 'swap_disabled': True, 'cpus': 1, 'pids': 64,
            'gomemlimit': '64MiB', 'gomaxprocs': '1'},
        'tests': {}, 'samples': [], 'result': 'not_started'}
    docker = lambda *a, **kw: reference.command(['docker', *a], **kw)
    def server_cmd(*a):
        return docker('exec', server, '/opt/spire/bin/spire-server', *a, '-socketPath', '/run/server/api.sock')
    def fetch(name):
        command = ['/svid-fetch'] if args.guard_smoke else ['/probe', 'fetch']
        result = docker('exec', name, *command, check=False)
        return json.loads(result.stdout) if result.stdout.strip() else {'status': 'probe_error', 'exit_code': result.returncode}
    def ids(result):
        return [v['spiffe_id'] for v in result.get('identities', [])]
    def sample(names):
        observation = {'observed_at': dt.datetime.now(dt.timezone.utc).isoformat(), 'apps': {}}
        for role, name in names.items():
            state = json.loads(docker('inspect', name, '--format', '{{json .State}}').stdout)
            rss = docker('top', name, '-eo', 'pid,rss', check=False)
            rows = [line.split() for line in rss.stdout.splitlines()]
            values = [int(row[1]) for row in rows if len(row) == 2 and row[0].isdigit() and row[1].isdigit()]
            observation['apps'][role] = {'running': state['Running'], 'oom_killed': state['OOMKilled'],
                'sampled_process_rss_kib': sum(values) if values else None}
        evidence['samples'].append(observation)
    try:
        engine = json.loads(docker('version', '--format', '{{json .Server}}').stdout)
        evidence['engine'] = {key: engine[key] for key in ['Os', 'Arch', 'Version']}
        if engine['Os'] != 'linux' or engine['Arch'] != 'arm64':
            raise reference.ExperimentError('This pinned local server recipe requires a Linux ARM64 Docker engine')
        evidence['execution_note'] = 'Linux/amd64 app containers on Docker ARM64 emulation; resource results do not size the physical device'
        docker('pull', AGENT, timeout=180)
        docker('pull', SERVER, timeout=180)
        extract = run + '-extract'
        containers.append(extract)
        docker('create', '--name', extract, '--platform', 'linux/amd64', AGENT)
        docker('cp', extract + ':/opt/spire/bin/spire-agent', str(temp / 'spire-agent'))
        binary = (temp / 'spire-agent').read_bytes()
        evidence['agent_binary'] = {'size_bytes': len(binary), 'sha256': hashlib.sha256(binary).hexdigest()}
        env = os.environ.copy()
        env.update({'GOTOOLCHAIN': 'auto', 'CGO_ENABLED': '0', 'GOOS': 'linux', 'GOARCH': 'amd64'})
        reference.command(['go', 'build', '-trimpath', '-o', str(temp / 'probe'), '.'], cwd=HERE / 'reference-client', env=env, timeout=180)
        evidence['probe_binary'] = {'size_bytes': (temp / 'probe').stat().st_size, 'sha256': hashlib.sha256((temp / 'probe').read_bytes()).hexdigest()}
        with tarfile.open(temp / 'client.tar', mode='w') as archive:
            binary = (temp / 'probe').read_bytes()
            member = tarfile.TarInfo('probe')
            member.mode, member.size = 0o755, len(binary)
            archive.addfile(member, io.BytesIO(binary))
            for alias in ['svid-fetch', 'agent-status']:
                member = tarfile.TarInfo(alias)
                member.type, member.linkname, member.mode = tarfile.LNKTYPE, 'probe', 0o755
                archive.addfile(member)
        dockerfile = 'FROM scratch\nCOPY spire-agent /spire-agent\nADD client.tar /\n'
        if args.guarded:
            reference.command(['go', 'build', '-trimpath', '-o', str(temp / 'agent-launcher'), '.'], cwd=HERE / 'agent-launcher', env=env, timeout=180)
            evidence['launcher_binary_sha256'] = hashlib.sha256((temp / 'agent-launcher').read_bytes()).hexdigest()
            # Test-only fixed-path observer. It cannot read keys, tokens or logs.
            proof_source = '''package main
import("encoding/json";"io";"os";"strings")
func main(){ f,e:=os.Open("/proc/1/status"); if e!=nil { os.Exit(1) }; defer f.Close(); b,e:=io.ReadAll(io.LimitReader(f,65536)); if e!=nil { os.Exit(1) }; nnp:=false; for _,l:=range strings.Split(string(b),"\\n") { v:=strings.Fields(l); if len(v)==2 && v[0]=="NoNewPrivs:" { nnp=v[1]=="1" } }; exe,e:=os.Readlink("/proc/1/exe"); isAgent:=e==nil && exe=="/spire-agent"; isEmulator:=e==nil && (strings.Contains(exe,"rosetta") || strings.Contains(exe,"qemu")); c,e:=os.Open("/proc/1/cmdline"); command:=false; if e==nil { defer c.Close(); b,e:=io.ReadAll(io.LimitReader(c,4096)); if e==nil { for _,arg:=range strings.Split(string(b),"\\x00") { if arg=="/spire-agent" { command=true } } } }; json.NewEncoder(os.Stdout).Encode(map[string]bool{"pid1_nnp":nnp,"pid1_executable_is_agent":isAgent,"pid1_executable_is_emulator":isEmulator,"pid1_command_contains_agent":command}) }
'''
            (temp / 'nnp-proof.go').write_text(proof_source)
            reference.command(['go', 'build', '-trimpath', '-o', str(temp / 'nnp-proof'), str(temp / 'nnp-proof.go')], cwd=HERE / 'agent-launcher', env=env, timeout=180)
            evidence['nnp_observer_source_sha256'] = hashlib.sha256(proof_source.encode()).hexdigest()
            dockerfile += 'COPY agent-launcher /agent-launcher\nCOPY nnp-proof /nnp-proof\nENTRYPOINT ["/agent-launcher"]\n'
        else:
            dockerfile += 'ENTRYPOINT ["/spire-agent","run"]\n'
        (temp / 'Dockerfile').write_text(dockerfile)
        resources.append(('image', image))
        docker('build', '--platform', 'linux/amd64', '-q', '-t', image, str(temp), timeout=180)
        image_id = docker('image', 'inspect', image, '--format', '{{.Id}}').stdout.strip()
        evidence['app_image_config_digest'] = image_id
        version_container = run + '-agent-version'
        containers.append(version_container)
        version = docker('run', '--rm', '--name', version_container, '--platform', 'linux/amd64', '--entrypoint', '/spire-agent', image_id, '--version')
        evidence['tests']['agent_version_verified'] = (version.stdout + version.stderr).strip() == '1.16.0'
        resources.append(('network', network))
        docker('network', 'create', '--internal', '--label', 'cvk.spiffe.experiment=' + run, network)
        (temp / 'server.conf').write_text('''server {
 bind_address = "0.0.0.0"
 bind_port = "8081"
 trust_domain = "cvk-per-app.test"
 data_dir = "/run/server/data"
 socket_path = "/run/server/api.sock"
 default_x509_svid_ttl = "60s"
 ca_ttl = "1h"
 log_level = "ERROR"
}
plugins {
 DataStore "sql" { plugin_data { database_type = "sqlite3" connection_string = "/run/server/store.sqlite3" } }
 KeyManager "memory" { plugin_data {} }
 NodeAttestor "join_token" { plugin_data {} }
}
''')
        containers.append(server)
        docker('run', '-d', '--name', server, '--label', 'cvk.spiffe.experiment=' + run, '--network', network,
            '--read-only', '--tmpfs', '/run/server:rw,mode=0700,uid=1000,gid=1000',
            '--mount', f'type=bind,src={temp / "server.conf"},dst=/config/server.conf,readonly', SERVER, '-config', '/config/server.conf')
        for _ in range(30):
            result = docker('exec', server, '/opt/spire/bin/spire-server', 'healthcheck', '-socketPath', '/run/server/api.sock', check=False)
            if result.returncode == 0: break
            time.sleep(1)
        else: raise reference.ExperimentError('Server readiness timeout')
        bundle = server_cmd('bundle', 'show', '-format', 'pem').stdout
        apps, entries, initial = {}, {}, {}
        for role in ['a', 'b']:
            directory = temp / role
            directory.mkdir(mode=0o700)
            parent = 'spiffe://' + DOMAIN + '/instance/' + role
            token = json.loads(server_cmd('token', 'generate', '-spiffeID', parent, '-ttl', '120', '-output', 'json').stdout)['value']
            (directory / 'join.token').write_text(token)
            os.chmod(directory / 'join.token', 0o600)
            (directory / 'bundle.pem').write_text(bundle)
            (directory / 'agent.conf').write_text(f'''agent {{
 data_dir = "/workload/data"
 server_address = "{server}"
 server_port = "8081"
 trust_domain = "{DOMAIN}"
 trust_bundle_path = "/config/bundle.pem"
 socket_path = "{'/data/agent.sock' if args.guard_smoke else '/workload/agent.sock'}"
 log_level = "ERROR"
}}
plugins {{
 KeyManager "memory" {{ plugin_data {{}} }}
 NodeAttestor "join_token" {{ plugin_data {{}} }}
 WorkloadAttestor "unix" {{ plugin_data {{}} }}
}}
''')
            volume = run + '-' + role + '-data'
            resources.append(('volume', volume))
            docker('volume', 'create', '--label', 'cvk.spiffe.experiment=' + run, volume)
            entry = str(uuid.uuid4())
            server_cmd('entry', 'create', '-entryID', entry, '-parentID', parent, '-spiffeID', 'spiffe://' + DOMAIN + '/workload/' + role,
                '-selector', 'unix:uid:0', '-x509SVIDTTL', '60', '-output', 'json')
            entries[role] = entry
            name = run + '-' + role
            apps[role] = name
            containers.append(name)
            policy = [] if args.guarded else ['--security-opt', 'no-new-privileges']
            argv = ['--bootstrap-file', '/workload/join.token'] if args.guarded else ['-config', '/config/agent.conf', '-joinTokenFile', '/config/join.token']
            alias_mount = ['--mount', f'type=volume,src={volume},dst=/data'] if args.guard_smoke else []
            docker('create', '--name', name, '--label', 'cvk.spiffe.experiment=' + run, '--platform', 'linux/amd64', '--network', network,
                '--memory', '128m', '--memory-swap', '128m', '--cpus', '1', '--pids-limit', '64', '--read-only',
                '--cap-drop', 'NET_ADMIN', *policy, '--tmpfs', '/tmp:rw,size=16m,mode=1777',
                '-e', 'GOMEMLIMIT=64MiB', '-e', 'GOMAXPROCS=1',
                '--mount', f'type=bind,src={directory},dst=/config,readonly', '--mount', f'type=volume,src={volume},dst=/workload',
                *alias_mount,
                image_id, *argv)
            if args.guarded:
                # Docker's file-copy path can preserve the host user's UID.
                # Provision the test bootstrap explicitly as runtime UID0;
                # this is not a claim about CAF's ownership behavior.
                private_archive = io.BytesIO()
                with tarfile.open(fileobj=private_archive, mode='w') as archive:
                    member = tarfile.TarInfo('join.token')
                    token_bytes = token.encode()
                    member.size, member.uid, member.gid, member.mode = len(token_bytes), 0, 0, 0o600
                    archive.addfile(member, io.BytesIO(token_bytes))
                provisioned = subprocess.run(['docker', 'cp', '-', name + ':/workload'], input=private_archive.getvalue(), capture_output=True, timeout=15)
                if provisioned.returncode != 0: raise reference.ExperimentError('Private bootstrap provisioning failed')
                copied = subprocess.run(['docker', 'cp', name + ':/workload/join.token', '-'], capture_output=True, timeout=15)
                if copied.returncode != 0: raise reference.ExperimentError('Private bootstrap copy readback failed')
                with tarfile.open(fileobj=io.BytesIO(copied.stdout)) as archive:
                    evidence.setdefault('bootstrap_metadata', {})[role] = [
                        {'regular': member.isfile(), 'uid': member.uid, 'mode': oct(member.mode), 'size_bounded': 0 < member.size <= 4096}
                        for member in archive.getmembers()]
                (directory / 'join.token').unlink()
            docker('start', name)
            for _ in range(15):
                result = fetch(name)
                if ids(result) == ['spiffe://' + DOMAIN + '/workload/' + role]: break
                time.sleep(2)
            else:
                # Retain fixed categories only: raw SPIRE logs may contain a
                # token-derived agent identity and must never reach evidence.
                state = json.loads(docker('inspect', name, '--format', '{{json .State}}').stdout)
                diagnostic = {'running': state['Running'], 'exit_code': state['ExitCode'], 'oom_killed': state['OOMKilled'],
                    'client_status': result.get('status'), 'client_grpc_code': result.get('grpc_code'),
                    'client_guard_status': result.get('startup_guard', {}).get('status')}
                if args.guarded:
                    lines = docker('logs', name, check=False).stdout.splitlines()
                    for line in lines:
                        try: record = json.loads(line)
                        except ValueError: continue
                        if record.get('status') in ['invalid_private_bootstrap', 'guard_failed', 'guard_verified_exec_pending']:
                            diagnostic['launcher_status'] = record['status']
                            diagnostic['launcher_guard_status'] = record.get('startup_guard', {}).get('status')
                            if record.get('bootstrap_category') in ['stat_failed', 'not_regular', 'mode_not_0600', 'size_outside_bounds', 'owner_mismatch']:
                                diagnostic['bootstrap_category'] = record['bootstrap_category']
                evidence['enrollment_failure'] = diagnostic
                raise reference.ExperimentError('Per-app enrollment or fetch failed')
            initial[role] = result
            sample(apps)
            evidence['tests'][role + '_only_own_identity'] = ids(result) == ['spiffe://' + DOMAIN + '/workload/' + role]
            if args.guarded:
                observed = json.loads(docker('exec', name, '/nnp-proof').stdout)
                evidence.setdefault('agent_runtime_observations', {})[role] = observed
                evidence['tests'][role + '_agent_exec_inherits_nnp'] = observed['pid1_nnp'] and observed['pid1_command_contains_agent'] and (observed['pid1_executable_is_agent'] or observed['pid1_executable_is_emulator'])
                evidence['tests'][role + '_client_sets_own_nnp'] = result.get('startup_guard', {}).get('no_new_privileges') is True
                status_command = ['/agent-status'] if args.guard_smoke else ['/probe', 'agent-status']
                status_result = json.loads(docker('exec', name, *status_command).stdout)
                evidence.setdefault('agent_status', {})[role] = status_result
                pid1 = status_result.get('pid1', {})
                capability_sets = pid1.get('capabilities', {})
                evidence['tests'][role + '_bounded_agent_status'] = (
                    status_result.get('status') == 'inspection_completed' and
                    status_result.get('startup_guard', {}).get('no_new_privileges') is True and
                    pid1.get('status_read') == 'ok' and pid1.get('exe_read') == 'ok' and pid1.get('command_read') == 'ok' and
                    pid1.get('no_new_privileges') is True and pid1.get('uid') == 0 and pid1.get('command_contains_agent') is True and
                    all(capability_sets.get(key, {}).get(cap) is False for key in ['CapEff', 'CapPrm', 'CapBnd'] for cap in ['net_admin', 'sys_admin', 'sys_ptrace']))
                print(json.dumps({'stage': 'guard_observation', 'role': role, 'observation': observed}), flush=True)
        evidence['initial'] = initial
        evidence['registration_ids'] = entries
        evidence['tests']['different_keys_same_uid_separate_parents'] = initial['a']['identities'][0]['public_key_sha256'] != initial['b']['identities'][0]['public_key_sha256']
        print(json.dumps({'stage': 'two_per_app_agents_enrolled', 'run_id': run}), flush=True)
        seen = {role: {initial[role]['identities'][0]['certificate_sha256']: initial[role]['identities'][0]} for role in apps}
        until = time.monotonic() + 180
        while not args.guard_smoke and time.monotonic() < until and any(len(values) < 4 for values in seen.values()):
            for role, name in apps.items():
                result = fetch(name)
                if ids(result) != ['spiffe://' + DOMAIN + '/workload/' + role]:
                    raise reference.ExperimentError('Identity scope changed or fetch failed during rotation')
                item = result['identities'][0]
                seen[role][item['certificate_sha256']] = item
            sample(apps)
            time.sleep(5)
        evidence['rotations'] = {role: list(values.values()) for role, values in seen.items()}
        if not args.guard_smoke:
            evidence['tests']['both_agents_three_rotations'] = all(len(values) >= 4 for values in seen.values())
            evidence['tests']['both_agents_three_key_rotations'] = all(len({v['public_key_sha256'] for v in values.values()}) >= 4 for values in seen.values())
        evidence['tests']['all_observed_keys_match_certificates'] = all(v['key_matches_certificate'] for values in seen.values() for v in values.values())
        server_cmd('entry', 'delete', '-entryID', entries['a'], '-output', 'json')
        until = time.monotonic() + 30
        while time.monotonic() < until:
            denied = fetch(apps['a'])
            if denied.get('grpc_code') == 'PermissionDenied': break
            time.sleep(1)
        evidence['tests']['a_withdrawn_b_unaffected'] = denied.get('grpc_code') == 'PermissionDenied' and ids(fetch(apps['b'])) == ['spiffe://' + DOMAIN + '/workload/b']
        sample(apps)
        evidence['tests']['no_observed_oom_or_agent_exit'] = all(app['running'] and not app['oom_killed'] for observation in evidence['samples'] for app in observation['apps'].values())
        evidence['result'] = 'pass' if all(evidence['tests'].values()) else 'failed_assertions'
    except Exception as exc:
        evidence['result'] = 'experiment_error'
        evidence.update(reference.error_details(exc))
    finally:
        evidence['cleanup_completed'] = reference.cleanup_created(docker, containers, resources)
        shutil.rmtree(temp)
        evidence['completed_at'] = dt.datetime.now(dt.timezone.utc).isoformat()
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(json.dumps(evidence, indent=2) + '\n')
        print(json.dumps({'result': evidence['result'], 'cleanup_completed': evidence['cleanup_completed'], 'evidence': str(args.output)}), flush=True)
    return 0 if evidence['result'] == 'pass' and evidence['cleanup_completed'] else 1


if __name__ == '__main__':
    raise SystemExit(main())
