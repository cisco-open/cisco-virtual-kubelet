"""Credential-safe harness failures; no Docker daemon or device is contacted."""
import importlib.util
from pathlib import Path
import subprocess
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location('reference', Path(__file__).with_name('reference.py'))
reference = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reference)


class ReferenceFailureTests(unittest.TestCase):
    def test_timeout_suppresses_command_and_captured_output(self):
        failure = subprocess.TimeoutExpired(['sensitive-argument'], 30,
                                            output='sensitive-output', stderr='sensitive-error')
        with mock.patch.object(reference.subprocess, 'run', side_effect=failure) as run:
            with self.assertRaises(reference.ExperimentError) as caught:
                reference.command(['docker', 'exec', 'sensitive-argument'])
        self.assertEqual(run.call_args.kwargs['timeout'], 30)
        self.assertNotIn('sensitive', str(caught.exception))
        self.assertEqual(reference.error_details(caught.exception)['error_category'], 'ExperimentError')

    def test_unexpected_error_does_not_serialize_exception_text(self):
        result = reference.error_details(ValueError('sensitive-output'))
        self.assertEqual(result['error_category'], 'ValueError')
        self.assertNotIn('sensitive-output', result['error'])

    def test_cleanup_continues_after_timeout_for_only_named_resources(self):
        calls = []

        def docker(*args, **kwargs):
            calls.append((args, kwargs))
            if args == ('rm', '-f', 'our-b'):
                raise reference.ExperimentError('timeout')
            return subprocess.CompletedProcess(args, 0, '', '')

        self.assertFalse(reference.cleanup_created(docker, ['our-a', 'our-b'], [('volume', 'our-volume')]))
        self.assertEqual([args for args, _ in calls], [
            ('rm', '-f', 'our-b'), ('rm', '-f', 'our-a'), ('volume', 'rm', 'our-volume')])
        self.assertTrue(all(kwargs == {'check': False, 'timeout': 15} for _, kwargs in calls))

    def test_cleanup_accepts_attempted_but_uncreated_resources(self):
        def docker(*args, **kwargs):
            return subprocess.CompletedProcess(args, 1, '', 'Error: No such container: our-a')

        self.assertTrue(reference.cleanup_created(docker, ['our-a'], []))


if __name__ == '__main__':
    unittest.main()
