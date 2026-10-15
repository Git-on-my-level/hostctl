import types
from pathlib import Path
import plistlib
import subprocess
import tempfile
import unittest

source=Path(__file__).with_name("install.sh").read_text().split("<<'HOSTCTL_LAUNCHD_PY'\n",1)[1].split("\nHOSTCTL_LAUNCHD_PY",1)[0]
reload=types.ModuleType("reload")
exec(compile(source,"install.sh:launchd","exec"),reload.__dict__)


class ReloadTests(unittest.TestCase):
    def fixture(self, home, marker=True, binary="/prefix/bin/hostctl"):
        p = Path(home)/"Library/LaunchAgents/dev.hostctl.storage-auto.plist"
        p.parent.mkdir(parents=True)
        raw = plistlib.dumps({"Label": "dev.hostctl.storage-auto", "ProgramArguments": [binary, "storage", "auto"]})
        if marker:
            raw = raw.replace(b"<dict>", b"<!-- hostctl-derived-v1 -->\n<dict>", 1)
        p.write_bytes(raw)

    def test_reloads_and_checks_cached_spawn_failure(self):
        for output, fails in [("runs = 1\nlast exit code = 0", False), ("job state = spawn failed", True), ("needs LWCR update", True)]:
            with self.subTest(output=output), tempfile.TemporaryDirectory() as home:
                self.fixture(home)
                calls = []
                def run(argv, **kw):
                    calls.append(argv)
                    return subprocess.CompletedProcess(argv, 0, "state = not running" if len(calls)==1 else output, "")
                if fails:
                    with self.assertRaisesRegex(RuntimeError, "spawn failure"):
                        reload.reload_agents(home, "/prefix/bin/hostctl", run)
                else:
                    reload.reload_agents(home, "/prefix/bin/hostctl", run)
                self.assertEqual([x[1] for x in calls], ["print", "bootout", "bootstrap", "kickstart", "print"])

    def test_never_touches_incumbent_or_wrong_binary(self):
        for marker, binary in [(False, "/prefix/bin/hostctl"), (True, "/foreign")]:
            with tempfile.TemporaryDirectory() as home:
                self.fixture(home, marker, binary)
                with self.assertRaises(RuntimeError):
                    reload.reload_agents(home, "/prefix/bin/hostctl", lambda *a, **k: self.fail("called launchctl"))

    def test_absent_agent_is_not_installed(self):
        with tempfile.TemporaryDirectory() as home:
            reload.reload_agents(home, "/prefix/bin/hostctl", lambda *a, **k: self.fail("called launchctl"))

    def test_running_job_is_never_stopped(self):
        with tempfile.TemporaryDirectory() as home:
            self.fixture(home)
            calls=[]
            def run(argv,**kwargs):
                calls.append(argv)
                return subprocess.CompletedProcess(argv,0,"state = running","")
            with self.assertRaisesRegex(RuntimeError,"is running"):
                reload.reload_agents(home,"/prefix/bin/hostctl",run)
            self.assertEqual([c[1] for c in calls],["print"])

    def test_failed_bootstrap_is_loud(self):
        with tempfile.TemporaryDirectory() as home:
            self.fixture(home)
            def run(argv,**kwargs):
                if argv[1]=='bootstrap':
                    raise subprocess.CalledProcessError(5,argv)
                return subprocess.CompletedProcess(argv,0,"state = not running","")
            with self.assertRaises(subprocess.CalledProcessError):
                reload.reload_agents(home,"/prefix/bin/hostctl",run)
