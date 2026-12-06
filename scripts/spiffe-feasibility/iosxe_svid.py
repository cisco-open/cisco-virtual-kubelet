# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Opt-in, test-only owned IOS XE lifecycle; importing never contacts a device.

The caller supplies connection data read privately from stdin and owns the
off-device issuer, token expiry/revocation, registration and SVID assertions.
Only enter the context after reviewing a completed substrate qualification.
There is deliberately no command-line deployment entry point.
"""

import datetime
import hashlib
import hmac
import http.server
import ipaddress
import json
import os
from pathlib import Path
import re
import threading
import time

from caf_client import CAFClient, CAFError
from iosxe_substrate import CLI, ProbeError, app_states, no_file, parse_probe, qualified_delivery_candidates, resources


CAPS = ('net_admin', 'sys_admin', 'sys_ptrace')
OPTIONS = '--cap-drop=net_admin -v $(APP_DATA):/data'
MAX_ARCHIVES = 200 * 1024 * 1024
FLASH_RESERVE = 64 * 1024 * 1024
RESOURCES = {'cpu_units': 100, 'memory_mb': 128, 'vcpu': 1, 'persist_disk_mb': 10}
REQUIRED_SOURCES = {'build_svid_packages.py', 'build_device_packages.py'} | {
    module + '/' + name for module in ('agent-launcher', 'reference-client')
    for name in ('main.go', 'guard.go', 'guard_linux.go', 'go.mod')}


def require(condition, reason):
    if not condition:
        raise ProbeError(reason)


def qualified_substrate(gate):
    """Consume measured controls, not a caller's bare ready/approved boolean."""
    require(isinstance(gate, dict) and gate.get('result') == 'selected_path_controls_passed'
            and gate.get('cleanup_completed') is True, 'substrate_gate_not_complete')
    assertions = gate.get('assertions')
    require(isinstance(assertions, dict) and assertions and all(v is True for v in assertions.values()),
            'substrate_assertions_not_passed')
    require(gate.get('fixture_network', {}).get('vlan') == 129, 'substrate_vlan_not_qualified')
    paths = []
    for role in ('a', 'b'):
        report = gate.get('observations', {}).get(role, {})
        require(report.get('own_positive_control') is True, 'substrate_positive_control_missing')
        guard = report.get('startup_guard', {})
        require(guard.get('status') == 'verified' and guard.get('all_go_threads') is True
                and report.get('runtime', {}).get('NoNewPrivs') == 1, 'substrate_process_guard_not_qualified')
        before = report.get('runtime_before_startup_guard', {})
        require(all(before.get(kind, {}).get('selected_flags', {}).get(cap) is False
                    for kind in ('capeff', 'capprm', 'capbnd') for cap in CAPS),
                'substrate_capabilities_not_qualified')
        qualified, matches = qualified_delivery_candidates(report.get('delivery_candidates'))
        require(qualified, 'substrate_private_delivery_not_qualified')
        path = matches[0]
        delivery = report['delivery_candidates'][path]
        require(delivery.get('mode') == '0600', 'substrate_delivery_mode_not_private')
        require(type(delivery.get('owner_uid')) is int and delivery['owner_uid'] == 0,
                'substrate_delivery_owner_not_qualified')
        paths.append(path)
        network = report.get('network_interfaces', {})
        interfaces = network.get('interfaces', [])
        require(network.get('status') == 'ok' and isinstance(interfaces, list), 'substrate_network_not_qualified')
        def ipv4_ready(interface):
            if not isinstance(interface, dict):
                return False
            presence = interface.get('address_presence', {})
            # Old aggregate reports cannot distinguish IPv4 unicast from
            # global IPv6 plus link-local IPv4. Accept those only without IPv6.
            unicast = presence.get('ipv4_unicast') is True or (
                presence.get('ipv4') is True and presence.get('ipv6') is False
                and presence.get('unicast') is True)
            return presence.get('ipv4') is True and interface.get('up') is True and interface.get('loopback') is False \
                and interface.get('address_status') == 'ok' and unicast
        require(any(ipv4_ready(interface) for interface in interfaces), 'substrate_ipv4_unicast_not_qualified')
    require(paths[0] == paths[1], 'substrate_recipient_paths_differ')
    return str(Path(paths[0]).parent / 'join.token')


def load_packages(directory, bootstrap_file):
    directory = Path(directory)
    metadata = json.loads((directory / 'packages.json').read_text())
    require(metadata.get('schema_version') == 1 and isinstance(metadata.get('compiler'), str)
            and re.fullmatch(r'go version go1\.26\.11 [a-z0-9]+/[a-z0-9]+', metadata['compiler']),
            'package_build_profile_not_qualified')
    require(metadata.get('proposed_resources_per_app') == RESOURCES
            and metadata.get('private_bootstrap_mode') == '0600 owned by runtime UID'
            and metadata.get('default_capabilities_assumed_zero') is False,
            'package_runtime_profile_not_qualified')
    sources, binaries = metadata.get('source_files_sha256'), metadata.get('binary_sha256')
    require(isinstance(sources, dict) and REQUIRED_SOURCES <= set(sources)
            and isinstance(binaries, dict) and set(binaries) == {'agent-launcher', 'probe'}
            and all(isinstance(value, str) and re.fullmatch(r'[a-f0-9]{64}', value)
                    for value in [*sources.values(), *binaries.values()]), 'package_provenance_missing')
    run = metadata.get('run_id', '')
    require(re.fullmatch(r'[a-f0-9]{8,16}', run), 'invalid_package_run_id')
    require(metadata.get('data_root') == '/data' and metadata.get('bootstrap_file') == bootstrap_file,
            'package_bootstrap_path_not_qualified')
    require(metadata.get('probe_command') == ['/svid-fetch']
            and metadata.get('agent_status_command') == ['/agent-status']
            and metadata.get('workload_api_socket') == '/data/agent.sock',
            'unexpected_probe_command')
    require(metadata.get('required_runtime_options') == ['-v $(APP_DATA):/data', '--cap-drop=net_admin']
            and metadata.get('expected_absent_caps') == list(CAPS), 'unexpected_capability_profile')
    entries = metadata.get('packages')
    require(isinstance(entries, list) and len(entries) == 2 and all(isinstance(p, dict) for p in entries),
            'invalid_package_roles')
    packages = {p.get('instance'): p for p in entries}
    require(set(packages) == {'a', 'b'}, 'invalid_package_roles')
    files = {}
    for role, package in packages.items():
        require(package.get('app_id') == f'spisvid_{run}_{role}'
                and package.get('filename') == f'cvk-spiffe-svid-{run}-{role}.tar', 'invalid_package_names')
        path = directory / package['filename']
        require(0 < path.stat().st_size <= MAX_ARCHIVES, 'archive_size_bound')
        body = path.read_bytes()
        require(len(body) == package.get('bytes') and hashlib.sha256(body).hexdigest() == package.get('sha256')
                and hashlib.sha512(body).hexdigest() == package.get('sha512'), 'local_archive_digest_mismatch')
        files[package['filename']] = body
    require(sum(map(len, files.values())) <= MAX_ARCHIVES, 'total_archive_size_bound')
    require(metadata.get('serve_files') == [packages[r]['filename'] for r in ('a', 'b')], 'unexpected_origin_files')
    return metadata, packages, files


class IOSXESVIDLifecycle:
    """Prepare two activated apps; caller bootstraps, starts and fetches in scope.

    with IOSXESVIDLifecycle(packages_dir, connection, bind_address, gate, output) as lab:
        lab.bootstrap('a', one_use_token_bytes)  # memory only, CAF HTTPS only
        lab.start('a')
        result = lab.fetch('a')                 # sanitized SDK response

    No automatic token or mutation retries. If a dispatched operation cannot be
    settled, cleanup reports the exact owned resources retained for recovery.
    This is exclusive lab ownership, not concurrent multi-administrator fencing.
    """

    def __init__(self, packages_dir, connection, bind_address, substrate_gate, output,
                 *, cli_factory=CLI, caf_factory=CAFClient):
        self.bootstrap_file = qualified_substrate(substrate_gate)
        self.metadata, self.packages, self.files = load_packages(packages_dir, self.bootstrap_file)
        ipaddress.IPv4Address(bind_address)
        self.connection, self.bind_address = connection, bind_address
        require(substrate_gate.get('caf_policy', {}).get('tls_leaf_sha256') == connection.get('CAFLeafSHA256'),
                'substrate_target_pin_mismatch')
        self.output = Path(output)
        require(not self.output.exists(), 'evidence_output_already_exists')
        self.cli_factory, self.caf_factory = cli_factory, caf_factory
        self.caf = self.origin = self.baseline = self.initial = self.uncertain = None
        self.attempts, self.owned_files, self.bootstrapped = [], [], set()
        self.entered = False
        self.active = False
        self.evidence = {'run_id': self.metadata['run_id'], 'scope': 'Test-only owned hardware lifecycle; issuer policy assessed by caller',
            'harness_sha256': hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
            'package_manifest_sha256': hashlib.sha256((Path(packages_dir) / 'packages.json').read_bytes()).hexdigest(),
            'started_at': datetime.datetime.now(datetime.timezone.utc).isoformat(),
            'bootstrap_transport': 'Pinned CAF HTTPS; no token in archive, CLI, HTTP or evidence',
            'bootstrap_file': self.bootstrap_file, 'events': [], 'fetches': [], 'agent_statuses': [], 'result': 'not_started'}

    def _app(self, role):
        require(role in ('a', 'b'), 'invalid_fixture_role')
        return self.packages[role]['app_id']

    def _fresh(self, command, timeout=30, copy=False):
        session = self.cli_factory(self.connection)
        try:
            return session.cmd(command, timeout=timeout, copy=copy)
        finally:
            session.close()

    def _states(self):
        return app_states(self._fresh('show app-hosting list'))

    @staticmethod
    def _terminal(reply):
        require(not re.search(r'%\s*(?:Error|Invalid input|Incomplete command|Ambiguous)', reply), 'device_rejected_operation')

    def _observe(self, app, wanted, timeout=90):
        until = time.monotonic() + timeout
        while time.monotonic() < until:
            state = self._states().get(app)
            if state in wanted:
                return state
            require(state not in ('ERROR', 'FAILED'), 'owned_application_failed')
            time.sleep(2)
        raise ProbeError('owned_operation_not_settled')

    def _mutate(self, kind, app, command, wanted):
        self.uncertain = (kind, app)
        reply = self._fresh(command, timeout=180)
        try:
            self._terminal(reply)
        except ProbeError:
            self.uncertain = None
            raise
        self._observe(app, wanted)
        self.uncertain = None

    def _start_origin(self):
        files = self.files
        class Origin(http.server.BaseHTTPRequestHandler):
            def do_GET(handler):
                body = files.get(handler.path.removeprefix('/'))
                if body is None:
                    handler.send_error(404)
                    return
                handler.send_response(200)
                handler.send_header('Content-Length', str(len(body)))
                handler.end_headers()
                try:
                    handler.wfile.write(body)
                except (BrokenPipeError, ConnectionResetError):
                    pass
            def log_message(handler, *_):
                pass
        self.origin = http.server.ThreadingHTTPServer((self.bind_address, 0), Origin)
        threading.Thread(target=self.origin.serve_forever, daemon=True).start()

    def __enter__(self):
        require(not self.entered, 'lifecycle_already_entered')
        self.entered = True
        try:
            self._prepare()
            self.evidence['result'] = 'activated_awaiting_private_bootstrap'
            self.active = True
            return self
        except BaseException as error:
            self._finish(error)
            raise

    def _prepare(self):
        self.caf = self.caf_factory(self.connection['Address'], self.connection['Username'], self.connection['Password'],
            trusted_certificate_file=self.connection['CAFCertificateFile'], leaf_sha256=self.connection['CAFLeafSHA256'],
            legacy_no_san=True, owned_app_ids=[self._app(r) for r in ('a', 'b')])
        policy = self.caf.capability()
        require(policy.get('systemcapabilities_supported', {}).get('app-configurable-syscap', {}).get('net_admin', {}).get('status') is True,
                'caf_net_admin_policy_not_qualified')
        require(self.caf.runtime_options(OPTIONS).get('validation_status', {}).get('is_valid') is True,
                'caf_candidate_options_rejected')
        self.baseline = self._states()
        self.initial = resources(self._fresh('show app-hosting resource'))
        require(self.initial['available_memory_mb'] >= 384 and self.initial['available_cpu_percent'] >= 6,
                'insufficient_spare_resources')
        self.evidence['initial_resources'] = self.initial
        infra = self._fresh('show app-hosting infra')
        require('CAF Health: Stable' in infra and 'App signature verification: disabled' in infra,
                'existing_platform_policy_not_qualified')
        free = re.findall(r'([0-9]+) bytes free', self._fresh('dir flash:'))
        require(len(free) == 1 and int(free[0]) >= sum(map(len, self.files.values())) + FLASH_RESERVE,
                'insufficient_or_unknown_flash_space')
        self.evidence['flash_admission'] = {'archive_bytes': sum(map(len, self.files.values())), 'required_free_reserve_bytes': FLASH_RESERVE}
        require('line protocol is up' in self._fresh('show interfaces AppGigabitEthernet1/0/1 | include line protocol')
                and 'switchport mode trunk' in self._fresh('show running-config interface AppGigabitEthernet1/0/1'),
                'existing_application_trunk_not_qualified')
        for role in ('a', 'b'):
            app = self._app(role)
            require(app not in self.baseline and not self._fresh('show running-config | section ^app-hosting appid ' + app).strip(),
                    'fixture_name_or_configuration_collision')
        self._start_origin()
        for index, role in enumerate(('a', 'b')):
            app, package = self._app(role), self.packages[role]
            path = 'flash:' + package['filename']
            require(no_file(self._fresh('dir ' + path)), 'staging_file_not_proven_absent')
            self.owned_files.append(path)
            self.uncertain = ('copy', path)
            reply = self._fresh('copy http://' + self.bind_address + ':' + str(self.origin.server_port) + '/' + package['filename'] + ' ' + path,
                                timeout=180, copy=True)
            self._terminal(reply)
            self.uncertain = None
            checked = self._fresh('verify /sha512 ' + path, timeout=120)
            require(re.search(r'=\s*' + package['sha512'] + r'\b', checked, re.I), 'staged_checksum_not_verified')
            require(app not in self._states() and not self._fresh('show running-config | section ^app-hosting appid ' + app).strip(),
                    'fixture_ownership_changed_before_install')
            self.attempts.append(app)
            self._mutate('install', app, 'app-hosting install appid ' + app + ' package ' + path, {'DEPLOYED'})
            session = self.cli_factory(self.connection)
            try:
                for command in ['configure terminal', 'app-hosting appid ' + app,
                        'app-resource profile custom', 'cpu 100', 'memory 128', 'vcpu 1', 'persist-disk 10', 'exit',
                        'app-resource docker', 'prepend-pkg-opts', 'run-opts 1 "' + OPTIONS + '"', 'exit',
                        'app-vnic AppGigabitEthernet trunk', 'vlan 129 guest-interface 0', 'end']:
                    self._terminal(session.cmd(command))
            finally:
                session.close()
            remaining = resources(self._fresh('show app-hosting resource'))
            require(remaining['available_memory_mb'] >= 384 - 128 * index and remaining['available_cpu_percent'] >= 4,
                    'resource_admission_changed')
            current = self._states()
            require(all(current.get(app) == state for app, state in self.baseline.items()), 'baseline_application_state_changed')
            self._mutate('activate', app, 'app-hosting activate appid ' + app, {'ACTIVATED', 'STOPPED'})
            self.evidence['events'].append({'role': role, 'state': 'activated'})

    def bootstrap(self, role, token):
        app = self._app(role)
        require(self.active and app in self.attempts and role not in self.bootstrapped, 'fixture_not_ready_for_bootstrap')
        require(isinstance(token, bytes) and re.fullmatch(rb'[A-Za-z0-9_.-]{1,4096}', token), 'invalid_join_token_bytes')
        require(self._states().get(app) in ('ACTIVATED', 'STOPPED'), 'bootstrap_requires_inactive_application')
        self.caf.authenticate()
        self.uncertain = ('private_upload', app)
        try:
            self.caf.upload_appdata(app, 'join.token', token)
        except CAFError as error:
            if not error.ambiguous:
                self.uncertain = None
            raise
        self.uncertain = None
        require(hmac.compare_digest(self.caf.get_appdata(app, 'join.token'), token), 'private_bootstrap_readback_mismatch')
        self.bootstrapped.add(role)
        self.evidence['events'].append({'role': role, 'private_bootstrap_readback_matches': True})

    def start(self, role):
        app = self._app(role)
        require(self.active and role in self.bootstrapped, 'private_bootstrap_not_verified')
        require(self._states().get(app) in ('ACTIVATED', 'STOPPED'), 'owned_app_not_ready_to_start')
        self._mutate('start', app, 'app-hosting start appid ' + app, {'RUNNING'})
        self.evidence['events'].append({'role': role, 'state': 'running'})

    def stop(self, role):
        app = self._app(role)
        require(self.active and app in self.attempts and self._states().get(app) == 'RUNNING', 'owned_app_not_running')
        self._mutate('stop', app, 'app-hosting stop appid ' + app, {'STOPPED', 'ACTIVATED'})

    def _probe_report(self, role, payload):
        app = self._app(role)
        require(self.active and role in self.bootstrapped and self._states().get(app) == 'RUNNING', 'owned_app_not_running')
        # Native IOS accepted a quoted command but did not forward its argv.
        # These fixed image aliases select the operation without arguments.
        require(payload in ('/svid-fetch', '/agent-status'), 'ios_session_command_not_qualified')
        return parse_probe(self._fresh('app-hosting connect appid ' + app + ' session ' + payload, timeout=30))

    @staticmethod
    def _public_guard(guard):
        require(isinstance(guard, dict) and guard.get('status') == 'verified'
                and guard.get('all_go_threads') is True and guard.get('no_new_privileges') is True,
                'sdk_probe_guard_not_verified')
        return {key: guard[key] for key in ('status', 'all_go_threads', 'no_new_privileges')}

    def fetch(self, role):
        report = self._probe_report(role, '/svid-fetch')
        # Only the probe's public fields may reach caller evidence. Never record
        # arbitrary command output, certificate PEM, private keys or token text.
        require(set(report) <= {'status', 'identities', 'startup_guard', 'grpc_code'}, 'unexpected_sdk_report_fields')
        if report.get('status') == 'ok':
            require(set(report) == {'status', 'identities', 'startup_guard'}, 'unexpected_sdk_report_fields')
            # Keep the fixed public proof, not unvalidated optional strings.
            report['startup_guard'] = self._public_guard(report.get('startup_guard'))
            identities = report.get('identities')
            require(isinstance(identities, list) and len(identities) <= 16, 'invalid_sdk_identities')
            for identity in identities:
                require(isinstance(identity, dict) and set(identity) == {'spiffe_id', 'certificate_sha256', 'public_key_sha256', 'not_after', 'key_matches_certificate'},
                        'unexpected_sdk_identity_fields')
                require(isinstance(identity['spiffe_id'], str) and re.fullmatch(r'spiffe://[A-Za-z0-9._~:/%-]{1,2048}', identity['spiffe_id'])
                        and all(isinstance(identity[k], str) and re.fullmatch(r'[a-f0-9]{64}', identity[k]) for k in ('certificate_sha256', 'public_key_sha256'))
                        and isinstance(identity['not_after'], str) and len(identity['not_after']) <= 40
                        and type(identity['key_matches_certificate']) is bool, 'invalid_sdk_identity')
        else:
            require(set(report) == {'status', 'grpc_code'} and report.get('status') == 'denied'
                    and re.fullmatch(r'[A-Za-z]{1,32}', report.get('grpc_code', '')),
                    'sdk_probe_failed')
        self.evidence['fetches'].append({'role': role, 'report': report})
        return report

    def agent_status(self, role):
        """Verify native PID 1 facts; the SDK client's own guard is insufficient."""
        report = self._probe_report(role, '/agent-status')
        require(set(report) == {'status', 'operation', 'startup_guard', 'pid1'}
                and report.get('status') == 'inspection_completed' and report.get('operation') == 'agent-status',
                'unexpected_agent_status_report')
        report['startup_guard'] = self._public_guard(report.get('startup_guard'))
        pid = report.get('pid1')
        required = {'status_read', 'no_new_privileges', 'capabilities', 'executable_is_agent',
                    'executable_is_emulator', 'command_contains_agent', 'exe_read', 'command_read'}
        require(isinstance(pid, dict) and required <= set(pid) <= required | {'uid'},
                'unexpected_agent_status_fields')
        require(pid['status_read'] in ('ok', 'unavailable', 'truncated')
                and pid['exe_read'] in ('ok', 'unavailable') and pid['command_read'] in ('ok', 'unavailable', 'truncated')
                and all(type(pid[key]) is bool for key in ('executable_is_agent', 'executable_is_emulator', 'command_contains_agent'))
                and (pid['no_new_privileges'] is None or type(pid['no_new_privileges']) is bool)
                and ('uid' not in pid or type(pid['uid']) is int and 0 <= pid['uid'] <= 2**32-1),
                'invalid_agent_status_fields')
        capabilities = pid['capabilities']
        require(isinstance(capabilities, dict) and set(capabilities) <= {'CapEff', 'CapPrm', 'CapBnd', 'CapInh', 'CapAmb'}
                and all(isinstance(flags, dict) and set(flags) == set(CAPS) and all(type(value) is bool for value in flags.values())
                        for flags in capabilities.values()), 'invalid_agent_capabilities')
        # Record bounded diagnostic facts even when the expected restrictions
        # fail. Never turn missing /proc fields into a passing restriction.
        self.evidence['agent_statuses'].append({'role': role, 'report': report})
        require(pid['status_read'] == 'ok' and pid['exe_read'] == 'ok' and pid['command_read'] == 'ok'
                and pid.get('uid') == 0 and pid['no_new_privileges'] is True
                and pid['executable_is_agent'] is True and pid['executable_is_emulator'] is False
                and pid['command_contains_agent'] is True
                and all(capabilities.get(kind, {}).get(cap) is False for kind in ('CapEff', 'CapPrm', 'CapBnd') for cap in CAPS),
                'agent_process_restrictions_not_verified')
        return report

    def __exit__(self, kind, error, traceback):
        self._finish(error)
        if error is None:
            require(self.evidence['cleanup_completed'], 'owned_cleanup_incomplete')
        return False

    def _finish(self, error):
        self.active = False
        errors = []
        self.evidence['result'] = 'caller_completed_lifecycle' if error is None else 'blocked_or_failed'
        if error is not None:
            # A caller may raise even these exception types with private text.
            # The original exception propagates, but evidence keeps fixed names.
            self.evidence['failure_category'] = ('ProbeError' if isinstance(error, ProbeError)
                else 'CAFError' if isinstance(error, CAFError) else 'caller_exception')
        if self.origin:
            try:
                self.origin.shutdown()
                self.origin.server_close()
            except Exception:
                errors.append('origin_cleanup_failed')
        unsettled = False
        if self.uncertain:
            kind, app = self.uncertain
            self.evidence['uncertain_operation'] = {'kind': kind, 'owned_target': app}
            wanted = {'install': {'DEPLOYED', 'ACTIVATED', 'RUNNING', 'STOPPED'},
                'activate': {'ACTIVATED', 'STOPPED', 'RUNNING'}, 'start': {'RUNNING'}, 'stop': {'STOPPED', 'ACTIVATED'}}.get(kind)
            try:
                require(wanted is not None, 'copy_completion_unknown')
                self._observe(app, wanted, timeout=120)
            except Exception:
                unsettled = True
                errors.append('remote_operation_unsettled')
        if not unsettled:
            for app in reversed(self.attempts):
                try:
                    state = self._states().get(app)
                    for current, command, wanted in [({'RUNNING'}, 'stop', {'STOPPED', 'ACTIVATED'}),
                            ({'STOPPED', 'ACTIVATED'}, 'deactivate', {'DEPLOYED'}), ({'DEPLOYED'}, 'uninstall', {None})]:
                        if state in current:
                            try:
                                self._fresh('app-hosting ' + command + ' appid ' + app, timeout=120)
                            except ProbeError:
                                pass
                            state = self._observe(app, wanted)
                    require(state is None, 'owned_application_not_absent')
                    session = self.cli_factory(self.connection)
                    try:
                        for command in ['configure terminal', 'no app-hosting appid ' + app, 'end']:
                            self._terminal(session.cmd(command))
                    finally:
                        session.close()
                    require(not self._fresh('show running-config | section ^app-hosting appid ' + app).strip(), 'owned_configuration_still_present')
                except Exception:
                    errors.append('owned_application_cleanup_failed:' + app)
            for path in self.owned_files:
                try:
                    self._fresh('delete /force ' + path)
                    require(no_file(self._fresh('dir ' + path)), 'owned_staging_file_still_present')
                except Exception:
                    errors.append('owned_file_cleanup_failed:' + path)
        if self.baseline is not None:
            try:
                require(self._states() == self.baseline, 'final_application_inventory_differs')
                final = resources(self._fresh('show app-hosting resource'))
                self.evidence['final_resources'] = final
                if self.initial:
                    require(all(final[k] >= self.initial[k] for k in self.initial), 'resource_reservations_not_recovered')
                infra = self._fresh('show app-hosting infra')
                require('CAF Health: Stable' in infra and 'App signature verification: disabled' in infra,
                        'platform_health_or_signature_policy_changed')
            except Exception:
                errors.append('final_verification_failed')
        if self.caf:
            self.caf.forget_credentials()
        self.evidence['cleanup_errors'] = errors
        self.evidence['cleanup_completed'] = not errors
        self.evidence['completed_at'] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        self.output.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        descriptor = os.open(self.output, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        with os.fdopen(descriptor, 'w') as stream:
            json.dump(self.evidence, stream, indent=2)
            stream.write('\n')
