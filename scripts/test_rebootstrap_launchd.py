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

    def test_retry_recovers_each_agent_after_interrupted_bootout(self):
        for interrupted in reload.LABELS:
            with self.subTest(label=interrupted), tempfile.TemporaryDirectory() as home:
                self.fixture(home)
                fixture = 'dev.hostctl.storage-auto'
                source = Path(home)/'Library/LaunchAgents'/f'{fixture}.plist'
                for label in reload.LABELS:
                    if label != fixture:
                        (source.parent/f'{label}.plist').write_bytes(source.read_bytes().replace(fixture.encode(),label.encode()))
                loaded = set(reload.LABELS)
                killed = False
                calls = []
                def run(argv, **kw):
                    nonlocal killed
                    verb = argv[1]
                    label = Path(argv[-1]).stem if verb == 'bootstrap' else argv[-1].split('/')[-1]
                    calls.append((verb,label))
                    if verb == 'print':
                        return subprocess.CompletedProcess(argv, 0 if label in loaded else 113, 'runs = 1\nlast exit code = 0', '')
                    if verb == 'bootout':
                        loaded.remove(label)
                        if label == interrupted and not killed:
                            killed = True
                            raise KeyboardInterrupt('simulated installer death')
                    if verb == 'bootstrap':
                        loaded.add(label)
                    return subprocess.CompletedProcess(argv, 0, '', '')
                with self.assertRaises(KeyboardInterrupt):
                    reload.reload_agents(home, '/prefix/bin/hostctl', run)
                self.assertNotIn(interrupted, loaded)
                calls.clear()
                reload.reload_agents(home, '/prefix/bin/hostctl', run)
                self.assertEqual(loaded, set(reload.LABELS))
                self.assertIn(('bootstrap',interrupted), calls)
                self.assertNotIn(('bootout',interrupted), calls)

    def test_claims_publisher_is_reloaded_before_the_tick_that_reads_it(self):
        self.assertLess(reload.LABELS.index('dev.hostctl.storage-claims'), reload.LABELS.index('dev.hostctl.storage-auto'))

    def test_transient_bootstrap_failure_is_recovered_immediately(self):
        with tempfile.TemporaryDirectory() as home:
            self.fixture(home)
            attempts = 0
            def run(argv, **kwargs):
                nonlocal attempts
                if argv[1] == 'bootstrap':
                    attempts += 1
                    if attempts == 1:
                        raise subprocess.CalledProcessError(5, argv)
                return subprocess.CompletedProcess(argv,0,'runs = 1\nlast exit code = 0','')
            reload.reload_agents(home, '/prefix/bin/hostctl', run)
            self.assertEqual(attempts,2)
