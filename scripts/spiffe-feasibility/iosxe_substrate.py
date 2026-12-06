#!/usr/bin/env python3
"""Bounded, opt-in IOS XE application-data probe; no issuer or product changes.

Connection JSON is read only from stdin. Raw SSH output is kept in memory.
Only newly owned applications/files are changed. Every exit attempts teardown.
"""
import argparse
import datetime
import hashlib
import http.server
import ipaddress
import json
import os
from pathlib import Path
import pty
import re
import select
import subprocess
import threading
import sys
import time


class ProbeError(Exception):
    """Fixed, credential-free failure category."""


PROMPT = re.compile(rb"(?:^|\r?\n)[A-Za-z0-9._-]+(?:\([^)]+\))?[#>] *$")


class CLI:
    def __init__(self, connection):
        ipaddress.ip_address(connection['Address'])
        if not re.fullmatch(r'[A-Za-z0-9_.-]+', connection['Username']):
            raise ProbeError('invalid_username')
        self.master, slave = pty.openpty()
        # Give ssh a controlling terminal for /dev/tty password input. A plain
        # inherited PTY fd is insufficient on macOS. The child execs immediately;
        # no Python preexec_fn runs after fork in the threaded origin process.
        self.process = subprocess.Popen([sys.executable, '-c',
            'import os,sys; os.login_tty(0); os.execvp("ssh", ["ssh", *sys.argv[1:]])',
            '-F', '/dev/null', '-tt', '-o', 'StrictHostKeyChecking=yes',
            '-o', 'UserKnownHostsFile=' + connection['KnownHostsFile'],
            '-o', 'GlobalKnownHostsFile=/dev/null', '-o', 'NumberOfPasswordPrompts=1',
            '-o', 'PreferredAuthentications=password', '-o', 'PubkeyAuthentication=no',
            '-o', 'ConnectTimeout=10', connection['Username'] + '@' + connection['Address']],
            stdin=slave, stdout=slave, stderr=slave, close_fds=True)
        os.close(slave)
        try:
            self.read(re.compile(rb'(?i)password: *$'), 20)
            os.write(self.master, (connection['Password'] + '\n').encode())
            self.read(PROMPT, 20)
            self.cmd('terminal length 0')
            self.cmd('terminal width 511')
        except Exception:
            self.close()
            raise

    def read(self, pattern, timeout, copy=False):
        data = b''
        until = time.monotonic() + timeout
        answered = False
        while time.monotonic() < until:
            if not select.select([self.master], [], [], min(1, max(0, until-time.monotonic())))[0]:
                continue
            try:
                chunk = os.read(self.master, 65536)
            except OSError:
                raise ProbeError('ssh_connection_closed') from None
            if not chunk:
                raise ProbeError('ssh_connection_closed')
            data += chunk
            if len(data) > 1024*1024:
                raise ProbeError('ssh_output_bound')
            if copy and not answered and re.search(rb'Destination filename[^\r\n]*\? *$', data):
                os.write(self.master, b'\n')
                answered = True
            if pattern.search(data.rstrip(b'\r\n')):
                return data.decode(errors='replace').replace('\r', '')
        raise ProbeError('ssh_operation_timeout')

    def cmd(self, command, timeout=30, copy=False):
        os.write(self.master, (command + '\n').encode())
        text = self.read(PROMPT, timeout, copy=copy)
        lines = text.splitlines()
        if lines and lines[0].strip() == command:
            lines = lines[1:]
        if lines and re.fullmatch(r'[A-Za-z0-9._-]+(?:\([^)]+\))?[#>] *', lines[-1]):
            lines = lines[:-1]
        return '\n'.join(lines).strip()

    def close(self):
        # Closing the PTY delivers hangup even if ssh is awaiting input. Child
        # reaping is best-effort and must not skip device ownership cleanup.
        try:
            os.close(self.master)
        except OSError:
            pass
        if self.process.poll() is None:
            self.process.kill()
            try:
                self.process.wait(timeout=2)
            except subprocess.TimeoutExpired:
                pass


def app_states(text):
    if not re.search(r'App\s+id\s+State', text, re.I):
        raise ProbeError('unrecognized_application_inventory')
    states = {}
    for line in text.splitlines():
        line = line.strip()
        if not line or re.fullmatch(r'[-\s]+', line) or re.fullmatch(r'App\s+id\s+State', line, re.I):
            continue
        match = re.fullmatch(r'([A-Za-z0-9_.-]{1,128})\s+(RUNNING|STOPPED|DEPLOYED|ACTIVATED|INSTALLING|ERROR|FAILED)', line)
        if not match:
            raise ProbeError('partial_application_inventory')
        states[match[1]] = match[2]
    return states


def resources(text):
    found = {}
    for name, unit, key in [('Memory', r'MB', 'available_memory_mb'), ('CPU', r'(?:%|Percentage)', 'available_cpu_percent')]:
        section = re.search(r'(?m)^' + name + r':((?:\n[ \t]+[^\n]*)+)', text)
        match = re.search(r'Available\s*:\s*(\d+)\s*\(' + unit + r'\)', section[1], re.I) if section else None
        if not match:
            raise ProbeError('unrecognized_resource_inventory')
        found[key] = int(match[1])
    return found


def no_file(text):
    return 'No such file' in text or 'No files' in text


def parse_probe(text):
    for line in text.splitlines():
        if line.startswith('{'):
            try:
                return json.loads(line)
            except ValueError:
                pass
    raise ProbeError('fixture_session_did_not_return_json')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--packages', type=Path, required=True)
    parser.add_argument('--bind-address', required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--confirm-disposable-fixtures', action='store_true', required=True)
    args = parser.parse_args()
    ipaddress.IPv4Address(args.bind_address)
    connection = json.load(__import__('sys').stdin)
    metadata = json.loads((args.packages / 'packages.json').read_text())
    if metadata.get('probe_process_restriction') != 'linux_all_threads_no_new_privs_verified':
        raise ProbeError('package_process_restriction_not_qualified')
    run = metadata['run_id']
    if not re.fullmatch(r'[a-f0-9]{8,16}', run):
        raise ProbeError('invalid_package_run_id')
    packages = {p['instance']: p for p in metadata['packages']}
    if set(packages) != {'a', 'b'}:
        raise ProbeError('invalid_package_roles')
    for role, package in packages.items():
        if package['app_id'] != f'spisub_{run}_{role}' or package['filename'] != f'cvk-spiffe-{run}-{role}.tar':
            raise ProbeError('invalid_package_names')
        if not re.fullmatch(r'[a-f0-9]{32}', package['challenge']):
            raise ProbeError('invalid_fixture_challenge')
    if metadata['data_root'] != '/data' or metadata['fixture'] != 'cvk-spiffe-probe-' + run:
        raise ProbeError('invalid_fixture_paths')
    evidence = {'run_id': run, 'started_at': datetime.datetime.now(datetime.timezone.utc).isoformat(),
                'scope': 'IOS XE private data/socket substrate only; no SPIFFE issuance or complete isolation claim',
                'harness_sha256': hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
                'profile_per_app': {'memory_mb': 128, 'cpu_units': 100, 'vcpu': 1},
                'events': [], 'observations': {}, 'result': 'not_started',
                'process_restriction': metadata['probe_process_restriction'],
                'restriction_scope': 'Probe process only; IOS XE rejects the Docker security-opt option'}
    files, attempts, owned_files = {}, [], []
    baseline = None
    cli = None
    origin = None
    phase = 'local_package_validation'
    uncertain = None
    def event(stage, **fields):
        evidence['events'].append({'stage': stage, **fields})
        print(json.dumps({'stage': stage, **fields}), flush=True)
    def states():
        return app_states(cli.cmd('show app-hosting list'))
    def wait_state(app, want):
        until = time.monotonic() + 90
        while time.monotonic() < until:
            state = states().get(app)
            if state == want:
                return
            if state in ('ERROR', 'FAILED'):
                raise ProbeError('owned_application_failed')
            time.sleep(2)
        raise ProbeError('owned_application_state_timeout')
    def terminal_response(reply):
        nonlocal uncertain
        if re.search(r'%\s*(?:Error|Invalid input|Incomplete command|Ambiguous)', reply):
            unsupported = re.search(r"Given option '([a-z-]{1,64})' is not supported", reply)
            # Only the owned, non-secret fixture's terminal activation error is
            # retained. No raw inventory, environment or authentication output.
            reason = re.search(r'%\s*Error:\s*App Activation error:([^\r\n]{1,512})', reply)
            evidence.setdefault('terminal_rejections', []).append({'stage': phase,
                'owned_fixture_activation_error': reason[1].strip() if reason else None,
                'unsupported_option': unsupported[1] if unsupported else None,
                'response_sha256': hashlib.sha256(reply.encode()).hexdigest()})
            uncertain = None
            raise ProbeError('device_rejected_operation')
    def checked(command):
        output = cli.cmd(command)
        if re.search(r'% (?:Invalid|Incomplete|Ambiguous|Error)', output):
            raise ProbeError('application_configuration_rejected')
        return output
    try:
        # Builder outputs are local, non-secret and immutable for this run.
        for role in ('a', 'b'):
            package = packages[role]
            body = (args.packages / package['filename']).read_bytes()
            if hashlib.sha512(body).hexdigest() != package['sha512'] or hashlib.sha256(body).hexdigest() != package['sha256']:
                raise ProbeError('local_archive_digest_mismatch')
            files[package['filename']] = body
            delivery = package['delivery']
            if delivery['filename'] != f'cvk-spiffe-{run}-{role}.challenge':
                raise ProbeError('invalid_delivery_filename')
            marker = (args.packages / delivery['filename']).read_bytes()
            if marker != (package['challenge'] + '\n').encode() or hashlib.sha512(marker).hexdigest() != delivery['sha512']:
                raise ProbeError('invalid_delivery_marker')
            files[delivery['filename']] = marker
        evidence['artifacts'] = {name: {'size_bytes': len(body), 'sha256': hashlib.sha256(body).hexdigest(),
                                      'sha512': hashlib.sha512(body).hexdigest()} for name, body in files.items()}
        class Origin(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                body = files.get(self.path.removeprefix('/'))
                if body is None:
                    self.send_error(404)
                    return
                self.send_response(200)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                try:
                    self.wfile.write(body)
                except (BrokenPipeError, ConnectionResetError):
                    # IOS may close a preliminary GET before requesting the full file.
                    pass
            def log_message(self, *_):
                pass
        origin = http.server.ThreadingHTTPServer((args.bind_address, 0), Origin)
        threading.Thread(target=origin.serve_forever, daemon=True).start()
        phase = 'verified_ssh_preflight'
        cli = CLI(connection)
        baseline = states()
        evidence['baseline_applications'] = {hashlib.sha256(k.encode()).hexdigest()[:12]: v for k, v in baseline.items()}
        initial = resources(cli.cmd('show app-hosting resource'))
        evidence['initial_resources'] = initial
        if initial['available_memory_mb'] < 384 or initial['available_cpu_percent'] < 6:
            raise ProbeError('insufficient_spare_resources_for_two_probes')
        infra = cli.cmd('show app-hosting infra')
        if 'CAF Health: Stable' not in infra:
            raise ProbeError('caf_not_stable')
        if 'App signature verification: disabled' not in infra:
            raise ProbeError('unsigned_fixture_not_admitted_by_existing_signature_policy')
        if any(packages[role]['app_id'] in baseline for role in ('a', 'b')):
            raise ProbeError('fixture_name_collision')
        for package in packages.values():
            if cli.cmd('show running-config | section ^app-hosting appid ' + package['app_id']).strip():
                raise ProbeError('fixture_configuration_not_proven_absent')
        attachment = cli.cmd('show interfaces AppGigabitEthernet1/0/1 | include line protocol')
        config = cli.cmd('show running-config interface AppGigabitEthernet1/0/1')
        if 'line protocol is up' not in attachment or 'switchport mode trunk' not in config:
            raise ProbeError('existing_application_trunk_not_qualified')
        evidence['existing_application_trunk_up'] = True
        event('preflight_passed', existing_application_count=len(baseline), **initial)
        for role in ('a', 'b'):
            package = packages[role]
            app = package['app_id']
            phase = role + '_artifact_transfer'
            for name in (package['filename'], package['delivery']['filename']):
                path = 'flash:' + name
                if not no_file(cli.cmd('dir ' + path)):
                    raise ProbeError('staging_file_not_proven_absent')
                owned_files.append(path)
                url = 'http://' + args.bind_address + ':' + str(origin.server_port) + '/' + name
                uncertain = ('copy', path)
                terminal_response(cli.cmd('copy ' + url + ' ' + path, timeout=180, copy=True))
                uncertain = None
                verified = cli.cmd('verify /sha512 ' + path, timeout=120)
                expected = evidence['artifacts'][name]['sha512']
                if not re.search(r'=\s*' + expected + r'\b', verified, re.I):
                    raise ProbeError('staged_fixture_checksum_not_verified')
            event(role + '_artifacts_verified')
            phase = role + '_install'
            if app in states() or cli.cmd('show running-config | section ^app-hosting appid ' + app).strip():
                raise ProbeError('fixture_ownership_changed_before_install')
            attempts.append(app)
            uncertain = ('install', app)
            event(role + '_installing')
            terminal_response(cli.cmd('app-hosting install appid ' + app + ' package flash:' + package['filename'], timeout=180))
            wait_state(app, 'DEPLOYED')
            uncertain = None
            phase = role + '_configuration'
            for command in ['configure terminal', 'app-hosting appid ' + app,
                            'app-resource profile custom', 'cpu 100', 'memory 128', 'vcpu 1', 'persist-disk 10', 'exit',
                            'app-resource docker', 'prepend-pkg-opts',
                            'run-opts 1 "--cap-drop=ALL -v $(APP_DATA):/data"',
                            'exit', 'app-vnic AppGigabitEthernet trunk', 'guest-interface 0', 'end']:
                checked(command)
            current = resources(cli.cmd('show app-hosting resource'))
            if current['available_memory_mb'] < (384 if role == 'a' else 256) or current['available_cpu_percent'] < 4:
                raise ProbeError('resource_admission_changed')
            if any(states().get(k) != v for k, v in baseline.items()):
                raise ProbeError('existing_application_state_changed')
            phase = role + '_activation'
            uncertain = ('activate', app)
            event(role + '_activating')
            terminal_response(cli.cmd('app-hosting activate appid ' + app, timeout=180))
            wait_state(app, 'ACTIVATED')
            uncertain = None
            phase = role + '_private_data_copy'
            uncertain = ('data_copy', app)
            copy_output = cli.cmd('app-hosting data appid ' + app + ' copy ' + package['delivery']['flash_path'] + ' delivery.challenge', timeout=60)
            terminal_response(copy_output)
            uncertain = None
            evidence['observations'][role + '_data_copy_reported_success'] = 'Successfully copied' in copy_output
            phase = role + '_start'
            uncertain = ('start', app)
            terminal_response(cli.cmd('app-hosting start appid ' + app, timeout=180))
            wait_state(app, 'RUNNING')
            uncertain = None
            after_start = resources(cli.cmd('show app-hosting resource'))
            if after_start['available_memory_mb'] < (256 if role == 'a' else 128) or after_start['available_cpu_percent'] < 3:
                raise ProbeError('post_start_resource_floor_failed')
            evidence['observations'][role + '_resources_after_start'] = after_start
            event(role + '_running')
        phase = 'application_substrate_observation'
        for role, sibling in [('a', 'b'), ('b', 'a')]:
            command = ('app-hosting connect appid ' + packages[role]['app_id'] + ' session /probe inspect '
                       '--root /data --fixture ' + metadata['fixture'] + ' --challenge ' + packages[role]['challenge'] +
                       ' --sibling-challenge ' + packages[sibling]['challenge'] + ' --delivery-check')
            evidence['observations'][role] = parse_probe(cli.cmd(command, timeout=45))
        observed = evidence['observations']
        assertions = {}
        delivery_paths = {}
        for role in ('a', 'b'):
            report = observed[role]
            runtime = report.get('runtime', {})
            guard = report.get('startup_guard', {})
            assertions[role + '_own_marker_and_socket_match'] = report.get('own_positive_control') is True
            assertions[role + '_sibling_challenge_absent_at_selected_paths'] = all(
                report.get(kind, {}).get('sibling_challenge_match') is False for kind in ('own_marker', 'own_socket'))
            assertions[role + '_process_no_new_privileges_verified'] = guard.get('status') == 'verified' and guard.get('all_go_threads') is True and runtime.get('NoNewPrivs') == 1
            assertions[role + '_capabilities_dropped'] = all(runtime.get(kind, {}).get('any_set') is False for kind in ('capeff', 'capprm', 'capbnd'))
            matches = [path for path, outcome in report.get('cli_copy_delivery_candidates', {}).items() if outcome.get('expected_challenge_match') is True and outcome.get('sibling_challenge_match') is False]
            delivery_paths[role] = matches
            assertions[role + '_copied_marker_recipient_matches'] = len(matches) == 1
        assertions['identical_paths_distinct_markers_and_sockets'] = all(
            observed['a'].get(kind, {}).get('observed_challenge_sha256') != observed['b'].get(kind, {}).get('observed_challenge_sha256') for kind in ('own_marker', 'own_socket'))
        for namespace in ('mnt', 'pid'):
            values = [observed[r].get('runtime', {}).get('namespaces', {}).get(namespace, {}).get('inode') for r in ('a', 'b')]
            assertions['distinct_' + namespace + '_namespaces'] = all(values) and values[0] != values[1]
        assertions['same_cli_copy_path_distinct_recipients'] = bool(delivery_paths['a']) and delivery_paths['a'] == delivery_paths['b']
        current_states = states()
        assertions['both_probes_remained_running'] = all(current_states.get(packages[r]['app_id']) == 'RUNNING' for r in ('a', 'b'))
        assertions['existing_application_states_preserved_during_probe'] = all(current_states.get(k) == v for k, v in baseline.items())
        evidence['assertions'] = assertions
        evidence['qualified_delivery_paths'] = delivery_paths
        evidence['result'] = 'selected_path_controls_passed' if all(assertions.values()) else 'failed_substrate_controls'
        event('both_application_observations_collected', result=evidence['result'])
    except Exception as error:
        evidence['result'] = 'blocked_or_failed'
        evidence['failure_stage'] = phase
        evidence['failure_category'] = str(error) if isinstance(error, ProbeError) else type(error).__name__
        event('probe_stopped', stage_name=phase, category=evidence['failure_category'])
    finally:
        cleanup_errors = []
        if origin:
            # Stop new transfers before resolving any uncertain remote operation.
            origin.shutdown()
            origin.server_close()
        if cli:
            cli.close()
            cli = None
        def fresh(command, timeout=30):
            session = CLI(connection)
            try:
                return session.cmd(command, timeout=timeout)
            finally:
                session.close()
        def fresh_states():
            return app_states(fresh('show app-hosting list'))
        def observe(app, wanted, timeout=90):
            until = time.monotonic() + timeout
            while time.monotonic() < until:
                state = fresh_states().get(app)
                if state in wanted:
                    return state
                time.sleep(2)
            raise ProbeError('owned_operation_not_settled')
        def transition(app, command, wanted):
            try:
                fresh(command, timeout=120)
            except ProbeError:
                # A lost reply is not a failed mutation. Observe on a new SSH
                # session; never reuse an ambiguous transcript or blindly retry.
                pass
            return observe(app, wanted)
        unsettled = False
        if uncertain:
            evidence['uncertain_operation'] = {'kind': uncertain[0], 'owned_target': uncertain[1]}
            try:
                if uncertain[0] == 'install':
                    # Absence immediately after a timeout is not proof of failure.
                    observe(uncertain[1], {'DEPLOYED', 'ACTIVATED', 'RUNNING', 'STOPPED'}, timeout=120)
                elif uncertain[0] == 'activate':
                    observe(uncertain[1], {'ACTIVATED', 'RUNNING'}, timeout=120)
                elif uncertain[0] == 'start':
                    observe(uncertain[1], {'RUNNING'}, timeout=120)
                else:
                    # A copy with an unknown terminal state may still hold the
                    # staging path. Leave the owned file for explicit recovery.
                    raise ProbeError('copy_completion_unknown')
            except Exception:
                unsettled = True
                cleanup_errors.append('remote_operation_unsettled')
        if (attempts or owned_files) and not unsettled:
            for app in reversed(attempts):
                try:
                    state = fresh_states().get(app)
                    if state == 'RUNNING':
                        state = transition(app, 'app-hosting stop appid ' + app, {'STOPPED', 'ACTIVATED'})
                    if state in ('STOPPED', 'ACTIVATED'):
                        state = transition(app, 'app-hosting deactivate appid ' + app, {'DEPLOYED'})
                    if state == 'DEPLOYED':
                        state = transition(app, 'app-hosting uninstall appid ' + app, {None})
                    if state is not None:
                        raise ProbeError('owned_application_not_absent')
                    session = CLI(connection)
                    try:
                        for command in ['configure terminal', 'no app-hosting appid ' + app, 'end']:
                            response = session.cmd(command)
                            if '% Invalid' in response or '% Error' in response:
                                raise ProbeError('owned_configuration_cleanup_rejected')
                    finally:
                        session.close()
                    if fresh('show running-config | section ^app-hosting appid ' + app).strip():
                        raise ProbeError('owned_configuration_still_present')
                except Exception:
                    cleanup_errors.append('owned_application_cleanup_failed:' + app)
            for path in owned_files:
                try:
                    fresh('delete /force ' + path)
                    if not no_file(fresh('dir ' + path)):
                        raise ProbeError('owned_staging_file_still_present')
                except Exception:
                    cleanup_errors.append('owned_file_cleanup_failed:' + path)
        if baseline is not None:
            try:
                after = fresh_states()
                evidence['existing_application_states_preserved'] = all(after.get(k) == v for k, v in baseline.items())
                evidence['only_baseline_applications_remain'] = after == baseline
                if not evidence['existing_application_states_preserved'] or not evidence['only_baseline_applications_remain']:
                    cleanup_errors.append('final_application_inventory_differs')
                evidence['final_resources'] = resources(fresh('show app-hosting resource'))
                if evidence['final_resources']['available_memory_mb'] < initial['available_memory_mb']:
                    cleanup_errors.append('memory_reservation_not_recovered')
                final_infra = fresh('show app-hosting infra')
                evidence['final_caf_stable'] = 'CAF Health: Stable' in final_infra
                evidence['signature_policy_unchanged'] = 'App signature verification: disabled' in final_infra
                if not evidence['final_caf_stable'] or not evidence['signature_policy_unchanged']:
                    cleanup_errors.append('platform_health_or_signature_policy_changed')
            except Exception:
                cleanup_errors.append('final_verification_failed')
        evidence['cleanup_errors'] = cleanup_errors
        evidence['cleanup_completed'] = not cleanup_errors
        evidence['completed_at'] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(json.dumps(evidence, indent=2) + '\n')
        event('finished', result=evidence['result'], cleanup_completed=not cleanup_errors)
    return 0 if evidence['result'] == 'selected_path_controls_passed' and not cleanup_errors else 1


if __name__ == '__main__':
    raise SystemExit(main())
