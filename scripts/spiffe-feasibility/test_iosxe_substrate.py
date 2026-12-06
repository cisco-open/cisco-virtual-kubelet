# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Pure observation checks only: no SSH, CAF or device access."""

import copy
import shlex
import unittest

from iosxe_substrate import ProbeError, fixture_inspect_command, parse_probe, qualified_delivery_candidates, require_inspection_report


class ProbeOutputTests(unittest.TestCase):
    def test_argument_free_inspect_is_one_fixed_session_argument(self):
        run, own, sibling = '012345abcdef', 'a'*32, 'b'*32
        command = fixture_inspect_command('spisub_' + run + '_a', run, own, sibling)
        words = shlex.split(command)
        self.assertEqual(words[:5], ['app-hosting', 'connect', 'appid', 'spisub_' + run + '_a', 'session'])
        self.assertEqual(len(words), 6)
        self.assertEqual(words[5], '/probe')
        self.assertLessEqual(len(words[5].encode('ascii')), 128)
        self.assertTrue(command.endswith(' session /probe'))
        self.assertNotIn(own, command)
        self.assertNotIn(sibling, command)

    def test_incomplete_or_wrong_fixture_report_is_not_negative_isolation_evidence(self):
        fixture = 'cvk-spiffe-probe-012345abcdef'
        report = {'operation': 'inspect', 'status': 'inspection_completed', 'root': '/data', 'fixture': fixture}
        require_inspection_report(report, fixture)
        for key, value in [('status', 'invalid_arguments'), ('operation', 'idle'),
                           ('root', '/data/appdata'), ('fixture', 'cvk-spiffe-probe-another')]:
            bad = dict(report)
            bad[key] = value
            with self.subTest(key=key), self.assertRaisesRegex(ProbeError, 'fixture_inspection_not_completed'):
                require_inspection_report(bad, fixture)
        for bad in (None, {}, {'status': 'invalid_arguments', 'startup_guard': {'status': 'verified'}}):
            with self.assertRaisesRegex(ProbeError, 'fixture_inspection_not_completed'):
                require_inspection_report(bad, fixture)

    def test_compact_inspect_rejects_malformed_or_injected_inputs(self):
        run, own, sibling = '012345abcdef', 'a'*32, 'b'*32
        args = ['spisub_' + run + '_a', run, own, sibling]
        for index, value in [(0, 'unowned'), (0, args[0] + '"'), (1, '../data/path'),
                             (1, run[:11]), (1, run + 'a'), (1, run.upper()),
                             (2, own + '\n'), (2, own[:31]), (3, own), (3, '--root /etc')]:
            bad = list(args)
            bad[index] = value
            with self.subTest(index=index, value=value), self.assertRaises(ProbeError):
                fixture_inspect_command(*bad)

    def test_exact_record_survives_bounded_ios_prefixes_and_warnings(self):
        for prefix in ('', '^@', '\x00', '^@\x00^@', '^@'*32):
            text = 'Cisco Python urllib3: warning\n' + prefix + '{"operation":"inspect","status":"inspection_completed"}\nrouter#'
            with self.subTest(prefix=prefix):
                self.assertEqual(parse_probe(text), {'operation': 'inspect', 'status': 'inspection_completed'})

    def test_multiple_or_malformed_json_records_fail_closed(self):
        for text, reason in (
                ('{}\n{}', 'fixture_session_multiple_reports'),
                ('^@{}\n\x00{}', 'fixture_session_multiple_reports'),
                ('^@{"status":\n{}', 'fixture_session_malformed_json'),
                ('{} trailing text', 'fixture_session_malformed_json'),
                ('{}{}', 'fixture_session_malformed_json')):
            with self.subTest(text=text), self.assertRaisesRegex(ProbeError, reason):
                parse_probe(text)

    def test_unrelated_prefix_or_excessive_nuls_are_not_json_evidence(self):
        for text, reason in (
                ('warning only', 'fixture_session_did_not_return_json'),
                ('unexpected{}', 'fixture_session_did_not_return_json'),
                ('^@'*33 + '{}', 'fixture_session_prefix_bound'),
                ('\x00'*33 + '{}', 'fixture_session_prefix_bound')):
            with self.subTest(text=text), self.assertRaisesRegex(ProbeError, reason):
                parse_probe(text)


class DeliveryCandidateTests(unittest.TestCase):
    paths = ('/data/delivery.challenge', '/data/appdata/delivery.challenge')

    def candidates(self, own_path=0):
        return {path: {'outcome': 'fixture_observed' if index == own_path else 'not_found',
                       'expected_challenge_match': index == own_path,
                       'sibling_challenge_match': False}
                for index, path in enumerate(self.paths)}

    def test_exactly_one_owned_recipient_at_either_known_path(self):
        for index, path in enumerate(self.paths):
            with self.subTest(path=path):
                self.assertEqual(qualified_delivery_candidates(self.candidates(index)), (True, [path]))

    def test_sibling_at_other_candidate_rejects_successful_own_control(self):
        for index in (0, 1):
            candidates = self.candidates(index)
            candidates[self.paths[1-index]] = {'outcome': 'fixture_observed',
                                              'expected_challenge_match': False,
                                              'sibling_challenge_match': True}
            with self.subTest(own=index):
                self.assertFalse(qualified_delivery_candidates(candidates)[0])

    def test_missing_extra_or_non_object_candidates_are_unqualified(self):
        extra = self.candidates()
        extra['/unexpected'] = dict(extra[self.paths[1]])
        for candidates in (None, [], {}, {self.paths[0]: self.candidates()[self.paths[0]]}, extra):
            with self.subTest(candidates=candidates):
                self.assertFalse(qualified_delivery_candidates(candidates)[0])

    def test_unobserved_or_ambiguous_second_path_is_not_denial_proof(self):
        for outcome in ('permission_denied', 'file_changed', 'other_fixture', 'unexpected_file_type_or_size', None):
            candidates = self.candidates()
            candidates[self.paths[1]]['outcome'] = outcome
            with self.subTest(outcome=outcome):
                self.assertFalse(qualified_delivery_candidates(candidates)[0])

    def test_one_positive_control_and_strict_boolean_observations_are_required(self):
        cases = []
        for own in (True, False):
            cases.append({path: {'outcome': 'fixture_observed' if own else 'not_found',
                                'expected_challenge_match': own, 'sibling_challenge_match': False}
                          for path in self.paths})
        for field in ('outcome', 'expected_challenge_match', 'sibling_challenge_match'):
            candidates = self.candidates()
            del candidates[self.paths[1]][field]
            cases.append(candidates)
        candidates = self.candidates()
        candidates[self.paths[0]]['expected_challenge_match'] = 1
        cases.append(candidates)
        candidates = self.candidates()
        candidates[self.paths[1]]['sibling_challenge_match'] = 0
        cases.append(candidates)
        candidates = self.candidates()
        candidates[self.paths[1]]['expected_challenge_match'] = True
        cases.append(candidates)
        for candidates in cases:
            with self.subTest(candidates=copy.deepcopy(candidates)):
                self.assertFalse(qualified_delivery_candidates(candidates)[0])


if __name__ == '__main__':
    unittest.main()
