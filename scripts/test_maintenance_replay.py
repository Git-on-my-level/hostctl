import copy
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import maintenance_monitor as monitor
import maintenance_sources as sources
from replay_maintenance_noise import replay

FIXTURE = Path(__file__).with_name('testdata')/'maintenance-noise-20261013.json'


class RetainedEvidenceReplay(unittest.TestCase):
    def setUp(self):
        self.fixture = json.loads(FIXTURE.read_text())

    def test_all_50_retained_outputs_keep_real_and_unknown_failures(self):
        result = replay(self.fixture)
        self.assertEqual(result['runs'], 50)
        self.assertEqual(result['recorded_counts'], {'ALERT': 16, 'ROLLUP': 2, 'RECOVERY': 1})
        self.assertEqual(result['candidate_alerts'], 13)
        self.assertEqual(len(result['suppressed']), 3)
        self.assertTrue(all(row['faults'] == ['whole_host:partial:blocked']
                            for row in result['suppressed']))
        # Historical stale receipts cannot be relabeled green using today's
        # receipts. Mixed failures and transport escalations stay visible.
        air = [row for row in result['preserved'] if row['host'] == 'm4-air']
        self.assertTrue(air)
        self.assertTrue(any('worktree-artifacts-swift:failed:wrapper_outcome' in row['faults'] for row in air))
        self.assertTrue(any('UNREACHABLE' == line.split()[3].split(':')[0]
                            for run in self.fixture['runs'] for line in run['lines']
                            if line.startswith('[hostctl] ALERT ')))

    def test_captured_swift_native_failure_still_alerts(self):
        receipt = next(row for row in self.fixture['current_wrapper_receipts']
                       if row['class'] == 'worktree-artifacts-swift')
        self.assertEqual(receipt['reason'], 'native_apply_failed')
        self.assertEqual(receipt['native_exit_code'], 3)
        self.assertEqual(receipt['skipped_gate'], 1)
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)/'receipt.json'
            path.write_text(json.dumps(receipt))
            scope = receipt['class']
            host = {'name': 'fixture-host', 'mode': 'local', 'scopes': [scope],
                    'receipt_source': 'wrapper_v1', 'receipt_paths': {scope: str(path)},
                    'native_jobs': {scope: {'manager': 'launchd'}},
                    'stale_after_seconds': 23400, 'max_run_seconds': 1800}
            now = sources.timestamp(receipt['completed_at'])+60
            with patch.object(sources, 'native_job', return_value={
                    'state': 'loaded', 'schedule': 'configured', 'last_exit_code': 3}):
                record = sources.observe_local(host, now)
            self.assertIn(scope+':failed:wrapper_outcome', record['faults'])
            state = {}
            monitor.policy([copy.deepcopy(record)], state, now)
            self.assertTrue(any('ALERT' in line for line in monitor.policy([record], state, now+3600)))


if __name__ == '__main__':
    unittest.main()
