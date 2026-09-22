import copy
import unittest
import maintenance_monitor as monitor

class ReceiptMonitoring(unittest.TestCase):
    def setUp(self):
        self.host = dict(name="test-host", mode="local", scopes=["one", "two"], stale_after_seconds=3600, max_run_seconds=600)
        self.now = 1800000000
        from datetime import datetime, timezone
        self.at = datetime.fromtimestamp(self.now-10, timezone.utc).isoformat()
        self.row = dict(scope="one", receipt_verified=True, prescription_match="same", health=dict(healthy=True, status="healthy", state=dict(last=dict(outcome="succeeded", completed_at=self.at))))
        self.env = dict(command="storage.activity", ok=True, limits=dict(limited=False), result=dict(coverage="prescribed_auto_classes", rows=[self.row, dict(self.row, scope="two")]))
    def test_each_expected_scope_must_answer(self):
        self.assertEqual(monitor.classify(self.env, self.host, self.now)["state"], "GREEN")
        self.env["result"]["rows"].pop()
        self.assertIn("two:receipt_unavailable", monitor.classify(self.env, self.host, self.now)["faults"])
    def test_unobserved_is_not_healthy(self):
        for replacement in [dict(receipt_verified=False), dict(prescription_match="different")]:
            env=copy.deepcopy(self.env);env["result"]["rows"][0].update(replacement)
            self.assertEqual(monitor.classify(env,self.host,self.now)["state"],"FAILING")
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

if __name__=="__main__": unittest.main()
