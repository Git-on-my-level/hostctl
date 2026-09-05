"""The release smoke test must fail closed on absent or false features."""
import json
from pathlib import Path
import subprocess
import sys
import unittest


class NativeReleaseTests(unittest.TestCase):
    def test_feature_report(self):
        script = Path(__file__).with_name("check_native_release.py")
        for report, success in [({"result": {"native_keychain": True}}, True),
                                ({"result": {"native_keychain": False}}, False),
                                ({"result": {}}, False), ({"result": {"native_keychain": "true"}}, False), ({}, False)]:
            with self.subTest(report=report):
                completed = subprocess.run([sys.executable, str(script)],
                                           input=json.dumps(report), text=True,
                                           capture_output=True, timeout=5)
                self.assertEqual(completed.returncode == 0, success)
