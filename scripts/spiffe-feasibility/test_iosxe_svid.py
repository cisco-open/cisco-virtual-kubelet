# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Offline lifecycle simulator; never opens SSH, CAF or an HTTP listener."""

import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from caf_client import CAFError
from iosxe_svid import IOSXESVIDLifecycle, ProbeError, REQUIRED_SOURCES, qualified_substrate


PIN = 'a' * 64


def substrate_gate():
    gate = {'result': 'selected_path_controls_passed', 'cleanup_completed': True,
            'assertions': {'all_selected_controls': True}, 'fixture_network': {'vlan': 129},
            'caf_policy': {'tls_leaf_sha256': PIN}, 'observations': {}}
    for role in ('a', 'b'):
        gate['observations'][role] = {
            'own_positive_control': True, 'startup_guard': {'status': 'verified', 'all_go_threads': True},
            'runtime': {'NoNewPrivs': 1},
            'runtime_before_startup_guard': {kind: {'selected_flags': dict.fromkeys(('net_admin', 'sys_admin', 'sys_ptrace'), False)}
                                           for kind in ('capeff', 'capprm', 'capbnd')},
            'delivery_candidates': {
                '/data/delivery.challenge': {'outcome': 'not_found', 'expected_challenge_match': False, 'sibling_challenge_match': False},
                '/data/appdata/delivery.challenge': {'outcome': 'fixture_observed', 'expected_challenge_match': True, 'sibling_challenge_match': False, 'mode': '0600', 'owner_uid': 0}},
            'network_interfaces': {'status': 'ok', 'interfaces': [{'up': True, 'loopback': False, 'address_status': 'ok',
                'address_presence': {'ipv4': True, 'ipv6': False, 'unicast': True}}]}}
    return gate


class FakeDevice:
    def __init__(self):
        self.states = {'baseline-app': 'RUNNING'}
        self.configs, self.files = set(), set()
        self.commands, self.uploads = [], []
        self.data = {}
        self.packages = {}
        self.caf_forgotten = False
        self.install_lost_reply = self.copy_lost_reply = self.upload_lost_reply = False
        self.flash_free = 1024 * 1024 * 1024
        self.resource_leak = False
        self.agent_report = {'status': 'inspection_completed', 'operation': 'agent-status',
            'startup_guard': {'status': 'verified', 'all_go_threads': True, 'no_new_privileges': True},
            'pid1': {'status_read': 'ok', 'no_new_privileges': True, 'uid': 0,
                'capabilities': {kind: dict.fromkeys(('net_admin', 'sys_admin', 'sys_ptrace'), False)
                                 for kind in ('CapEff', 'CapPrm', 'CapBnd', 'CapInh', 'CapAmb')},
                'executable_is_agent': True, 'executable_is_emulator': False, 'command_contains_agent': True,
                'exe_read': 'ok', 'command_read': 'ok'}}

    def cli(self, connection):
        device = self
        class Session:
            def close(self):
                pass
            def cmd(self, command, timeout=30, copy=False):
                return device.command(command)
        return Session()

    def command(self, command):
        self.commands.append(command)
        if command == 'show app-hosting list':
            return 'App id State\n------------\n' + '\n'.join(f'{name} {state}' for name, state in self.states.items())
        if command == 'show app-hosting resource':
            reserved = sum(state != 'DEPLOYED' for app, state in self.states.items() if app != 'baseline-app')
            cpu = 21 - reserved - int(self.resource_leak)
            return f'Memory:\n  Available: {384-128*reserved} (MB)\nCPU:\n  Available: {cpu} (%)'
        if command == 'show app-hosting infra':
            return 'CAF Health: Stable\nApp signature verification: disabled'
        if command == 'dir flash:':
            return f'2000000000 bytes total ({self.flash_free} bytes free)'
        if command.startswith('dir flash:'):
            return 'fixture archive' if command[4:] in self.files else 'No such file'
        if command.startswith('show interfaces AppGigabitEthernet'):
            return 'AppGigabitEthernet1/0/1 is up, line protocol is up'
        if command == 'show running-config interface AppGigabitEthernet1/0/1':
            return 'switchport mode trunk'
        if command.startswith('show running-config | section ^app-hosting appid '):
            app = command.split()[-1]
            return 'app-hosting appid ' + app if app in self.configs else ''
        if command.startswith('copy http://'):
            self.files.add(command.split()[-1])
            if self.copy_lost_reply:
                self.copy_lost_reply = False
                raise ProbeError('ssh_operation_timeout')
            return 'bytes copied'
        if command.startswith('verify /sha512 '):
            name = command.split()[-1].removeprefix('flash:')
            return '= ' + self.packages[name]['sha512']
        if command.startswith('app-hosting install appid '):
            app = command.split()[3]
            self.states[app] = 'DEPLOYED'
            if self.install_lost_reply:
                self.install_lost_reply = False
                raise ProbeError('ssh_operation_timeout')
            return 'installed'
        if command.startswith('app-hosting appid '):
            self.configs.add(command.split()[2])
            return ''
        if command.startswith('no app-hosting appid '):
            self.configs.discard(command.split()[3])
            return ''
        for operation, target in [('activate', 'ACTIVATED'), ('start', 'RUNNING'), ('stop', 'STOPPED'), ('deactivate', 'DEPLOYED'), ('uninstall', None)]:
            if command.startswith('app-hosting ' + operation + ' appid '):
                app = command.split()[3]
                if target is None:
                    self.states.pop(app, None)
                else:
                    self.states[app] = target
                return 'completed'
        if command.startswith('app-hosting connect appid '):
            if command.endswith(' session /agent-status'):
                return '^@' + json.dumps(self.agent_report)
            assert command.endswith(' session /svid-fetch')
            report = {'status': 'ok', 'startup_guard': {'status': 'verified', 'all_go_threads': True, 'no_new_privileges': True},
                'identities': [{'spiffe_id': 'spiffe://lab.example/workload/a', 'certificate_sha256': 'b'*64,
                    'public_key_sha256': 'c'*64, 'not_after': '2026-12-06T12:00:00Z', 'key_matches_certificate': True}]}
            return 'Cisco Python warning\n^@' + json.dumps(report)
        if command.startswith('delete /force '):
            self.files.discard(command.split()[-1])
            return ''
        return ''  # Exact app-scoped configuration commands, no device effects.

    def caf(self, *args, **kwargs):
        device = self
        class Client:
            def capability(self):
                return {'systemcapabilities_supported': {'app-configurable-syscap': {'net_admin': {'status': True}}}}
            def runtime_options(self, options):
                return {'validation_status': {'is_valid': True}}
            def authenticate(self):
                pass
            def upload_appdata(self, app, path, body):
                assert app in kwargs['owned_app_ids']
                assert path == 'join.token'
                device.uploads.append((app, path))
                if (app, path) in device.data:
                    raise CAFError('appdata_already_exists')
                device.data[app, path] = body
                if device.upload_lost_reply:
                    raise CAFError('transport_error', ambiguous=True)
            def get_appdata(self, app, path):
                return device.data[app, path]
            def forget_credentials(self):
                device.caf_forgotten = True
        return Client()


class FakeOrigin:
    server_port = 12345
    def shutdown(self):
        pass
    def server_close(self):
        pass


class LifecycleTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='cvk-svid-lifecycle-test-')
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        self.device = FakeDevice()
        run = '0123456789ab'
        packages = []
        for role in ('a', 'b'):
            body = ('Synthetic archive ' + role).encode()
            name = f'cvk-spiffe-svid-{run}-{role}.tar'
            (self.directory / name).write_bytes(body)
            p = {'instance': role, 'app_id': f'spisvid_{run}_{role}', 'filename': name, 'bytes': len(body),
                 'sha256': hashlib.sha256(body).hexdigest(), 'sha512': hashlib.sha512(body).hexdigest()}
            packages.append(p)
            self.device.packages[name] = p
        self.metadata = {'schema_version': 1, 'compiler': 'go version go1.26.11 darwin/arm64',
            'proposed_resources_per_app': {'cpu_units': 100, 'memory_mb': 128, 'vcpu': 1, 'persist_disk_mb': 10},
            'private_bootstrap_mode': '0600 owned by runtime UID', 'default_capabilities_assumed_zero': False,
            'source_files_sha256': dict.fromkeys(REQUIRED_SOURCES, 'a'*64),
            'binary_sha256': {'agent-launcher': 'b'*64, 'probe': 'c'*64},
            'run_id': run, 'data_root': '/data', 'bootstrap_file': '/data/appdata/join.token',
            'probe_command': ['/svid-fetch'], 'agent_status_command': ['/agent-status'],
            'workload_api_socket': '/data/agent.sock',
            'required_runtime_options': ['-v $(APP_DATA):/data', '--cap-drop=net_admin'],
            'expected_absent_caps': ['net_admin', 'sys_admin', 'sys_ptrace'], 'packages': packages,
            'serve_files': [p['filename'] for p in packages]}
        (self.directory / 'packages.json').write_text(json.dumps(self.metadata))
        self.connection = {'Address': '192.0.2.1', 'Username': 'test', 'Password': 'fixture-password',
            'CAFCertificateFile': 'unused-by-fake', 'CAFLeafSHA256': PIN}
        self.output = self.directory / 'evidence.json'
        def fake_origin(lifecycle):
            lifecycle.origin = FakeOrigin()
        self.patch = patch.object(IOSXESVIDLifecycle, '_start_origin', fake_origin)
        self.patch.start()
        self.addCleanup(self.patch.stop)

    def lifecycle(self, gate=None):
        return IOSXESVIDLifecycle(self.directory, self.connection, '192.0.2.2', gate or substrate_gate(), self.output,
            cli_factory=self.device.cli, caf_factory=self.device.caf)

    def assert_clean(self):
        self.assertEqual(self.device.states, {'baseline-app': 'RUNNING'})
        self.assertEqual(self.device.configs, set())
        self.assertEqual(self.device.files, set())
        self.assertTrue(self.device.caf_forgotten)
        self.assertTrue(json.loads(self.output.read_text())['cleanup_completed'])

    def test_complete_scope_keeps_tokens_off_cli_and_evidence_and_cleans_owned_resources(self):
        token = b'PRIVATE_SYNTHETIC_JOIN_TOKEN'
        with self.lifecycle() as lab:
            self.assertTrue(all(self.device.states[p['app_id']] == 'ACTIVATED' for p in self.metadata['packages']))
            lab.bootstrap('a', token)
            lab.start('a')
            self.assertTrue(lab.agent_status('a')['pid1']['no_new_privileges'])
            self.assertEqual(lab.fetch('a')['status'], 'ok')
            lab.stop('a')
            lab.start('a')
        self.assert_clean()
        self.assertNotIn(token.decode(), self.output.read_text())
        self.assertNotIn(token.decode(), '\n'.join(self.device.commands))
        self.assertEqual(self.output.stat().st_mode & 0o777, 0o600)
        with self.assertRaisesRegex(ProbeError, 'owned_app_not_running'):
            lab.fetch('a')

    def test_callers_exception_does_not_skip_cleanup_or_log_exception_text(self):
        for error_type in (RuntimeError, ProbeError, CAFError):
            self.output = self.directory / (error_type.__name__ + '.json')
            with self.subTest(error_type=error_type), self.assertRaisesRegex(error_type, 'private caller detail'):
                with self.lifecycle():
                    raise error_type('private caller detail')
            self.assert_clean()
            self.assertNotIn('private caller detail', self.output.read_text())

    def test_baseline_name_collision_is_never_adopted_or_deleted(self):
        app = self.metadata['packages'][0]['app_id']
        self.device.states[app] = 'DEPLOYED'
        with self.assertRaisesRegex(ProbeError, 'collision'):
            with self.lifecycle():
                self.fail('collision admitted')
        self.assertIn(app, self.device.states)
        self.assertFalse(any(c.startswith(('copy ', 'app-hosting install', 'app-hosting uninstall')) for c in self.device.commands))

    def test_accepted_install_with_lost_reply_is_observed_then_cleaned_without_replay(self):
        self.device.install_lost_reply = True
        with self.assertRaisesRegex(ProbeError, 'ssh_operation_timeout'):
            with self.lifecycle():
                self.fail('lost install reply ignored')
        self.assertEqual(sum(c.startswith('app-hosting install') for c in self.device.commands), 1)
        self.assert_clean()

    def test_unknown_copy_is_not_replayed_or_deleted(self):
        self.device.copy_lost_reply = True
        with self.assertRaisesRegex(ProbeError, 'ssh_operation_timeout'):
            with self.lifecycle():
                self.fail('unknown transfer ignored')
        self.assertEqual(sum(c.startswith('copy ') for c in self.device.commands), 1)
        self.assertFalse(any(c.startswith('delete ') for c in self.device.commands))
        self.assertTrue(self.device.files)
        self.assertFalse(json.loads(self.output.read_text())['cleanup_completed'])

    def test_ambiguous_private_upload_is_not_replayed_or_reported_clean(self):
        self.device.upload_lost_reply = True
        with self.assertRaises(CAFError):
            with self.lifecycle() as lab:
                lab.bootstrap('a', b'PRIVATE_TEST_TOKEN')
        self.assertEqual(len(self.device.uploads), 1)
        self.assertFalse(any(c.startswith('app-hosting uninstall') for c in self.device.commands))
        self.assertFalse(json.loads(self.output.read_text())['cleanup_completed'])
        self.assertNotIn('PRIVATE_TEST_TOKEN', self.output.read_text())

    def test_agent_status_requires_native_agent_and_measured_pid1_restrictions(self):
        original = json.dumps(self.device.agent_report)
        mutations = [
            lambda pid: pid.update(no_new_privileges=False),
            lambda pid: pid.update(status_read='unavailable'),
            lambda pid: pid.update(uid=1000),
            lambda pid: pid.update(executable_is_agent=False, executable_is_emulator=True),
            lambda pid: pid.update(command_contains_agent=False),
            lambda pid: pid['capabilities']['CapBnd'].update(sys_admin=True),
            lambda pid: pid['capabilities'].pop('CapPrm'),
        ]
        with self.lifecycle() as lab:
            lab.bootstrap('a', b'PRIVATE_TEST_TOKEN')
            lab.start('a')
            for mutate in mutations:
                self.device.agent_report = json.loads(original)
                mutate(self.device.agent_report['pid1'])
                with self.subTest(pid=self.device.agent_report['pid1']), self.assertRaisesRegex(ProbeError, 'agent_process_restrictions_not_verified'):
                    lab.agent_status('a')
            self.device.agent_report = json.loads(original)
            self.device.agent_report['startup_guard']['unexpected_description'] = 'PRIVATE_EXTRA_FIELD'
            lab.agent_status('a')
            self.device.agent_report['pid1']['unexpected_field'] = 'PRIVATE_EXTRA_FIELD'
            with self.assertRaisesRegex(ProbeError, 'unexpected_agent_status_fields'):
                lab.agent_status('a')
        self.assert_clean()
        self.assertNotIn('PRIVATE_EXTRA_FIELD', self.output.read_text())
        evidence = json.loads(self.output.read_text())
        self.assertEqual(len(evidence['agent_statuses']), len(mutations) + 1)

    def test_insufficient_flash_fails_before_origin_or_mutations(self):
        self.device.flash_free = 0
        with self.assertRaisesRegex(ProbeError, 'flash_space'):
            with self.lifecycle():
                self.fail('flash shortage ignored')
        self.assertFalse(any(c.startswith(('copy ', 'app-hosting install')) for c in self.device.commands))

    def test_cpu_reservation_leak_makes_cleanup_incomplete(self):
        with self.assertRaisesRegex(ProbeError, 'owned_cleanup_incomplete'):
            with self.lifecycle():
                self.device.resource_leak = True
        self.assertFalse(json.loads(self.output.read_text())['cleanup_completed'])

    def test_start_requires_verified_bootstrap_and_does_not_replay_running_app(self):
        with self.lifecycle() as lab:
            with self.assertRaisesRegex(ProbeError, 'private_bootstrap_not_verified'):
                lab.start('a')
            lab.bootstrap('a', b'PRIVATE_TEST_TOKEN')
            with self.assertRaisesRegex(ProbeError, 'not_ready_for_bootstrap'):
                lab.bootstrap('a', b'REPLACEMENT_TOKEN')
            lab.start('a')
            with self.assertRaisesRegex(ProbeError, 'not_ready_to_start'):
                lab.start('a')
        self.assert_clean()
        self.assertEqual(len(self.device.uploads), 1)

    def test_measured_gate_rejects_nonprivate_or_ambiguous_network_before_contacts(self):
        mutations = [
            lambda gate: gate.update(cleanup_completed=False),
            lambda gate: gate['observations']['a']['delivery_candidates']['/data/appdata/delivery.challenge'].update(mode='0644'),
            lambda gate: gate['observations']['a']['delivery_candidates']['/data/appdata/delivery.challenge'].update(owner_uid=1000),
            lambda gate: gate['observations']['a']['delivery_candidates']['/data/appdata/delivery.challenge'].pop('owner_uid'),
            lambda gate: gate['observations']['a']['delivery_candidates']['/data/appdata/delivery.challenge'].update(owner_uid=False),
            lambda gate: gate['observations']['a']['runtime_before_startup_guard']['capbnd']['selected_flags'].update(net_admin=True),
            lambda gate: gate['observations']['a']['network_interfaces']['interfaces'][0].update(loopback=True),
            lambda gate: gate['observations']['a']['network_interfaces']['interfaces'][0]['address_presence'].update(ipv6=True),
            lambda gate: gate['caf_policy'].update(tls_leaf_sha256='b'*64),
        ]
        for mutate in mutations:
            gate = substrate_gate()
            mutate(gate)
            with self.subTest(gate=gate), self.assertRaises(ProbeError):
                self.lifecycle(gate)
        self.assertEqual(self.device.commands, [])
        gate = substrate_gate()
        gate['observations']['a']['network_interfaces']['interfaces'][0]['address_presence'].update(ipv6=True, ipv4_unicast=True)
        self.assertEqual(qualified_substrate(gate), '/data/appdata/join.token')

    def test_tampered_archive_fails_before_contacts(self):
        (self.directory / self.metadata['packages'][0]['filename']).write_bytes(b'tampered')
        with self.assertRaisesRegex(ProbeError, 'digest_mismatch'):
            self.lifecycle()
        self.assertEqual(self.device.commands, [])

    def test_unqualified_build_or_runtime_metadata_fails_before_contacts(self):
        original = json.dumps(self.metadata)
        mutations = [
            lambda value: value.update(compiler='go version go1.26.2 darwin/arm64'),
            lambda value: value['proposed_resources_per_app'].update(memory_mb=256),
            lambda value: value.update(private_bootstrap_mode='world-readable'),
            lambda value: value.update(default_capabilities_assumed_zero=True),
            lambda value: value['source_files_sha256'].pop('agent-launcher/guard_linux.go'),
            lambda value: value['binary_sha256'].update(probe='invalid'),
            lambda value: value.update(probe_command=['/probe', 'fetch', '--socket', '/data/agent.sock']),
            lambda value: value.update(agent_status_command=['/probe', 'agent-status']),
            lambda value: value.update(workload_api_socket='/workload/agent.sock'),
        ]
        for mutate in mutations:
            metadata = json.loads(original)
            mutate(metadata)
            (self.directory / 'packages.json').write_text(json.dumps(metadata))
            with self.subTest(metadata=metadata), self.assertRaises(ProbeError):
                self.lifecycle()
        self.assertEqual(self.device.commands, [])


if __name__ == '__main__':
    unittest.main()
