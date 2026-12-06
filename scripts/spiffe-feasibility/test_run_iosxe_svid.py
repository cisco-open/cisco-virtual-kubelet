# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Offline issuer/lifecycle simulator; no Docker, listener, SSH or CAF calls."""

import datetime as dt
import hashlib
import io
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from contextlib import redirect_stdout
from unittest.mock import patch

import run_iosxe_svid as pilot
from test_iosxe_svid import substrate_gate


class Clock:
    value = 0
    def clock(self):
        return self.value
    def sleep(self, seconds):
        self.value += seconds


class Simulator:
    def __init__(self):
        self.events, self.commands, self.labels = [], [], {}
        self.withdrawn = False
        self.withdrawal_code = 'PermissionDenied'
        self.freeze_rotation = False
        self.publish_ip = pilot.BIND
        self.fail_activation = False
        self.fail_registration = False
        self.fail_deletion = False
        self.calls = {'a': 0, 'b': 0}
        self.clock = Clock()
        self.lab = None

    def command(self, args, **kwargs):
        self.commands.append(args)
        result = SimpleNamespace(returncode=0, stdout='', stderr='')
        if args[0] != 'docker':
            self.events.append('build_packages')
            Path(args[args.index('--output-dir') + 1]).mkdir()
            return result
        words = args[1:]
        if words[0] == 'version':
            result.stdout = json.dumps({'Os': 'linux', 'Arch': 'arm64'})
        elif words[:2] == ['network', 'create']:
            self.network = words[-1]
            self.labels[self.network] = words[words.index('--label') + 1].split('=', 1)[1]
        elif words[0] == 'run':
            self.server = words[words.index('--name') + 1]
            self.labels[self.server] = words[words.index('--label') + 1].split('=', 1)[1]
        elif words[0] == 'inspect':
            if words[-1] == '{{json .NetworkSettings.Ports}}':
                result.stdout = json.dumps({'8081/tcp': [{'HostIp': self.publish_ip, 'HostPort': '43123'}]})
            else:
                result.stdout = json.dumps({self.network: {}})
        elif words[0] in ('container', 'network') and words[1] == 'inspect':
            result.stdout = json.dumps({pilot.LABEL: self.labels[words[2]]})
        elif words[0] in ('container', 'network') and words[1] == 'rm':
            self.events.append('remove_' + words[0])
            self.labels.pop(words[-1])
        elif words[0] == 'exec':
            operation = words[3:]
            if operation[0] == '--version':
                result.stdout = '1.16.0\n'
            elif operation[:2] == ['bundle', 'show']:
                result.stdout = 'PUBLIC_SYNTHETIC_BUNDLE'
            elif operation[:2] == ['token', 'generate']:
                role = operation[operation.index('-spiffeID') + 1][-1]
                self.events.append('token_' + role)
                result.stdout = json.dumps({'value': 'PRIVATE_' + role + '_JOIN'})
            elif operation[:2] == ['entry', 'create']:
                self.events.append('registration_create')
                if self.fail_registration:
                    raise pilot.reference.ExperimentError('PRIVATE_ERROR_TEXT_MUST_BE_SUPPRESSED')
            elif operation[:2] == ['entry', 'delete']:
                self.events.append('registration_delete')
                if self.fail_deletion:
                    raise pilot.reference.ExperimentError('PRIVATE_ERROR_TEXT_MUST_BE_SUPPRESSED')
                self.withdrawn = True
        return result

    def lifecycle(self, packages, connection, bind, gate, output):
        simulator = self
        class Lab:
            evidence = {'cleanup_completed': False, 'agent_statuses': []}
            def __enter__(self):
                simulator.events.append('both_apps_activated')
                if simulator.fail_activation:
                    self.evidence['cleanup_completed'] = True
                    simulator.events.append('device_cleanup')
                    raise pilot.ProbeError('device_rejected_operation')
                return self
            def __exit__(self, kind, error, traceback):
                simulator.events.append('device_cleanup')
                self.evidence['cleanup_completed'] = True
            def bootstrap(self, role, token):
                assert token == ('PRIVATE_' + role + '_JOIN').encode()
                simulator.events.append('bootstrap_' + role)
            def start(self, role):
                simulator.events.append('start_' + role)
            def agent_status(self, role):
                simulator.events.append('agent_status_' + role)
                return {'status': 'inspection_completed'}
            def fetch(self, role):
                if role == 'a' and simulator.withdrawn:
                    return {'status': 'denied', 'grpc_code': simulator.withdrawal_code}
                simulator.calls[role] += 1
                generation = 1 if simulator.freeze_rotation else min(simulator.calls[role], 4)
                identity = {'spiffe_id': f'spiffe://{simulator.domain}/workload/{simulator.run_id}/{role}',
                    'certificate_sha256': hashlib.sha256(f'certificate:{role}:{generation}'.encode()).hexdigest(),
                    'public_key_sha256': hashlib.sha256(f'key:{role}:{generation}'.encode()).hexdigest(),
                    'not_after': (pilot.now() + dt.timedelta(seconds=60)).isoformat(), 'key_matches_certificate': True}
                return {'status': 'ok', 'identities': [identity]}
        self.lab = Lab()
        return self.lab

    def exercise(self, lab, server_cmd, evidence, domain, run_id):
        self.domain, self.run_id = domain, run_id
        return pilot.exercise_issuance(lab, server_cmd, evidence, domain, run_id,
            clock=self.clock.clock, sleep=self.clock.sleep)


class OrchestratorTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='cvk-issuer-test-')
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        gate = substrate_gate()
        for report in gate['observations'].values():
            report['delivery_candidates']['/data/delivery.challenge'], report['delivery_candidates']['/data/appdata/delivery.challenge'] = (
                report['delivery_candidates']['/data/appdata/delivery.challenge'], report['delivery_candidates']['/data/delivery.challenge'])
        gate_path = self.directory / 'gate.json'
        gate_path.write_text(json.dumps(gate))
        self.args = SimpleNamespace(substrate_gate=gate_path, output=self.directory / 'result.json',
            packages_dir=self.directory / 'packages', bind_address=pilot.BIND,
            agent_binary=self.directory / 'agent', go=self.directory / 'go')
        self.connection = {'Address': pilot.DEVICE, 'Password': 'PRIVATE_CONNECTION_PASSWORD'}
        self.simulator = Simulator()

    def run_pilot(self):
        real_exercise = pilot.exercise_issuance
        def fake_exercise(lab, server_cmd, evidence, domain, run_id):
            self.simulator.domain, self.simulator.run_id = domain, run_id
            return real_exercise(lab, server_cmd, evidence, domain, run_id,
                clock=self.simulator.clock.clock, sleep=self.simulator.clock.sleep)
        self.stdout = io.StringIO()
        with patch.object(pilot, 'exercise_issuance', fake_exercise), redirect_stdout(self.stdout):
            return pilot.run(self.args, self.connection, command=self.simulator.command, lifecycle_factory=self.simulator.lifecycle)

    def test_complete_ordered_scope_with_exact_publish_rotation_and_withdrawal(self):
        self.assertEqual(self.run_pilot(), 0)
        evidence = json.loads(self.args.output.read_text())
        self.assertEqual(evidence['result'], 'pass')
        self.assertTrue(evidence['cleanup_completed'])
        self.assertTrue(all(evidence['tests'].values()))
        self.assertTrue(all(len(values) == 4 for values in evidence['rotations'].values()))
        events = self.simulator.events
        self.assertLess(events.index('both_apps_activated'), events.index('token_a'))
        self.assertLess(events.index('start_a'), events.index('token_b'))
        self.assertLess(events.index('device_cleanup'), events.index('remove_container'))
        self.assertLess(events.index('remove_container'), events.index('remove_network'))
        server_run = next(command for command in self.simulator.commands if command[:2] == ['docker', 'run'])
        self.assertEqual(server_run[server_run.index('--publish') + 1], pilot.BIND + '::8081/tcp')
        network_create = next(command for command in self.simulator.commands if command[:3] == ['docker', 'network', 'create'])
        self.assertNotIn('--internal', network_create)
        for command in self.simulator.commands:
            if command[:2] == ['docker', 'exec'] and command[4:5] == ['entry']:
                self.assertNotIn('-output', command)
        self.assertEqual(self.args.output.stat().st_mode & 0o777, 0o600)
        public = self.args.output.read_text() + self.stdout.getvalue() + json.dumps(self.simulator.commands)
        self.assertNotIn('PRIVATE_', public)

    def test_no_tokens_if_app_activation_fails_and_issuer_cleanup_follows(self):
        self.simulator.fail_activation = True
        self.assertEqual(self.run_pilot(), 1)
        self.assertFalse(any(event.startswith('token_') for event in self.simulator.events))
        evidence = json.loads(self.args.output.read_text())
        self.assertEqual(evidence['error_code'], 'device_rejected_operation')
        self.assertEqual(evidence['stage'], 'activate_apps')
        self.assertTrue(evidence['cleanup_completed'])

    def test_transport_denied_is_not_withdrawal_authorization_proof(self):
        self.simulator.withdrawal_code = 'Unavailable'
        self.assertEqual(self.run_pilot(), 1)
        evidence = json.loads(self.args.output.read_text())
        self.assertFalse(evidence['tests']['a_withdrawn_new_fetch_permission_denied'])
        self.assertEqual(evidence['error_code'], 'withdrawal_not_verified')
        self.assertTrue(evidence['cleanup_completed'])

    def test_registration_failure_prevents_token_generation_and_does_not_log_error_text(self):
        self.simulator.fail_registration = True
        self.assertEqual(self.run_pilot(), 1)
        self.assertFalse(any(event.startswith('token_') for event in self.simulator.events))
        evidence = json.loads(self.args.output.read_text())
        self.assertTrue(evidence['cleanup_completed'])
        self.assertNotIn('PRIVATE_ERROR_TEXT', self.args.output.read_text() + self.stdout.getvalue())

    def test_registration_deletion_failure_cannot_claim_withdrawal(self):
        self.simulator.fail_deletion = True
        self.assertEqual(self.run_pilot(), 1)
        evidence = json.loads(self.args.output.read_text())
        self.assertEqual(evidence['stage'], 'withdrawal')
        self.assertNotIn('a_withdrawn_new_fetch_permission_denied', evidence['tests'])
        self.assertTrue(evidence['cleanup_completed'])
        self.assertNotIn('PRIVATE_ERROR_TEXT', self.args.output.read_text())

    def test_temp_cleanup_failure_still_writes_incomplete_cleanup_evidence(self):
        remove = pilot.shutil.rmtree
        retained = []
        def fail(path):
            retained.append(path)
            raise OSError('PRIVATE_FILESYSTEM_ERROR')
        try:
            with patch.object(pilot.shutil, 'rmtree', side_effect=fail):
                self.assertEqual(self.run_pilot(), 1)
            evidence = json.loads(self.args.output.read_text())
            self.assertTrue(evidence['device_cleanup_completed'])
            self.assertTrue(evidence['issuer_cleanup_completed'])
            self.assertFalse(evidence['temporary_directory_removed'])
            self.assertFalse(evidence['cleanup_completed'])
            self.assertNotIn('PRIVATE_FILESYSTEM_ERROR', self.args.output.read_text())
        finally:
            for path in retained:
                remove(path)

    def test_three_rotations_require_four_certificates_and_four_keys(self):
        self.simulator.freeze_rotation = True
        self.assertEqual(self.run_pilot(), 1)
        evidence = json.loads(self.args.output.read_text())
        self.assertFalse(evidence['tests']['both_agents_three_certificate_rotations'])
        self.assertFalse(evidence['tests']['both_agents_three_key_rotations'])
        self.assertNotIn('registration_delete', self.simulator.events)
        self.assertTrue(evidence['cleanup_completed'])

    def test_wrong_effective_publish_address_fails_before_build_or_device(self):
        self.simulator.publish_ip = '0.0.0.0'
        self.assertEqual(self.run_pilot(), 1)
        self.assertNotIn('build_packages', self.simulator.events)
        self.assertNotIn('both_apps_activated', self.simulator.events)
        self.assertTrue(json.loads(self.args.output.read_text())['cleanup_completed'])

    def test_unknown_native_pid1_may_settle_but_bad_native_policy_may_not(self):
        clock = Clock()
        class Lab:
            count = 0
            evidence = {'agent_statuses': []}
            def agent_status(self, role):
                self.count += 1
                if self.count == 1:
                    self.evidence['agent_statuses'].append({'report': {'pid1': {'executable_is_agent': False, 'executable_is_emulator': False}}})
                    raise pilot.ProbeError('agent_process_restrictions_not_verified')
                return {'native': True}
        lab = Lab()
        self.assertEqual(pilot.wait_native_agent(lab, 'a', clock=clock.clock, sleep=clock.sleep), {'native': True})
        lab = Lab()
        def bad(role):
            lab.evidence['agent_statuses'].append({'report': {'pid1': {'executable_is_agent': True, 'executable_is_emulator': False}}})
            raise pilot.ProbeError('agent_process_restrictions_not_verified')
        lab.agent_status = bad
        with self.assertRaises(pilot.ProbeError):
            pilot.wait_native_agent(lab, 'a', clock=clock.clock, sleep=clock.sleep)


if __name__ == '__main__':
    unittest.main()
