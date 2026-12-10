"""merge-pr.sh is the merge gate: it must test the PR merged into current main,
record the result, and merge only on a fresh pass.

Every test runs against a throwaway git repository with a bare "origin" and
fake `gh` and `make` executables first on PATH. Nothing touches the network or
the repository this file lives in.
"""
from __future__ import annotations

import json
import os
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("merge-pr.sh").resolve()
PR = 7
IDENT_NAME = "hostctl-test"
IDENT_EMAIL = "hostctl-test@example.invalid"

FAKE_GH = textwrap.dedent(
    """\
    #!{python}
    import json, os, subprocess, sys
    argv = sys.argv[1:]
    with open(os.environ["FAKE_GH_LOG"], "a") as log:
        log.write(json.dumps(argv) + "\\n")
    with open(os.environ["FAKE_GH_SCENARIO"]) as handle:
        scenario = json.load(handle)

    if argv[:2] == ["pr", "view"]:
        pr = scenario["pr"]
        fields = argv[argv.index("--json") + 1]
        if fields == "state,isDraft,headRefOid":
            # The pre-landing re-read fails recheck_failures times first, the
            # way an exhausted GraphQL budget does; recheck_failure_hook runs
            # on the first failure, while the script waits.
            counter = os.environ["FAKE_GH_LOG"] + ".recheck-failures"
            failed = int(open(counter).read()) if os.path.exists(counter) else 0
            if failed < scenario.get("recheck_failures", 0):
                with open(counter, "w") as handle:
                    handle.write(str(failed + 1))
                if failed == 0 and scenario.get("recheck_failure_hook"):
                    subprocess.run(scenario["recheck_failure_hook"], shell=True, check=True)
                print("GraphQL: API rate limit already exceeded for user ID 1.", file=sys.stderr)
                sys.exit(1)
            now = dict(pr, **scenario.get("recheck", {{}}))
            print("\\t".join([now["state"], "true" if now["isDraft"] else "false", now["headRefOid"]]))
        elif fields == "title":
            print(pr["title"])
        elif fields == "state":
            # GitHub marks a PR merged once main contains its head commit.
            contained = subprocess.run(
                ["git", "--git-dir", scenario["origin"], "merge-base", "--is-ancestor",
                 pr["headRefOid"], "refs/heads/main"]).returncode == 0
            print("MERGED" if contained and not scenario.get("never_merged") else pr["state"])
        else:
            print("\\t".join([str(pr["number"]), pr["state"], "true" if pr["isDraft"] else "false",
                             pr["baseRefName"], pr["headRefOid"], pr["headRefName"],
                             pr["headRepositoryOwner"]]))
        sys.exit(0)
    if argv[:1] == ["api"]:
        path = [arg for arg in argv[1:] if arg.startswith("repos/")][0]
        if "/statuses/" in path:
            if scenario.get("post_fails"):
                print("HTTP 403", file=sys.stderr)
                sys.exit(1)
            print("{{}}")
            sys.exit(0)
        if path.endswith("/status"):
            if scenario.get("status_read_fails"):
                sys.exit(1)
            sha = path.split("/")[-2]
            state = scenario.get("statuses", {{}}).get(sha, "")
            if state:
                print(state)
            sys.exit(0)
    print("fake gh: unexpected argv %r" % argv, file=sys.stderr)
    sys.exit(99)
    """
)

FAKE_MAKE = textwrap.dedent(
    """\
    #!{python}
    import json, os, subprocess, sys
    record = {{
        "argv": sys.argv[1:],
        "cwd": os.getcwd(),
        "MAKEFLAGS": os.environ.get("MAKEFLAGS"),
        "GO": os.environ.get("GO"),
        "head_parents": subprocess.run(["git", "rev-list", "--parents", "-n", "1", "HEAD"],
                                       capture_output=True, text=True).stdout.split(),
    }}
    with open(os.environ["FAKE_MAKE_LOG"], "a") as log:
        log.write(json.dumps(record) + "\\n")
    hook = os.environ.get("FAKE_MAKE_HOOK")
    if hook:
        subprocess.run(hook, shell=True, check=True)
    print("fake make ci output")
    sys.exit(int(os.environ.get("FAKE_MAKE_EXIT", "0")))
    """
)


class MergePRTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name).resolve()
        self.bin = self.root / "bin"
        self.bin.mkdir()
        # A no-op sleep keeps the bounded "wait for GitHub" loop instant.
        for name, body in (("gh", FAKE_GH), ("make", FAKE_MAKE), ("sleep", "#!/bin/sh\nexit 0\n")):
            path = self.bin / name
            path.write_text(body.format(python=sys.executable))
            path.chmod(path.stat().st_mode | stat.S_IXUSR)
        self.wt_dir = self.root / "wt"
        self.wt_dir.mkdir()
        (self.root / "scratch").mkdir()
        # Run git's own binary from its exec path, so a host-level wrapper
        # around `git` on PATH (worktree placement or identity policy) cannot
        # change what these fixtures and the script do.
        core = subprocess.run(["git", "--exec-path"], capture_output=True, text=True, check=True).stdout.strip()
        (self.bin / "git").symlink_to(Path(core) / "git")
        (self.root / "gitconfig").write_text(f"[user]\n\tname = {IDENT_NAME}\n\temail = {IDENT_EMAIL}\n")
        self.gh_log = self.root / "gh.log"
        self.make_log = self.root / "make.log"
        self.scenario_path = self.root / "scenario.json"
        self.env = {
            key: value
            for key, value in os.environ.items()
            if not key.startswith(("GIT_", "GH_", "MAKE", "HOSTCTL_"))
            and key not in {"GITHUB_TOKEN", "MFLAGS", "GO", "TMPDIR"}
        }
        self.env.update(
            PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}",
            HOME=str(self.root),
            TMPDIR=str(self.root / "scratch"),
            GIT_CONFIG_GLOBAL=str(self.root / "gitconfig"),
            GIT_CONFIG_NOSYSTEM="1",
            HOSTCTL_MERGE_WORKTREE_DIR=str(self.wt_dir),
            FAKE_GH_LOG=str(self.gh_log), FAKE_MAKE_LOG=str(self.make_log),
            FAKE_GH_SCENARIO=str(self.scenario_path), FAKE_SCRATCH=str(self.root / "scratch"),
        )
        self.origin = self.root / "origin.git"
        self.git("init", "-q", "--bare", "-b", "main", str(self.origin), cwd=self.root)
        self.local = self.root / "local"
        self.git("clone", "-q", str(self.origin), str(self.local), cwd=self.root)
        self.commit("a.txt", "base\n", "base")
        self.git("push", "-q", "origin", "HEAD:main")

    head = ""

    def tearDown(self) -> None:
        self._tmp.cleanup()

    # --- helpers -----------------------------------------------------------
    def git(self, *args: str, cwd: Path | None = None) -> str:
        return subprocess.run(["git", *args], cwd=cwd or self.local, env=self.env, check=True,
                              capture_output=True, text=True).stdout.strip()

    def commit(self, name: str, content: str, message: str) -> str:
        (self.local / name).write_text(content)
        self.git("add", name)
        self.git("commit", "-q", "-m", message)
        return self.git("rev-parse", "HEAD")

    def main_sha(self) -> str:
        return self.git("rev-parse", "main", cwd=self.origin)

    def open_pr(self, name: str = "b.txt", content: str = "feature\n", **pr) -> str:
        base = self.main_sha()
        self.git("checkout", "-q", "-b", "feature", base)
        head = self.commit(name, content, "feature")
        self.git("push", "-q", "origin", f"HEAD:refs/pull/{PR}/head")
        self.git("checkout", "-q", "--detach", base)
        fields = {"number": PR, "state": "OPEN", "isDraft": False, "baseRefName": "main",
                  "headRefOid": head, "headRefName": "feature", "headRepositoryOwner": "octo",
                  "title": "Add the feature"}
        fields.update(pr)
        self.write_scenario(pr=fields)
        self.head = head
        return head

    def advance_main(self, name: str, content: str) -> str:
        self.git("checkout", "-q", "--detach", self.main_sha())
        sha = self.commit(name, content, "main moves")
        self.git("push", "-q", "origin", "HEAD:main")
        return sha

    def write_scenario(self, **updates) -> None:
        scenario = json.loads(self.scenario_path.read_text()) if self.scenario_path.exists() else {}
        scenario.setdefault("origin", str(self.origin))
        scenario.update(updates)
        self.scenario_path.write_text(json.dumps(scenario))

    def run_script(self, *args: str, extra_env: dict | None = None) -> subprocess.CompletedProcess:
        env = dict(self.env, **(extra_env or {}))
        return subprocess.run(["bash", str(SCRIPT), *args], cwd=self.local, env=env,
                              capture_output=True, text=True, timeout=60)

    def gh_calls(self) -> list[list[str]]:
        if not self.gh_log.exists():
            return []
        return [json.loads(line) for line in self.gh_log.read_text().splitlines()]

    def make_calls(self) -> list[dict]:
        if not self.make_log.exists():
            return []
        return [json.loads(line) for line in self.make_log.read_text().splitlines()]

    def merge_calls(self) -> list[list[str]]:
        """The gate lands the tested commit itself; it never asks GitHub to merge."""
        return [call for call in self.gh_calls() if call[:2] == ["pr", "merge"]]

    def landed(self, sha: str) -> bool:
        return subprocess.run(["git", "--git-dir", str(self.origin), "merge-base", "--is-ancestor",
                               sha, "refs/heads/main"], env=self.env).returncode == 0

    def status_posts(self) -> list[dict]:
        posts = []
        for call in self.gh_calls():
            paths = [arg for arg in call if "/statuses/" in arg]
            if call[:1] == ["api"] and paths:
                fields = dict(call[i + 1].split("=", 1) for i, arg in enumerate(call) if arg == "-f")
                fields["sha"] = paths[0].rsplit("/", 1)[1]
                posts.append(fields)
        return posts

    def assert_no_worktree_left(self) -> None:
        listing = self.git("worktree", "list", "--porcelain")
        self.assertEqual(listing.count("worktree "), 1, listing)
        leftovers = [p.name for p in self.wt_dir.iterdir() if p.is_dir()]
        self.assertEqual(leftovers, [])

    def assert_only_ci_target(self) -> None:
        for call in self.make_calls():
            self.assertEqual(call["argv"], ["ci"])
            self.assertIsNone(call["MAKEFLAGS"])
            self.assertIsNone(call["GO"])

    # --- refusals before anything runs -------------------------------------
    def assert_refused_early(self, result, needle: str) -> None:
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn(needle, result.stderr)
        self.assertEqual(self.make_calls(), [])
        self.assertEqual(self.merge_calls(), [])
        self.assertEqual(self.status_posts(), [])
        if self.head:
            self.assertFalse(self.landed(self.head), "a refused PR must not reach main")
        self.assert_no_worktree_left()

    def test_draft_is_refused_and_nothing_runs(self) -> None:
        self.open_pr(isDraft=True)
        self.assert_refused_early(self.run_script(str(PR)), "is a draft")

    def test_closed_pr_is_refused(self) -> None:
        self.open_pr(state="CLOSED")
        self.assert_refused_early(self.run_script(str(PR)), "is CLOSED, not OPEN")

    def test_non_main_base_is_refused(self) -> None:
        self.open_pr(baseRefName="release")
        self.assert_refused_early(self.run_script(str(PR)), "targets release, not main")

    def test_head_mismatch_is_refused(self) -> None:
        self.open_pr(headRefOid="1" * 40)
        self.assert_refused_early(self.run_script(str(PR)), "head moved")

    def test_bad_arguments_are_refused(self) -> None:
        self.open_pr()
        for args in ([], ["abc"], ["0"], ["--target=check", str(PR)], [str(PR), "8"]):
            with self.subTest(args=args):
                result = self.run_script(*args)
                self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(self.make_calls(), [])
        self.assertEqual(self.gh_calls(), [])

    def test_conflict_is_refused_and_worktree_removed(self) -> None:
        self.open_pr(name="a.txt", content="from the branch\n")
        self.advance_main("a.txt", "from main\n")
        self.assert_refused_early(self.run_script(str(PR)), "merge main into the branch first")

    # --- CI outcomes -------------------------------------------------------
    def test_ci_failure_posts_failure_and_does_not_merge(self) -> None:
        head = self.open_pr()
        result = self.run_script(str(PR), extra_env={"FAKE_MAKE_EXIT": "2"})
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("make ci FAILED", result.stderr)
        self.assertEqual([(p["sha"], p["state"]) for p in self.status_posts()], [(head, "failure")])
        self.assertEqual(self.merge_calls(), [])
        self.assertFalse(self.landed(head))
        self.assert_only_ci_target()
        self.assert_no_worktree_left()

    def test_ci_pass_lands_exactly_the_tested_merge_commit(self) -> None:
        base = self.main_sha()
        head = self.open_pr()
        result = self.run_script(str(PR), extra_env={"MAKEFLAGS": " -- GO=true", "GO": "true"})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("fake make ci output", result.stdout)
        self.assertEqual(self.merge_calls(), [], "the gate pushes the tested commit; GitHub never merges")
        calls = self.make_calls()
        self.assertEqual(len(calls), 1)
        tested, *parents = calls[0]["head_parents"]
        self.assertEqual(parents, [base, head], "make ci must run on the merge")
        self.assert_only_ci_target()
        merge_commit = self.main_sha()
        self.assertEqual(merge_commit, tested, "origin/main must be the tested merge commit")
        self.assertEqual(self.git("rev-list", "--parents", "-n", "1", merge_commit, cwd=self.origin).split()[1:],
                         [base, head])
        self.assertEqual(self.git("log", "-1", "--format=%B", merge_commit, cwd=self.origin),
                         f"Merge pull request #{PR} from octo/feature\n\nAdd the feature")
        self.assertNotIn("note: GitHub does not show", result.stdout)
        posts = self.status_posts()
        self.assertEqual([(p["sha"], p["state"]) for p in posts], [(head, "success"), (merge_commit, "success")])
        for post in posts:
            self.assertEqual(post["context"], "hostctl/make-ci")
            self.assertEqual(post["description"], f"make ci on {head[:7]} merged into main {base[:7]}")
            self.assertLessEqual(len(post["description"]), 140)
        log_lines = [line for line in result.stdout.splitlines() if line.startswith("merge-pr: log: ")]
        self.assertEqual(len(log_lines), 1)
        self.assertIn("fake make ci output", Path(log_lines[0].split(": ", 2)[2]).read_text())
        self.assert_no_worktree_left()

    def test_main_moving_during_ci_blocks_the_merge(self) -> None:
        self.open_pr()
        mover = self.root / "mover"
        self.git("clone", "-q", str(self.origin), str(mover), cwd=self.root)
        hook = f"git -C '{mover}' commit -q --allow-empty -m move && git -C '{mover}' push -q origin HEAD:main"
        result = self.run_script(str(PR), extra_env={"FAKE_MAKE_HOOK": hook})
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("main moved from", result.stderr)
        self.assertIn("rerun", result.stderr)
        self.assertEqual(self.merge_calls(), [])
        self.assertFalse(self.landed(self.head))
        self.assert_no_worktree_left()

    def test_main_moving_after_the_final_check_rejects_the_push(self) -> None:
        # A pre-push hook in the caller's checkout runs after the script's last
        # fetch of main and before the remote applies the update: the exact
        # window a hand-off to `gh pr merge` used to leave open. The rejection
        # here is git's own non-fast-forward refusal from a real bare origin.
        self.open_pr()
        mover = self.root / "mover"
        self.git("clone", "-q", str(self.origin), str(mover), cwd=self.root)
        hook = self.local / ".git" / "hooks" / "pre-push"
        hook.parent.mkdir(exist_ok=True)
        hook.write_text(f"#!/bin/sh\ngit -C '{mover}' commit -q --allow-empty -m race && "
                        f"git -C '{mover}' push -q origin HEAD:main\n")
        hook.chmod(0o755)
        result = self.run_script(str(PR))
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("main moved from", result.stderr)
        self.assertIn("push rejected, nothing merged; rerun", result.stderr)
        self.assertEqual(self.main_sha(), self.git("rev-parse", "HEAD", cwd=mover))
        self.assertFalse(self.landed(self.head))
        self.assertEqual([p["state"] for p in self.status_posts()], ["success"], "only the head is recorded")
        self.assert_no_worktree_left()

    def test_head_moving_during_ci_blocks_the_push(self) -> None:
        base = self.main_sha()
        head = self.open_pr()
        newer = "2" * 40
        self.write_scenario(recheck={"headRefOid": newer})
        result = self.run_script(str(PR))
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn(f"PR #{PR} head moved from {head[:7]} to {newer[:7]} during the run; rerun", result.stderr)
        self.assertEqual(self.main_sha(), base)
        self.assert_no_worktree_left()

    def test_pr_closed_or_drafted_during_ci_blocks_the_push(self) -> None:
        base = self.main_sha()
        self.open_pr()
        for recheck, needle in (({"state": "CLOSED"}, "became CLOSED"), ({"isDraft": True}, "became a draft")):
            with self.subTest(recheck=recheck):
                self.write_scenario(recheck=recheck)
                result = self.run_script(str(PR))
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(needle, result.stderr)
                self.assertEqual(self.main_sha(), base)

    # --- the pre-landing re-read waits out a failed read -------------------
    REREAD_NEEDLE = f"could not re-read PR #{PR} before landing"

    def reread_env(self, deadline: str = "600") -> dict:
        return {"HOSTCTL_MERGE_REREAD_DEADLINE_SECONDS": deadline, "HOSTCTL_MERGE_REREAD_PAUSE_SECONDS": "0"}

    def rechecks(self) -> list[list[str]]:
        return [call for call in self.gh_calls()
                if call[:2] == ["pr", "view"] and "state,isDraft,headRefOid" in call]

    def test_reread_failing_then_succeeding_lands_the_tested_merge(self) -> None:
        head = self.open_pr()
        self.write_scenario(recheck_failures=3)
        result = self.run_script(str(PR), extra_env=self.reread_env())
        self.assertEqual(result.returncode, 0, result.stderr)
        waits = [line for line in result.stdout.splitlines() if self.REREAD_NEEDLE in line]
        self.assertEqual(len(waits), 3, result.stdout)
        self.assertIn("(attempt 1, ", waits[0])
        self.assertIn("retrying in 0s", waits[0])
        self.assertEqual(len(self.rechecks()), 4, "every attempt is a real read")
        self.assertEqual(len(self.make_calls()), 1, "make ci is not rerun")
        self.assertTrue(self.landed(head))
        self.assertEqual(self.git("rev-list", "--parents", "-n", "1", self.main_sha(), cwd=self.origin).split()[2], head)
        self.assert_no_worktree_left()

    def assert_reread_gave_up(self, deadline: str, pause: str = "0") -> subprocess.CompletedProcess:
        base = self.main_sha()
        head = self.open_pr()
        self.write_scenario(recheck_failures=10**9)
        env = dict(self.reread_env(deadline), HOSTCTL_MERGE_REREAD_PAUSE_SECONDS=pause)
        result = self.run_script(str(PR), extra_env=env)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn(f"merge-pr: {self.REREAD_NEEDLE}; nothing merged", result.stderr)
        self.assertEqual(self.main_sha(), base)
        self.assertFalse(self.landed(head))
        self.assertEqual(self.merge_calls(), [])
        self.assertEqual([p["state"] for p in self.status_posts()], ["success"], "only the head is recorded")
        self.assert_no_worktree_left()
        return result

    def test_reread_never_succeeding_within_the_deadline_merges_nothing(self) -> None:
        # A real one-second pause against a five-second deadline: the retry is
        # observable however slowly a loaded host starts the fake gh, and the
        # deadline, not an attempt count, is what ends the wait.
        (self.bin / "sleep").unlink()
        (self.bin / "sleep").symlink_to("/bin/sleep")
        result = self.assert_reread_gave_up("5", pause="1")
        self.assertGreater(len(self.rechecks()), 1)
        self.assertIn(self.REREAD_NEEDLE, result.stdout)

    def test_reread_with_a_zero_deadline_is_a_single_attempt(self) -> None:
        result = self.assert_reread_gave_up("0")
        self.assertEqual(len(self.rechecks()), 1)
        self.assertNotIn(self.REREAD_NEEDLE, result.stdout)

    def test_head_moving_while_the_reread_waits_is_refused(self) -> None:
        base = self.main_sha()
        head = self.open_pr()
        newer = "3" * 40
        self.write_scenario(recheck_failures=2, recheck={"headRefOid": newer})
        result = self.run_script(str(PR), extra_env=self.reread_env())
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(sum(self.REREAD_NEEDLE in line for line in result.stdout.splitlines()), 2)
        self.assertIn(f"PR #{PR} head moved from {head[:7]} to {newer[:7]} during the run; rerun", result.stderr)
        self.assertEqual(self.main_sha(), base)
        self.assertFalse(self.landed(head))
        self.assert_no_worktree_left()

    def test_main_moving_while_the_reread_waits_is_refused_before_pushing(self) -> None:
        base = self.main_sha()
        head = self.open_pr()
        mover = self.root / "mover"
        self.git("clone", "-q", str(self.origin), str(mover), cwd=self.root)
        hook = f"git -C '{mover}' commit -q --allow-empty -m move && git -C '{mover}' push -q origin HEAD:main"
        self.write_scenario(recheck_failures=2, recheck_failure_hook=hook)
        # A pre-push hook proves the refusal comes before any push is attempted.
        pushed = self.root / "pushed"
        pre_push = self.local / ".git" / "hooks" / "pre-push"
        pre_push.parent.mkdir(exist_ok=True)
        pre_push.write_text(f"#!/bin/sh\ntouch '{pushed}'\n")
        pre_push.chmod(0o755)
        result = self.run_script(str(PR), extra_env=self.reread_env())
        self.assertEqual(result.returncode, 2, result.stderr)
        moved = self.git("rev-parse", "HEAD", cwd=mover)
        self.assertIn(f"main moved from {base[:7]} to {moved[:7]}; rerun", result.stderr)
        self.assertFalse(pushed.exists(), "nothing may be pushed once main moved")
        self.assertEqual(self.main_sha(), moved)
        self.assertFalse(self.landed(head))
        self.assert_no_worktree_left()

    def test_bad_reread_settings_are_refused_before_make_ci(self) -> None:
        self.open_pr()
        for name in ("HOSTCTL_MERGE_REREAD_DEADLINE_SECONDS", "HOSTCTL_MERGE_REREAD_PAUSE_SECONDS"):
            for value in ("1h", "-5", "2.5"):
                with self.subTest(name=name, value=value):
                    env = dict(self.reread_env(), **{name: value})
                    self.assert_refused_early(self.run_script(str(PR), extra_env=env), "must be whole numbers of seconds")

    def test_pr_not_shown_merged_after_landing_exits_3(self) -> None:
        self.open_pr()
        self.write_scenario(never_merged=True)
        result = self.run_script(str(PR))
        self.assertEqual(result.returncode, 3, result.stderr)
        self.assertIn("DID land on main", result.stderr)
        self.assertIn("the PR needs a look", result.stderr)
        self.assertTrue(self.landed(self.head))
        state_reads = [c for c in self.gh_calls() if c[:2] == ["pr", "view"] and c[c.index("--json") + 1] == "state"]
        self.assertEqual(len(state_reads), 6, "the wait for GitHub is bounded")
        self.assert_no_worktree_left()

    def test_landing_push_is_never_forced_or_unhooked(self) -> None:
        text = SCRIPT.read_text()
        self.assertNotIn("--no-verify", text)
        self.assertNotIn("gh pr merge", text)
        pushes = [line for line in text.splitlines() if "git push" in line and not line.lstrip().startswith("#")]
        self.assertEqual(len(pushes), 1, pushes)
        for flag in ("--force", "-f ", "--force-with-lease", "--mirror", "--delete", "+"):
            self.assertNotIn(flag, pushes[0])
        self.assertIn('"$tested_sha:refs/heads/main"', pushes[0])

    def test_status_post_failure_blocks_the_merge(self) -> None:
        self.open_pr()
        self.write_scenario(post_fails=True)
        result = self.run_script(str(PR))
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("could not post", result.stderr)
        self.assertEqual(self.merge_calls(), [])
        self.assertFalse(self.landed(self.head))
        self.assert_no_worktree_left()

    def test_main_not_the_pushed_commit_is_loud(self) -> None:
        # Something on the server moves main straight after the push lands.
        self.open_pr()
        hook = self.origin / "hooks" / "post-receive"
        hook.parent.mkdir(exist_ok=True)
        hook.write_text("#!/bin/sh\nread old new ref\n"
                        "bot=$(git commit-tree -p \"$new\" -m bot \"$new^{tree}\") && "
                        "git update-ref refs/heads/main \"$bot\"\n")
        hook.chmod(0o755)
        result = self.run_script(str(PR))
        self.assertEqual(result.returncode, 3, result.stderr)
        self.assertIn("not the pushed commit", result.stderr)
        self.assertIn("run make main-check next", result.stderr)
        self.assertEqual([p["sha"] for p in self.status_posts()], [self.head])
        self.assert_no_worktree_left()

    # --- red main ----------------------------------------------------------
    def test_red_main_refuses_without_fixes_main(self) -> None:
        self.write_scenario(statuses={self.main_sha(): "failure"})
        self.open_pr()
        self.assert_refused_early(self.run_script(str(PR)), "fix main first")

    def test_red_main_allows_fixes_main_and_records_it(self) -> None:
        self.write_scenario(statuses={self.main_sha(): "failure"})
        head = self.open_pr()
        result = self.run_script("--fixes-main", str(PR))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.landed(head))
        posts = self.status_posts()
        self.assertEqual(posts[0]["sha"], head)
        self.assertTrue(all(p["description"].endswith("(fixes-main)") for p in posts), posts)
        self.assert_no_worktree_left()

    def test_unrecorded_main_warns_but_proceeds(self) -> None:
        self.open_pr()
        result = self.run_script(str(PR))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("WARNING: main at", result.stderr)

    def test_unreadable_main_status_fails_closed(self) -> None:
        self.open_pr()
        self.write_scenario(status_read_fails=True)
        self.assert_refused_early(self.run_script(str(PR)), "could not read")

    # --- dry run -----------------------------------------------------------
    def test_dry_run_posts_nothing_and_merges_nothing(self) -> None:
        self.open_pr()
        result = self.run_script("--dry-run", str(PR))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("dry-run: would push the tested merge", result.stdout)
        self.assertFalse(self.landed(self.head))
        self.assertEqual(self.status_posts(), [])
        self.assertEqual(self.merge_calls(), [])
        self.assertEqual(len(self.make_calls()), 1)
        self.assert_only_ci_target()
        self.assert_no_worktree_left()

    # --- check-main --------------------------------------------------------
    def test_check_main_pass_records_success_on_main_tip(self) -> None:
        sha = self.main_sha()
        self.write_scenario()
        result = self.run_script("--check-main", extra_env={"MAKEFLAGS": " -- GO=true"})
        self.assertEqual(result.returncode, 0, result.stderr)
        calls = self.make_calls()
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0]["head_parents"], [sha], "make ci must run on main's tip")
        self.assert_only_ci_target()
        posts = self.status_posts()
        self.assertEqual([(p["sha"], p["state"]) for p in posts], [(sha, "success")])
        self.assertEqual(posts[0]["context"], "hostctl/make-ci")
        self.assertEqual(posts[0]["description"], f"make ci on main {sha[:7]}")
        self.assertEqual(self.merge_calls(), [])
        self.assert_no_worktree_left()

    def test_check_main_failure_records_failure(self) -> None:
        sha = self.main_sha()
        self.write_scenario()
        result = self.run_script("--check-main", extra_env={"FAKE_MAKE_EXIT": "2"})
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn(f"make ci FAILED on main {sha[:7]}", result.stderr)
        self.assertEqual([(p["sha"], p["state"]) for p in self.status_posts()], [(sha, "failure")])
        self.assert_only_ci_target()
        self.assert_no_worktree_left()

    def test_check_main_status_post_failure_exits_1(self) -> None:
        self.write_scenario(post_fails=True)
        for make_exit in ("0", "2"):
            with self.subTest(make_exit=make_exit):
                result = self.run_script("--check-main", extra_env={"FAKE_MAKE_EXIT": make_exit})
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("could not be posted", result.stderr)
        self.assert_only_ci_target()
        self.assert_no_worktree_left()

    def test_check_main_rejects_a_pr_argument(self) -> None:
        self.open_pr()
        for args in (["--check-main", str(PR)], ["--check-main", "--fixes-main"]):
            with self.subTest(args=args):
                self.assertEqual(self.run_script(*args).returncode, 2)
        self.assertEqual(self.make_calls(), [])

    # --- main-status -------------------------------------------------------
    def test_main_status(self) -> None:
        sha = self.main_sha()
        for state, code in (("success", 0), ("failure", 1), (None, 1)):
            with self.subTest(state=state):
                self.write_scenario(statuses={sha: state} if state else {})
                result = self.run_script("--main-status")
                self.assertEqual(result.returncode, code, result.stderr)
                if code:
                    self.assertIn(f"main has no passing make-ci record at {sha[:7]}", result.stderr)
        self.write_scenario(status_read_fails=True)
        self.assertEqual(self.run_script("--main-status").returncode, 1)

    def test_no_environment_variable_selects_the_make_binary(self):
        text = SCRIPT.read_text(encoding="utf-8")
        self.assertNotIn("HOSTCTL_MERGE_MAKE", text)
        self.assertIn('make_bin="make"', text)


if __name__ == "__main__":
    unittest.main()
