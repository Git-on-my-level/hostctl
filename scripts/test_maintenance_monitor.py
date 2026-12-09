import copy
import contextlib
from datetime import datetime, timezone
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock
import sys
import maintenance_monitor as monitor

class ReceiptMonitoring(unittest.TestCase):
    def setUp(self):
        self.host = dict(name="test-host", mode="local", scopes=["one", "two"], stale_after_seconds=3600, max_run_seconds=600)
        self.now = 1800000000
        self.at = datetime.fromtimestamp(self.now-10, timezone.utc).isoformat()
        self.row = dict(scope="one", receipt_verified=True, prescription_match="same", health=dict(healthy=True, status="healthy", state=dict(last=dict(outcome="succeeded", completed_at=self.at))))
        self.env = dict(command="storage.activity", ok=True, limits=dict(limited=False), result=dict(coverage="prescribed_auto_classes", rows=[self.row, dict(self.row, scope="two")]))
    def test_each_expected_scope_must_answer(self):
        classified = monitor.classify(self.env, self.host, self.now)
        self.assertEqual(classified["state"], "GREEN")
        self.assertEqual([item["age_seconds"] for item in classified["scope_evidence"]], [10, 10])
        self.env["result"]["rows"].pop()
        self.assertIn("two:receipt_unavailable", monitor.classify(self.env, self.host, self.now)["faults"])

    def test_newer_or_refused_admission_cannot_hide_old_success(self):
        env = copy.deepcopy(self.env)
        env["result"]["admission_coverage"] = "eligible_auto_attempts_after_ready_and_claim_gates"
        for row in env["result"]["rows"]:
            row.update(admission_verified=True, admission={
                "outcome": "admitted", "started_at": self.at,
                "completed_at": self.at,
            })
        self.assertEqual(monitor.classify(env, self.host, self.now)["state"], "GREEN")

        refused = copy.deepcopy(env)
        refused["result"]["rows"][0]["admission"] = {
            "outcome": "refused", "started_at":
            datetime.fromtimestamp(self.now - 1, timezone.utc).isoformat(),
            "completed_at": datetime.fromtimestamp(self.now, timezone.utc).isoformat(),
        }
        result = monitor.classify(refused, self.host, self.now)
        self.assertIn("one:admission_refused:unknown", result["faults"])

        newer = copy.deepcopy(env)
        newer["result"]["rows"][0]["admission"] = {
            "outcome": "admitted", "started_at":
            datetime.fromtimestamp(self.now - 1, timezone.utc).isoformat(),
            "completed_at": datetime.fromtimestamp(self.now, timezone.utc).isoformat(),
        }
        result = monitor.classify(newer, self.host, self.now)
        self.assertIn("one:admission_newer_than_receipt", result["faults"])

    def test_admission_refusal_survives_missing_execution_receipt(self):
        env = copy.deepcopy(self.env)
        env["result"]["admission_coverage"] = "eligible_auto_attempts_after_ready_and_claim_gates"
        row = env["result"]["rows"][0]
        row.update(
            receipt_verified=False,
            health={"healthy": False, "status": "indeterminate", "state": {"last": {}}},
            admission_verified=True,
            admission={
                "outcome": "refused",
                "code": "storage_lock_busy",
                "started_at": datetime.fromtimestamp(self.now - 1, timezone.utc).isoformat(),
                "completed_at": datetime.fromtimestamp(self.now, timezone.utc).isoformat(),
            },
        )
        result = monitor.classify(env, self.host, self.now)
        self.assertIn("one:receipt_unavailable", result["faults"])
        self.assertIn("one:admission_refused:storage_lock_busy", result["faults"])
        self.assertEqual(result["maintenance_state"], "UNKNOWN")
        self.assertEqual(result["admission_evidence"][0]["code"], "storage_lock_busy")
        self.assertFalse(result["scope_evidence"][0]["receipt_verified"])
        self.assertIsNone(result["scope_evidence"][0]["outcome"])

    def test_wrapper_source_is_normalized_with_scope_age_evidence(self):
        wrapper_host = dict(self.host, receipt_source="wrapper_v1")
        source_record = {
            "state": "GREEN", "faults": [], "pending": [],
            "rows": [{"scope": "one", "receipt_verified": True,
                       "outcome": "succeeded", "completed_at": self.at}],
            "receipt_source": "wrapper_v1",
        }
        with mock.patch("maintenance_sources.observe_local", return_value=source_record):
            record = monitor.gather(wrapper_host, self.now)
        self.assertEqual(record["observation_status"], "verified")
        self.assertEqual(record["maintenance_state"], "GREEN")
        self.assertEqual(record["scope_evidence"][0]["age_seconds"], 10)
    def test_unobserved_is_not_healthy(self):
        for replacement in [dict(receipt_verified=False), dict(prescription_match="different")]:
            env=copy.deepcopy(self.env);env["result"]["rows"][0].update(replacement)
            self.assertEqual(monitor.classify(env,self.host,self.now)["state"],"FAILING")
    def test_activity_retention_is_carried_to_fault_without_quieting_blockers(self):
        for status, execution, retention in [
                ('partial', 'clear', 'safety_retained'),
                ('partial', 'clear', 'budget_deferred'),
                ('partial', 'clear', 'safety_and_budget'),
                ('partial', 'blocked', 'safety_retained'),
                ('no_progress', 'clear', 'budget_deferred'),
                ('partial', 'clear', 'unclassified')]:
            with self.subTest(status=status, execution=execution, retention=retention):
                env = copy.deepcopy(self.env)
                env['result']['rows'] = [env['result']['rows'][0]]
                env['result']['rows'][0]['health'].update(
                    healthy=False, status=status, assessment={'execution': execution, 'retention': retention})
                host = dict(self.host, scopes=['one'])
                record = monitor.classify(env, host, self.now)
                suffix = ':retention:'+retention if retention != 'unclassified' else ''
                self.assertEqual(record['faults'], ['one:'+status+':'+execution+suffix])
                state = {}
                monitor.policy([record], state, self.now)
                lines = monitor.policy([record], state, self.now+3600)
                if status == 'partial' and execution == 'clear' and retention != 'unclassified':
                    self.assertEqual(lines, [])
                else:
                    self.assertTrue(any('ALERT' in line for line in lines))

    def test_partial_with_execution_fault_is_actionable(self):
        self.row["health"].update(healthy=False,status="partial",assessment=dict(execution="failed"))
        self.assertIn("one:partial:failed",monitor.classify(self.env,self.host,self.now)["faults"])
    def test_unfinished_not_recovery(self):
        self.row["health"]["state"]["last"]=dict(outcome="running",started_at=self.at)
        rec=monitor.classify(self.env,self.host,self.now)
        self.assertEqual(rec["state"],"PENDING")
        state={"hosts":{"test-host":{"alerting":True}}}
        self.assertEqual(monitor.policy([rec],state,self.now),[])
        self.assertTrue(state["hosts"]["test-host"]["alerting"])
        self.assertEqual(monitor.classify(self.env,self.host,self.now+601)["state"],"FAILING")
    def test_pending_breaks_failure_confirmation_streak(self):
        bad=dict(host="test-host",state="FAILING",faults=["one:failed"])
        pending=dict(host="test-host",state="PENDING",faults=[])
        state={}
        self.assertEqual(monitor.policy([bad],state,self.now),[])
        self.assertEqual(monitor.policy([pending],state,self.now+60),[])
        self.assertEqual(monitor.policy([bad],state,self.now+120),[])
        self.assertIn("ALERT",monitor.policy([bad],state,self.now+180)[0])
    def test_paging_confirmation_dedupe_and_recovery(self):
        rec=dict(host="test-host",state="FAILING",faults=["one:failed"]);state={}
        self.assertEqual(monitor.policy([rec],state,self.now),[])
        self.assertIn("ALERT",monitor.policy([rec],state,self.now+60)[0])
        self.assertEqual(monitor.policy([rec],state,self.now+120),[])
        self.assertIn("DIGEST",monitor.policy([rec],state,self.now+86500)[0])
        rec.update(state="GREEN",faults=[])
        self.assertIn("RECOVERY",monitor.policy([rec],state,self.now+86600)[0])

    def test_verified_observation_is_retained_and_transport_failure_is_historical(self):
        green = monitor.classify(self.env, self.host, self.now)
        state = {"hosts": {}}
        self.assertEqual(monitor.policy([green], state, self.now), [])
        old = state["hosts"]["test-host"]["last_verified_observation"]
        self.assertEqual(old["state"], "GREEN")
        self.assertEqual(old["observed_at"], green["observed_at"])

        with mock.patch.object(monitor, "run_bounded", return_value=(None, "ssh_timeout")):
            unavailable = monitor.gather(dict(self.host, mode="ssh"), self.now + 120)
        self.assertEqual(unavailable["state"], "UNREACHABLE")
        self.assertEqual(unavailable["maintenance_state"], "UNKNOWN")
        self.assertEqual(unavailable["availability"], "unavailable")
        self.assertEqual(unavailable["availability_fault"], "ssh_timeout")
        self.assertEqual(monitor.policy([unavailable], state, self.now + 120), [])
        historical = unavailable["last_verified_observation"]
        self.assertTrue(historical["historical"])
        self.assertEqual(historical["state"], "GREEN")
        self.assertEqual(historical["age_seconds"], 120)
        self.assertEqual([item["age_seconds"] for item in historical["scope_evidence"]], [130, 130])
        # An unavailable host must not be mistaken for a recovery.
        self.assertNotIn("RECOVERY", " ".join(monitor.policy([unavailable], state, self.now + 180)))
        # Transport failures no longer page by themselves (digest-only);
        # escalation needs 4+ consecutive checks of a host that stays dark.
        self.assertFalse(state["hosts"]["test-host"]["alerting"])
        # Nothing was paging, so the return to green is silent here.
        green_again = monitor.classify(self.env, self.host, self.now + 240)
        self.assertEqual(monitor.policy([green_again], state, self.now + 240), [])

    def test_legacy_alert_state_survives_unverified_observation(self):
        state = {"hosts": {"test-host": {
            "alerting": True,
            "bad_streak": 2,
            "failure_signature": "UNREACHABLE:activity_unavailable",
            "last_alerted_at": self.at,
        }}}
        # Transport faults are digest-only now: a legacy armed alert closes
        # quietly. The streak survives, so if the host stays dark the
        # 4-check escalation re-pages it.
        rec = {"host": "test-host", "state": "UNREACHABLE",
               "faults": ["ssh_timeout"], "availability": "unavailable",
               "maintenance_state": "UNKNOWN"}
        self.assertEqual(monitor.policy([rec], state, self.now + 60), [])
        self.assertFalse(state["hosts"]["test-host"]["alerting"])
        self.assertEqual(state["hosts"]["test-host"]["bad_streak"], 3)
        # A page-worthy signature on a legacy-armed host still re-pages
        # immediately (streak already ≥2): narrowed, not page-worthy.
        rec["state"], rec["faults"] = "FAILING", ["activity_command_failed"]
        lines = monitor.policy([rec], state, self.now + 120)
        self.assertTrue(lines and "ALERT" in lines[0])
        self.assertTrue(state["hosts"]["test-host"]["alerting"])
        self.assertEqual(state["hosts"]["test-host"]["bad_streak"], 4)

    def test_green_stale_receipts_are_digest_only_until_48h(self):
        rec = dict(host="test-host", state="FAILING",
                   faults=["one:stale_receipt:green_receipt", "two:stale_receipt:green_receipt"],
                   availability="available", maintenance_state="FAILING")
        state = {}
        # Rapid checks cannot manufacture 48 hours of schedule drift.
        for i in range(60):
            self.assertEqual(monitor.policy([dict(rec)], state, self.now+i), [])
        self.assertFalse(state["hosts"]["test-host"].get("alerting"))
        self.assertEqual(monitor.policy([dict(rec)], state, self.now+48*3600-1), [])
        lines = monitor.policy([dict(rec)], state, self.now+48*3600)
        self.assertTrue(lines and "ALERT" in lines[0])
        self.assertTrue(state["hosts"]["test-host"]["escalated"])
        self.assertEqual(monitor.policy([dict(rec)], state, self.now+48*3600+1), [])
        self.assertIn("ALERT", monitor.policy([dict(rec)], state, self.now+72*3600)[0])

    def test_pending_breaks_green_stale_clock_without_recovering(self):
        rec = dict(host="test-host", state="FAILING",
                   faults=["one:stale_receipt:green_receipt"], availability="available")
        state = {}
        monitor.policy([rec], state, self.now)
        monitor.policy([dict(host="test-host", state="PENDING", faults=[])], state, self.now+47*3600)
        self.assertNotIn("green_stale_since", state["hosts"]["test-host"])
        self.assertEqual(monitor.policy([rec], state, self.now+48*3600), [])

    def test_stale_success_label_cannot_hide_execution_failure(self):
        self.row['health'].update(healthy=False, status='stale', assessment={'execution': 'failed'})
        record = monitor.classify(self.env, self.host, self.now+7200)
        self.assertIn('one:stale_or_invalid_time', record['faults'])
        state = {}
        monitor.policy([record], state, self.now+7200)
        self.assertTrue(any('ALERT' in line for line in monitor.policy([record], state, self.now+10800)))

    def test_green_stale_alongside_real_fault_still_pages(self):
        rec = dict(host="test-host", state="FAILING",
                   faults=["one:stale_receipt:green_receipt", "two:failed:wrapper_outcome"],
                   availability="available", maintenance_state="FAILING")
        state = {}
        self.assertEqual(monitor.policy([dict(rec)], state, self.now), [])
        self.assertIn("ALERT", monitor.policy([dict(rec)], state, self.now + 60)[0])

    def test_blocked_partial_pages_on_second_check(self):
        rec = dict(host="test-host", state="FAILING",
                   faults=["whole_host:partial:blocked"],
                   availability="available", maintenance_state="FAILING")
        state = {}
        self.assertEqual(monitor.policy([dict(rec)], state, self.now), [])
        self.assertIn("ALERT", monitor.policy([dict(rec)], state, self.now+3600)[0])

    def test_transport_and_command_failures_are_distinct(self):
        with mock.patch.object(monitor, "run_bounded", return_value=(None, "ssh_timeout")):
            timeout = monitor.gather(dict(self.host, mode="ssh"), self.now)
        with mock.patch.object(monitor, "run_bounded", return_value=(23, b"")):
            failed = monitor.gather(self.host, self.now)
        with mock.patch.object(monitor, "run_bounded", return_value=(0, b"not json")):
            invalid = monitor.gather(self.host, self.now)
        self.assertEqual(timeout["availability"], "unavailable")
        self.assertEqual(timeout["faults"], ["ssh_timeout"])
        self.assertEqual(failed["availability"], "available")
        self.assertEqual(failed["faults"], ["activity_command_failed"])
        self.assertEqual(invalid["availability"], "available")
        self.assertEqual(invalid["faults"], ["activity_invalid_envelope"])

    def test_optional_scheduler_observation_is_separate_but_actionable(self):
        scheduler = {
            "command": "capabilities.supervisor", "ok": True,
            "limits": {"limited": False}, "result": {"state": {
                "available": True, "installed": True, "loaded": False,
                "drift": [{"property": "content"}],
            }},
        }
        host = dict(self.host, supervisor_source="hostctl")
        with mock.patch.object(monitor, "run_bounded", side_effect=[
                (0, json.dumps(self.env).encode()),
                (0, json.dumps(scheduler).encode()),
        ]):
            record = monitor.gather(host, self.now)
        self.assertEqual(record["observation_status"], "verified")
        self.assertEqual(record["state"], "FAILING")
        self.assertEqual(record["maintenance_state"], "GREEN")
        self.assertEqual(record["scheduler"]["status"], "verified")
        self.assertIn("scheduler:not_loaded", record["faults"])
        self.assertIn("scheduler:drift", record["faults"])

    def test_scheduler_probe_transport_failure_does_not_erase_activity_observation(self):
        host = dict(self.host, supervisor_source="hostctl")
        with mock.patch.object(monitor, "run_bounded", side_effect=[
                (0, json.dumps(self.env).encode()),
                (None, "ssh_timeout"),
        ]):
            record = monitor.gather(dict(host, mode="ssh"), self.now)
        self.assertEqual(record["observation_status"], "verified")
        self.assertEqual(record["state"], "FAILING")
        self.assertEqual(record["maintenance_state"], "GREEN")
        self.assertEqual(record["scheduler"]["availability"], "unavailable")
        self.assertIn("scheduler:ssh_timeout", record["faults"])
        state = {"hosts": {}}
        monitor.policy([record], state, self.now)
        with mock.patch.object(monitor, "run_bounded", return_value=(None, "ssh_timeout")):
            unavailable = monitor.gather(dict(host, mode="ssh"), self.now + 60)
        monitor.policy([unavailable], state, self.now + 60)
        historical = unavailable["last_verified_observation"]
        self.assertEqual(historical["state"], "GREEN")
        self.assertEqual(historical["maintenance_state"], "GREEN")
        self.assertEqual(historical["monitor_state"], "FAILING")

    def test_scheduler_fault_cannot_be_masked_by_pending_activity(self):
        pending_env = copy.deepcopy(self.env)
        pending_env["result"]["rows"][0]["health"]["state"]["last"] = {
            "outcome": "running", "started_at": self.at,
        }
        scheduler = {
            "command": "capabilities.supervisor", "ok": True,
            "limits": {"limited": False}, "result": {"state": {
                "available": True, "installed": True, "loaded": False, "drift": [],
            }},
        }
        with mock.patch.object(monitor, "run_bounded", side_effect=[
                (0, json.dumps(pending_env).encode()),
                (0, json.dumps(scheduler).encode()),
        ]):
            record = monitor.gather(dict(self.host, supervisor_source="hostctl"), self.now)
        self.assertEqual(record["state"], "FAILING")
        self.assertEqual(record["maintenance_state"], "PENDING")
        state = {"hosts": {}}
        self.assertEqual(monitor.policy([record], state, self.now), [])
        self.assertIn("ALERT", monitor.policy([record], state, self.now + 1)[0])

    def test_bounded_probe_stops_output_and_timeout(self):
        code = "import sys; sys.stdout.write('x' * 4097); sys.stdout.flush()"
        result, reason = monitor.run_bounded([sys.executable, "-c", code], timeout=2,
                                             max_bytes=4096)
        self.assertIsNone(result)
        self.assertEqual(reason, "activity_output_limit")

        code = "import time; time.sleep(2)"
        result, reason = monitor.run_bounded([sys.executable, "-c", code], timeout=0.05)
        self.assertIsNone(result)
        self.assertEqual(reason, "hostctl_timeout")

    def test_observe_only_does_not_write_state(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config = root / "fleet.json"
            state = root / "state.json"
            config.write_text(json.dumps({"hosts": [self.host]}))
            before = {"hosts": {"test-host": {"alerting": True}}}
            state.write_text(json.dumps(before))
            with mock.patch.object(monitor, "gather", return_value=monitor.classify(self.env, self.host, self.now)), \
                    mock.patch.object(sys, "argv", ["monitor", "--config", str(config), "--state", str(state), "--observe-only", "--json"]), \
                    contextlib.redirect_stdout(io.StringIO()):
                monitor.main()
            self.assertEqual(json.loads(state.read_text()), before)


class TimestampAndSchedulerFalseFaults(unittest.TestCase):
    def test_python39_fractional_seconds_are_not_stale(self):
        parsed = monitor.stamp("2026-09-23T00:13:07.44358Z")
        six = monitor.stamp("2026-09-23T00:13:07.443580Z")
        self.assertIsNotNone(parsed)
        self.assertEqual(parsed, six)

    def test_ambiguous_scheduler_does_not_page_a_green_receipt(self):
        record = {"maintenance_state": "GREEN", "faults": []}
        scheduler = {
            "faults": ["scheduler:unavailable"],
            "evidence": "system/dev.hostctl.storage-auto.501 reported ambiguous native execution state",
        }
        self.assertEqual(monitor._actionable_scheduler_faults(record, scheduler), [])
        record["maintenance_state"] = "FAILING"
        self.assertEqual(monitor._actionable_scheduler_faults(record, scheduler), ["scheduler:unavailable"])


class ObserveOnlyImportMutation(unittest.TestCase):
    def test_config_refusal_does_not_write_module_bytecode(self):
        import os
        import shutil
        import subprocess
        import sys
        import tempfile
        from pathlib import Path
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = Path(__file__).parent
            for name in ("maintenance_monitor.py", "maintenance_sources.py"):
                shutil.copyfile(source / name, root / name)
            config = root / "config.json"
            config.write_text('{"hosts": []}')
            env = os.environ.copy()
            env.pop("PYTHONDONTWRITEBYTECODE", None)
            result = subprocess.run([sys.executable, str(root / "maintenance_monitor.py"),
                "--config", str(config), "--observe-only", "--json"],
                env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse((root / "__pycache__").exists())


class AlertNoisePolicy(unittest.TestCase):
    def _run(self, faults, state, now, st="FAILING"):
        rec = dict(host="test-host", state=st, faults=list(faults),
                   maintenance_state="FAILING" if st == "FAILING" else "UNKNOWN",
                   availability="unavailable" if st == "UNREACHABLE" else "available")
        return monitor.policy([rec], state, now)

    def test_clean_partial_never_pages_and_closes_quietly(self):
        state = {"hosts": {"test-host": {
            "alerting": True, "failure_signature": "FAILING:whole_host:partial:failed"}}}
        self.assertEqual(self._run(["whole_host:partial:clear:retention:safety_retained"], state, 1800000000), [])
        self.assertFalse(state["hosts"]["test-host"]["alerting"])

    def test_lone_ssh_failure_does_not_page(self):
        state = {}
        self.assertEqual(
            self._run(["ssh_or_command_failed"], state, 1800000000, st="UNREACHABLE"), [])

    def test_reachable_host_in_clean_partial_never_escalates(self):
        state = {}
        for i in range(8):
            self.assertEqual(
                self._run(["whole_host:partial:clear:retention:safety_retained"], state, 1800000000+i*3600), [])
        self.assertFalse(state["hosts"]["test-host"].get("escalated", False))

    def test_only_explicit_retention_can_quiet_partial_execution(self):
        for retention in ('safety_retained', 'budget_deferred', 'safety_and_budget'):
            state = {}
            for i in range(72):
                self.assertEqual(self._run(['whole_host:partial:clear:retention:'+retention],
                                           state, 1800000000+i*3600), [])
        for fault in ('partial:blocked', 'partial:clear', 'partial:clear:retention:unclassified',
                      'partial:blocked:retention:safety_retained',
                      'no_progress:clear', 'no_progress:blocked',
                      'no_progress:clear:retention:safety_retained'):
            with self.subTest(fault=fault):
                state = {}
                alerts = []
                for i in range(72):
                    alerts.extend(self._run(['whole_host:'+fault], state, 1800000000+i*3600))
                self.assertTrue(any('ALERT' in line for line in alerts))
                self.assertFalse(any('RECOVERY' in line for line in alerts))

    def test_persistent_unreachability_escalates_once_per_day(self):
        state = {}
        now = 1800000000
        for i in range(3):
            self.assertEqual(
                self._run(["ssh_or_command_failed"], state, now+i*3600, st="UNREACHABLE"), [])
        escalated = self._run(["ssh_or_command_failed"], state, now+3*3600, st="UNREACHABLE")
        self.assertTrue(escalated and "ALERT" in escalated[0])
        for i in range(4, 27):
            self.assertEqual(
                self._run(["ssh_or_command_failed"], state, now+i*3600, st="UNREACHABLE"), [])
        reescalated = self._run(["ssh_or_command_failed"], state, now+27*3600, st="UNREACHABLE")
        self.assertTrue(reescalated and "ALERT" in reescalated[0])

    def test_reachable_degradation_does_not_preconfirm_dark_outage(self):
        state = {}
        now = 1800000000
        for i in range(5):
            self._run(['whole_host:partial:clear:retention:safety_retained'], state, now+i*3600)
        for i in range(3):
            self.assertEqual(self._run(['ssh_timeout'], state, now+(i+5)*3600, st='UNREACHABLE'), [])
        self.assertIn('ALERT', self._run(['ssh_timeout'], state, now+8*3600, st='UNREACHABLE')[0])
        # A reachable pending snapshot breaks transport confirmation too.
        monitor.policy([dict(host='test-host', state='PENDING', faults=[])], state, now+9*3600)
        self.assertEqual(state['hosts']['test-host']['dark_streak'], 0)
        self.assertEqual(self._run(['ssh_timeout'], state, now+10*3600, st='UNREACHABLE'), [])

    def test_pending_hosts_cannot_make_a_green_rollup(self):
        pending = dict(host='pending', state='PENDING', faults=[], maintenance_state='PENDING')
        green = dict(host='green', state='GREEN', faults=[], maintenance_state='GREEN')
        for records, count in [([pending], '0/1'), ([green, pending], '1/2')]:
            line = monitor.maybe_rollup(records, {}, 1800000000)
            self.assertIn('fleet=DEGRADED', line)
            self.assertIn(count+' hosts green', line)
            self.assertIn('pending PENDING', line)

    def test_rollup_discloses_truncated_faults(self):
        bad = dict(host='bad', state='FAILING', faults=['scope:'+('x'*100), 'other:failed'],
                   maintenance_state='FAILING')
        self.assertIn('[truncated]', monitor.maybe_rollup([bad], {}, 1800000000))

    def test_recovery_after_escalation_announces_once(self):
        state = {}
        now = 1800000000
        for i in range(4):
            self._run(["ssh_or_command_failed"], state, now+i*3600, st="UNREACHABLE")
        recovery = monitor.policy(
            [dict(host="test-host", state="GREEN", faults=[], maintenance_state="GREEN",
                  availability="available")], state, now+5*3600)
        self.assertIn("RECOVERY", " ".join(recovery))

    def test_mixed_fault_still_pages_after_two_checks(self):
        faults = ["whole_host:partial:clear:retention:safety_retained", "whole_host:stale_or_invalid_time"]
        state = {}
        self.assertEqual(self._run(faults, state, 1800000000), [])
        self.assertIn("ALERT", self._run(faults, state, 1800000600)[0])

    def test_daily_rollup_green_and_degraded(self):
        green = dict(host="a", state="GREEN", faults=[], maintenance_state="GREEN")
        bad = dict(host="b", state="FAILING", faults=["whole_host:partial:clear:retention:safety_retained"],
                   maintenance_state="FAILING")
        state = {}
        self.assertIn("ROLLUP fleet=DEGRADED", monitor.maybe_rollup([green, bad], state, 1800000000))
        self.assertEqual(monitor.maybe_rollup([green, bad], state, 1800003600), None)
        self.assertIn("ROLLUP fleet=GREEN", monitor.maybe_rollup([green, green], state, 1800003700))



class StorageSLOTests(unittest.TestCase):
    def test_capacity_success_and_failure_slos_are_independent(self):
        now = 1800000000
        slo = dict(target_free_gib=500, success_within_seconds=7200, max_consecutive_failures=2)
        state = dict(last=dict(free_bytes_after=500*2**30), last_success_at=datetime.fromtimestamp(now-10, timezone.utc).isoformat(), consecutive_failures=2)
        self.assertEqual(monitor.storage_slo_faults(state, slo, now), [])
        for field, value, fault in [("capacity", 499*2**30, "free_below_target"), ("success", None, "successful_run_overdue"), ("failures", 3, "failed_run_streak")]:
            bad = copy.deepcopy(state)
            if field == "capacity": bad["last"]["free_bytes_after"] = value
            elif field == "success": bad["last_success_at"] = value
            else: bad["consecutive_failures"] = value
            faults = monitor.storage_slo_faults(bad, slo, now)
            self.assertEqual(len(faults), 1)
            self.assertIn(fault, faults[0])
            self.assertFalse(monitor._digest_only(faults))

    def test_cleanup_goal_does_not_change_paging_target(self):
        now = 1800000000
        slo = dict(target_free_gib=500, success_within_seconds=7200, max_consecutive_failures=2)
        state = dict(last=dict(free_bytes_after=550*2**30, target_free_bytes=500*2**30,
                               goal_free_bytes=931*2**30, next_action="continue"),
                     last_success_at=datetime.fromtimestamp(now-10, timezone.utc).isoformat(), consecutive_failures=0)
        self.assertEqual(monitor.storage_slo_faults(state, slo, now), [])
        state["last"]["free_bytes_after"] = 499*2**30
        self.assertEqual(monitor.storage_slo_faults(state, slo, now), ["storage_slo:free_below_target_or_unknown"])

    def test_silent_stop_with_previously_green_receipt_pages(self):
        now = 1800000000
        slo = dict(target_free_gib=500, success_within_seconds=7200, max_consecutive_failures=2)
        state = dict(last=dict(free_bytes_after=600*2**30), last_success_at=datetime.fromtimestamp(now-7201, timezone.utc).isoformat(), consecutive_failures=0)
        faults = monitor.storage_slo_faults(state, slo, now)
        self.assertEqual(faults, ["storage_slo:successful_run_overdue"])
        self.assertFalse(monitor._digest_only(faults))

class AdmissionSkipTests(unittest.TestCase):
    def test_already_running_skip_does_not_look_like_failure(self):
        now = 1800000000
        at = datetime.fromtimestamp(now-1, timezone.utc).isoformat()
        row = dict(admission_verified=True, admission=dict(outcome="skipped", started_at=at, completed_at=at))
        faults, evidence = monitor._admission_observation("whole_host", row, datetime.fromtimestamp(now-100, timezone.utc).isoformat(), now, True)
        self.assertEqual(faults, [])
        self.assertEqual(evidence["outcome"], "skipped")

    def test_sustained_lock_contention_skips_fault(self):
        now = 1800000000
        at = datetime.fromtimestamp(now-1, timezone.utc).isoformat()
        receipt = datetime.fromtimestamp(now-100, timezone.utc).isoformat()
        for skips, want in ((2, []), (3, ["whole_host:admission_lock_starved"])):
            row = dict(admission_verified=True, admission=dict(
                outcome="skipped", code="storage_auto_lock_contended", started_at=at, completed_at=at,
                consecutive_lock_skips=skips))
            faults, evidence = monitor._admission_observation("whole_host", row, receipt, now, True)
            self.assertEqual(faults, want)
            self.assertEqual(evidence["consecutive_lock_skips"], skips)

class DeliveryTextTests(unittest.TestCase):
    def test_faults_read_as_english_without_cutting_a_word(self):
        self.assertEqual(monitor.explain_fault("whole_host:admission_lock_starved"),
                         "cleanup keeps skipping, storage lock busy")
        self.assertEqual(monitor.explain_fault("whole_host:admission_invalid_outcome"),
                         "admission result unrecognized")
        self.assertEqual(monitor.explain_fault("whole_host:stale_or_invalid_time"),
                         "receipt stale or time invalid")
        self.assertEqual(monitor.explain_fault("worktree-artifacts-swift:failed:wrapper_outcome"),
                         "worktree-artifacts-swift: cleanup failed")
        self.assertEqual(monitor.explain_fault("whole_host:admission_refused:open_handle"),
                         "admission refused (open handle)")
        long = "scope:" + ("x" * 100)
        self.assertNotIn("[truncated]", monitor.explain_fault(long))
        self.assertIn("x" * 20, monitor.explain_fault(long))

    def test_emitted_probe_faults_are_sentences(self):
        # These are the strings observe_supervisor and run_bounded store.
        # A scheduler: prefix on an already scheduler-named code must not
        # double the word, and a local timeout must not stay snake_case.
        cases = {
            "scheduler:scheduler_command_failed": "scheduler check failed",
            "scheduler:scheduler_ssh_or_command_failed": "scheduler check failed",
            "scheduler:hostctl_timeout": "scheduler check timed out",
            "scheduler:hostctl_unavailable": "scheduler check unavailable",
            "scheduler:activity_output_limit": "scheduler report too large",
            "hostctl_timeout": "activity check timed out",
            "hostctl_unavailable": "activity check unavailable",
            "activity_output_limit": "activity report too large",
        }
        for fault, text in cases.items():
            with self.subTest(fault=fault):
                self.assertEqual(monitor.explain_fault(fault), text)

    def test_alert_plus_rollup_is_one_message_and_does_not_repeat(self):
        records = [
            dict(host="m4-air", state="GREEN", faults=[], maintenance_state="GREEN"),
            dict(host="m4-mac-mini", state="GREEN", faults=[], maintenance_state="GREEN"),
            dict(host="omi-mac-mini", state="GREEN", faults=[], maintenance_state="GREEN"),
            dict(host="m5-mbp", state="FAILING", maintenance_state="FAILING", faults=[
                "scheduler:unavailable", "whole_host:prescription_not_current",
                "whole_host:stale_or_invalid_time"]),
            dict(host="m1-mac-studio", state="FAILING", maintenance_state="FAILING", faults=[
                "whole_host:admission_invalid_outcome", "whole_host:partial:failed"]),
        ]
        lines = [
            "[hostctl] ALERT m1-mac-studio FAILING:whole_host:admission_invalid_outcome,whole_host:partial:failed",
            monitor.rollup(records, "DEGRADED"),
        ]
        text = monitor.render_delivery(records, lines)
        self.assertNotIn("[truncated]", text)
        self.assertNotIn("FAILING:", text)
        self.assertNotIn("whole_host:", text)
        self.assertNotIn("[hostctl]", text)
        self.assertIn("Storage · 3/5 green", text)
        self.assertIn("m1-mac-studio · just started", text)
        self.assertIn("• admission result unrecognized", text)
        self.assertIn("• cleanup run failed", text)
        self.assertIn("• scheduler down", text)
        self.assertIn("• prescription out of date", text)
        self.assertEqual(text.count("m1-mac-studio"), 1)
        self.assertLess(text.index("just started"), text.index("m5-mbp"))

    def test_alert_without_rollup_still_names_the_host(self):
        rec = dict(host="m1-mac-studio", state="FAILING", faults=["whole_host:partial:failed"])
        text = monitor.render_delivery([rec], ["[hostctl] ALERT m1-mac-studio FAILING:whole_host:partial:failed"])
        self.assertTrue(text.startswith("Storage alert · m1-mac-studio"))
        self.assertIn("• cleanup run failed", text)

    def test_green_rollup_is_one_line(self):
        rec = dict(host="a", state="GREEN", faults=[], maintenance_state="GREEN")
        text = monitor.render_delivery([rec, rec], [monitor.rollup([rec, rec], "GREEN")])
        self.assertEqual(text, "Storage · all 2 hosts green")

    def test_retention_is_appended_to_the_execution_diagnosis_not_substituted(self):
        # Execution and retention are assessed independently; a retained item
        # must never hide that the run failed, blocked or made no progress.
        cases = {
            "whole_host:partial:failed:retention:safety_retained":
                "cleanup run failed; kept for safety",
            "whole_host:blocked:blocked:retention:budget_deferred":
                "cleanup blocked by an error; deferred, budget full",
            "whole_host:partial:blocked:retention:budget_deferred":
                "cleanup blocked; deferred, budget full",
            "whole_host:no_progress:clear:retention:safety_retained":
                "no bytes reclaimed; kept for safety",
            "whole_host:failed:uncertain:retention:safety_and_budget":
                "cleanup failed, result uncertain; kept for safety and budget",
            "docker-cache:no_progress:blocked:retention:safety_retained":
                "docker-cache: no progress, blocked; kept for safety",
        }
        for fault, text in cases.items():
            with self.subTest(fault=fault):
                self.assertEqual(monitor.explain_fault(fault), text)
        # Clear execution with proven retention stays the one benign phrase.
        self.assertEqual(monitor.explain_fault("whole_host:partial:clear:retention:safety_retained"),
                         "kept for safety")
        self.assertEqual(monitor.explain_fault("whole_host:partial:clear:retention:budget_deferred"),
                         "deferred, budget full")

    def test_every_activity_status_and_execution_is_phrased(self):
        # Store.Health() status x Run.Assess() execution, as classify() joins them.
        for status in ("partial", "blocked", "failed", "no_progress", "stale",
                       "indeterminate", "unavailable", "unfinished"):
            for execution in ("clear", "failed", "uncertain", "blocked", "unknown"):
                fault = "whole_host:%s:%s" % (status, execution)
                with self.subTest(fault=fault):
                    text = monitor.explain_fault(fault)
                    self.assertNotIn(":", text)
                    self.assertNotIn("kept for safety", text)

    def test_unknown_fault_shapes_show_the_raw_code(self):
        for fault in ("whole_host:mystery:clear", "whole_host:partial:clear:retention:unclassified",
                      "whole_host:partial:new_execution", "storage_slo:new_target",
                      "whole_host:partial:failed:retention:new_reason"):
            with self.subTest(fault=fault):
                self.assertEqual(monitor.explain_fault(fault), fault)

    def test_wrapper_faults_never_read_as_success(self):
        self.assertEqual(monitor.explain_fault("docker:succeeded:wrapper_outcome"),
                         "docker: cleanup reported succeeded but was not clean")
        self.assertEqual(monitor.explain_fault("docker:no_work:wrapper_outcome"),
                         "docker: cleanup reported no work but was not clean")
        self.assertEqual(monitor.explain_fault("docker:native_spawn_failed"),
                         "docker: native job failed to spawn")
        self.assertEqual(monitor.explain_fault("docker:schedule_unloaded:unknown"),
                         "docker: native job unloaded, schedule unknown")

    def test_capped_faults_say_how_many_more(self):
        faults = ["scope-%d:receipt_unavailable" % i for i in range(9)]
        rec = dict(host="h", state="FAILING", faults=faults)
        text = monitor.render_delivery([rec], ["[hostctl] ALERT h FAILING:" + ",".join(faults)])
        self.assertEqual(text.count("• scope-"), monitor._MAX_SHOWN_FAULTS)
        self.assertIn("• +3 more", text)

    def test_rollup_keeps_digest_hosts_and_recoveries(self):
        failing = dict(host="b", state="FAILING", maintenance_state="FAILING",
                       faults=["whole_host:partial:failed"])
        green = dict(host="a", state="GREEN", maintenance_state="GREEN", faults=[])
        lines = ["[hostctl] RECOVERY c -> GREEN",
                 "[hostctl] DIGEST b FAILING:whole_host:partial:failed",
                 monitor.rollup([green, failing], "DEGRADED")]
        text = monitor.render_delivery([green, failing], lines)
        self.assertIn("Storage · c recovered", text)
        self.assertIn("Storage · 1/2 green", text)
        self.assertIn("• cleanup run failed", text)
        self.assertEqual(text.count("\nb"), 1)

    def test_delivery_falls_back_to_raw_lines_instead_of_losing_the_page(self):
        lines = ["[hostctl] ALERT h FAILING:whole_host:partial:failed"]
        rec = dict(host="h", state="FAILING", faults=["whole_host:partial:failed"])
        original = monitor.render_delivery
        try:
            monitor.render_delivery = lambda records, lines: 1/0
            self.assertEqual(monitor._delivery_text([rec], lines), lines[0])
        finally:
            monitor.render_delivery = original

        class AsciiOut:
            encoding = "ascii"
        stdout = monitor.sys.stdout
        try:
            monitor.sys.stdout = AsciiOut()
            self.assertEqual(monitor._delivery_text([rec], lines), lines[0])
        finally:
            monitor.sys.stdout = stdout
        self.assertIn("Storage alert · h", monitor._delivery_text([rec], lines))


if __name__ == "__main__":
    unittest.main()
