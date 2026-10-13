import json
from pathlib import Path
import plistlib
import sys
import tempfile
import unittest
from unittest.mock import patch

import maintenance_sources as sources


class SourcesTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.receipt = self.root/'receipt.json'
        self.plist = self.root/'job.plist'
        self.plist.write_bytes(plistlib.dumps({'Label': 'example.cleanup', 'StartInterval': 3600}))
        self.job = {'manager': 'launchd', 'unit': 'example.cleanup', 'domain': 'gui', 'plist_path': str(self.plist)}
        self.host = {'name': 'test', 'mode': 'local', 'scopes': ['cache'], 'receipt_source': 'wrapper_v1',
                     'receipt_paths': {'cache': str(self.receipt)}, 'native_jobs': {'cache': self.job},
                     'stale_after_seconds': 7200, 'max_run_seconds': 1800}
        self.payload = {'schema_version': 1, 'class': 'cache', 'attempt_at': '2026-09-22T00:00:00Z',
                        'completed_at': '2026-09-22T00:01:00Z', 'outcome': 'no_work', 'ok': True,
                        'applied': 0, 'failed': 0, 'uncertain': 0, 'skipped_gate': 0, 'native_exit_code': 0}
        self.now = sources.timestamp('2026-09-22T01:00:00Z')

    def observe(self):
        self.receipt.write_text(json.dumps(self.payload))
        with patch.object(sources, 'native_job', return_value={'state': 'loaded', 'schedule': 'configured'}):
            return sources.observe_local(self.host, self.now)

    def test_actual_wrapper_receipt_without_auto_receipt(self):
        result = self.observe()
        self.assertEqual(result['state'], 'GREEN')
        self.assertEqual(result['rows'][0]['prescription_match'], 'not_attested')
        self.assertEqual(list(self.root.glob('*.json')), [self.receipt])

    def test_fail_closed_on_inconsistent_or_stale_receipts(self):
        for change in ({'native_exit_code': True}, {'failed': 1}, {'outcome': 'partial'},
                       {'class': 'other'}, {'completed_at': '2026-09-21T00:00:00Z'},
                       {'applied': None}, {'ok': 'true'}):
            with self.subTest(change=change):
                old = self.payload.copy()
                self.payload.update(change)
                self.assertEqual(self.observe()['state'], 'FAILING')
                self.payload = old
        self.now += 10000
        # The receipt is stale but its last run was green: tagged so the
        # monitor treats it as digest-only schedule drift.
        self.assertIn('cache:stale_receipt:green_receipt', self.observe()['faults'])

    def test_stale_failed_receipt_stays_page_worthy(self):
        self.payload.update(outcome='failed', failed=1, ok=False, native_exit_code=1)
        self.now += 10000
        faults = self.observe()['faults']
        self.assertIn('cache:stale_receipt', faults)
        self.assertNotIn('cache:stale_receipt:green_receipt', faults)

    def test_typed_safe_deferrals_are_visible_without_native_failure(self):
        for reason, code in [('safe_skips', 0), ('budget_deferred', 2), ('budget_deferred', 3)]:
            with self.subTest(reason=reason, code=code):
                self.payload.update(outcome='partial', ok=False, skipped_gate=1,
                                    reason=reason, native_exit_code=code)
                self.receipt.write_text(json.dumps(self.payload))
                with patch.object(sources, 'native_job', return_value={
                        'state': 'loaded', 'schedule': 'configured', 'last_exit_code': 3}):
                    result = sources.observe_local(self.host, self.now)
                retention = 'safety_retained' if reason == 'safe_skips' else 'budget_deferred'
                self.assertEqual(result['faults'], ['cache:partial:clear:retention:'+retention])
                self.assertEqual(result['state'], 'FAILING')  # degraded, never healthy

    def test_matching_budget_exit_two_is_known_deferral(self):
        self.payload.update(outcome='partial', ok=False, skipped_gate=1,
                            reason='budget_deferred', native_exit_code=2)
        self.receipt.write_text(json.dumps(self.payload))
        with patch.object(sources, 'native_job', return_value={
                'state': 'loaded', 'schedule': 'configured', 'last_exit_code': 2}):
            record = sources.observe_local(self.host, self.now)
        self.assertEqual(record['faults'], ['cache:partial:clear:retention:budget_deferred'])
        self.payload.update(native_exit_code=3)
        self.receipt.write_text(json.dumps(self.payload))
        with patch.object(sources, 'native_job', return_value={
                'state': 'loaded', 'schedule': 'configured', 'last_exit_code': 2}):
            record = sources.observe_local(self.host, self.now)
        self.assertIn('cache:native_last_exit:2', record['faults'])

    def test_untyped_post_mutation_partials_keep_fault_and_page(self):
        import copy
        import maintenance_monitor as monitor
        # These are exactly the wrapper's post-mutation failure shape;
        # error codes do not survive in a schema-1 wrapper receipt.
        for failure, skips, reason, native in [
                ('ineffective_reclaim', 0, 'partial', 3),
                ('apply_journal_failed', 0, 'partial', 3),
                ('unclassified_skipped_gate', 1, 'partial', 3),
                ('missing_reason', 1, None, 3),
                ('missing_native_exit', 1, 'partial', None)]:
            with self.subTest(failure=failure):
                self.payload.update(outcome='partial', ok=False, applied=1,
                                    failed=0, uncertain=0, skipped_gate=skips,
                                    reason=reason, native_exit_code=native)
                if failure == 'missing_reason':
                    self.payload.pop('reason')
                self.receipt.write_text(json.dumps(self.payload))
                with patch.object(sources, 'native_job', return_value={
                        'state': 'loaded', 'schedule': 'configured', 'last_exit_code': 3}):
                    record = sources.observe_local(self.host, self.now)
                self.assertIn('cache:partial:wrapper_outcome', record['faults'])
                self.assertIn('cache:native_last_exit:3', record['faults'])
                state = {'hosts': {'test': {'alerting': True, 'bad_streak': 0}}}
                self.assertEqual(monitor.policy([copy.deepcopy(record)], state, self.now), [])
                self.assertIn('ALERT', monitor.policy([copy.deepcopy(record)], state, self.now+3600)[0])
                self.assertNotIn('RECOVERY', '\n'.join(monitor.policy([record], state, self.now+7200)))

    def test_native_apply_failed_is_not_reinterpreted_as_safe_skips(self):
        self.payload.update(outcome='failed', ok=False, skipped_gate=1,
                            reason='native_apply_failed', native_exit_code=3)
        result = self.observe()
        self.assertIn('cache:failed:wrapper_outcome', result['faults'])
        self.payload.update(outcome='partial')
        self.assertIn('cache:partial:wrapper_outcome', self.observe()['faults'])

    def test_inconsistent_stale_green_receipt_is_not_digest_only(self):
        self.payload.update(failed=1)
        self.now += 10000
        self.assertEqual(self.observe()['faults'], ['cache:stale_receipt'])

    def test_unfinished_not_recovery(self):
        self.payload.update(outcome='running', completed_at=None, native_exit_code=None, ok=False)
        self.now = sources.timestamp('2026-09-22T00:10:00Z')
        self.assertEqual(self.observe()['state'], 'PENDING')
        self.now += 2000
        self.assertEqual(self.observe()['state'], 'FAILING')

    def test_missing_job_not_healthy_receipt(self):
        self.receipt.write_text(json.dumps(self.payload))
        with patch.object(sources, 'native_job', return_value={'state': 'not_loaded', 'schedule': 'unknown'}):
            self.assertEqual(sources.observe_local(self.host, self.now)['state'], 'FAILING')

    def test_launchd_reports_direct_state_and_bounded_assurance(self):
        calls = []
        def run(argv):
            calls.append(argv)
            return 0, '\tstate = not running\n\truns = 8\n\tlast exit code = 75\n\tlast exit reason = OS_REASON_CODESIGNING\n\t\tstate = active\n'
        result = sources.native_job(self.job, run)
        self.assertEqual(result['last_exit_code'], 75)
        self.assertEqual(result['activity'], 'not running')
        self.assertEqual(result['last_exit_reason'], 'OS_REASON_CODESIGNING')
        self.assertEqual(result['native_reason'], 'OS_REASON_CODESIGNING')
        self.assertEqual(result['schedule'], 'configured')
        self.assertEqual(calls[0][1], 'print')
        self.assertEqual(sources.native_job(self.job, lambda _: (113, ''))['state'], 'not_loaded')
        self.assertEqual(sources.native_job(self.job, lambda _: (1, ''))['state'], 'unknown')

    def test_launchd_spawn_failure_is_top_level_and_numeric_exit_is_required(self):
        nested = '\tstate = running\n\tlast exit code = (null)\n\t\tstate = spawn failed\n'
        result = sources.native_job(self.job, lambda _: (0, nested))
        self.assertEqual(result['state'], 'loaded')
        self.assertEqual(result['activity'], 'running')
        self.assertIsNone(result['last_exit_code'])
        failed = sources.native_job(self.job, lambda _: (0, '\tjob state = spawn failed\n\t\tstate = active\n'))
        self.assertEqual(failed['state'], 'spawn_failed')
        self.assertEqual(failed['activity'], 'unknown')

    def test_spawn_failure_and_codesigning_reason_fail_fresh_receipt(self):
        self.receipt.write_text(json.dumps(self.payload))
        with patch.object(sources, 'native_job', return_value={
                'state': 'spawn_failed', 'activity': 'not running',
                'schedule': 'configured', 'native_reason': 'OS_REASON_CODESIGNING'}):
            result = sources.observe_local(self.host, self.now)
        self.assertEqual(result['state'], 'FAILING')
        self.assertIn('cache:native_spawn_failed', result['faults'])
        self.assertIn('cache:native_reason:OS_REASON_CODESIGNING', result['faults'])

    def test_native_observer_budget_is_explicit_and_still_reads_receipt(self):
        self.receipt.write_text(json.dumps(self.payload))
        self.host['scopes'] = ['cache', 'other']
        self.host['receipt_paths']['other'] = str(self.root/'other.json')
        (self.root/'other.json').write_text(json.dumps(self.payload | {'class': 'other'}))
        self.host['native_jobs']['other'] = dict(self.job, unit='other.cleanup', plist_path=str(self.plist))
        calls = []
        with patch.object(sources, 'native_job', side_effect=lambda spec: calls.append(spec['unit']) or {
                'state': 'loaded', 'schedule': 'configured'}):
            ticks = iter((100, 101, 126))
            result = sources.observe_local(self.host, self.now, monotonic=lambda: next(ticks))
        self.assertEqual(calls, ['example.cleanup'])
        self.assertEqual(result['state'], 'FAILING')
        self.assertEqual(result['rows'][1]['native_job']['observation_error'], 'native_observer_budget_exhausted')
        self.assertIn('other:schedule_unknown:unknown', result['faults'])

    def test_systemd_headless_observation(self):
        calls = []
        def run(argv):
            calls.append(argv)
            return (0, 'LoadState=loaded\nActiveState=active\nLastTriggerUSec=yesterday\n') if 'cleanup.timer' in argv else (0, 'LoadState=loaded\nActiveState=inactive\nExecMainStatus=2\nResult=exit-code\n')
        result = sources.native_job({'manager': 'systemd', 'domain': 'system', 'unit': 'cleanup.service', 'timer': 'cleanup.timer'}, run)
        self.assertEqual(result['state'], 'loaded')
        self.assertEqual(result['last_exit_code'], 2)
        self.assertEqual(result['schedule'], 'configured')
        self.assertTrue(all('--user' not in c for c in calls))

    def test_native_command_streams_and_bounds_output(self):
        with self.assertRaises(ValueError):
            sources.native_command([sys.executable, '-c', 'print("x" * 300000)'])

    def test_scope_coverage_and_no_symlink_receipts(self):
        sources.validate_host(self.host)
        self.host['scopes'].append('missing')
        with self.assertRaises(ValueError):
            sources.validate_host(self.host)
        with self.assertRaises(ValueError):
            sources.validate_host({'receipt_source': 'wrapper_v1', 'mode': 'local', 'scopes': ['cache'],
                                   'receipt_paths': {'cache': str(self.receipt)}, 'native_jobs': {}})
        with self.assertRaises(ValueError):
            sources.validate_host({'receipt_source': 'wrapper_v1', 'mode': 'local', 'scopes': ['cache'],
                                   'receipt_paths': {'cache': str(self.receipt)},
                                   'native_jobs': {'cache': {'manager': 'launchd'}}})
        target = self.root/'target'
        target.write_text('{}')
        self.receipt.symlink_to(target)
        with self.assertRaises(OSError):
            sources.read_document(self.receipt)


if __name__ == '__main__':
    unittest.main()
