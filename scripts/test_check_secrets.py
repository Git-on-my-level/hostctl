"""check-secrets.sh must fail on credential material in the tree and, in
--history mode, in any commit a push would publish.

Every test runs against a throwaway git repository. Sample values are
assembled at run time so this file does not trip the scanner it tests.
"""
from __future__ import annotations

import hashlib
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("check-secrets.sh").resolve()
BEARER = "Bear" + "er"
# A vendor-prefixed key: the underscores are what an earlier pattern missed.
PREFIXED_KEY = "abc_def_" + "0123456789abcdef0123456789abcdef"
VENDOR_KEY = "omi_" + "mcp_" + "0123456789abcdef0123456789abcdef"
KEY_HEADER = "-----BEGIN RSA " + "PRIVATE KEY-----"


class CheckSecrets(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.repo = Path(self._tmp.name)
        self.git("init", "-q", "-b", "main", ".")

    def git(self, *args: str) -> str:
        env = dict(os.environ, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_SYSTEM=os.devnull)
        done = subprocess.run(
            ["git", "-c", "user.name=hostctl-test", "-c", "user.email=hostctl-test@example.invalid", *args],
            cwd=self.repo, env=env, check=True, capture_output=True, text=True)
        return done.stdout.strip()

    def commit(self, name: str, text: str | None, message: str) -> str:
        path = self.repo / name
        if text is None:
            path.unlink()
        else:
            path.write_text(text)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)
        return self.git("rev-parse", "HEAD")

    def scan(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(["sh", str(SCRIPT), *args], cwd=self.repo, capture_output=True, text=True)

    def test_tree_scan_finds_an_underscore_prefixed_bearer_value(self) -> None:
        self.commit("listing.txt", f"run --header Authorization: {BEARER} {PREFIXED_KEY}\n", "listing")
        done = self.scan()
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("listing.txt:1 [bearer-token]", done.stdout)
        self.assertNotIn(PREFIXED_KEY, done.stdout + done.stderr)

    def test_tree_scan_finds_a_vendor_key_with_nothing_beside_it(self) -> None:
        # A process listing can carry a key as a bare argument.
        self.commit("listing.txt", f"node server.js --key {VENDOR_KEY} --port 8080\n", "listing")
        done = self.scan()
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("listing.txt:1 [vendor-key]", done.stdout)
        self.assertNotIn(VENDOR_KEY, done.stdout + done.stderr)

    def test_tree_scan_finds_a_private_key_header(self) -> None:
        # The header starts with dashes. It was once read as a git option and
        # the rule matched nothing.
        self.commit("key.pem", KEY_HEADER + "\nAAAA\n", "key")
        done = self.scan()
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("key.pem:1 [private-key]", done.stdout)

    def test_history_scan_finds_a_value_removed_from_the_tree(self) -> None:
        self.commit("README.md", "hello\n", "start")
        added = self.commit("listing.txt", f"{BEARER} {PREFIXED_KEY}\n", "record a listing")
        self.commit("copy.txt", f"{BEARER} {PREFIXED_KEY}\n", "copy it")
        self.commit("listing.txt", None, "remove the listing")
        self.commit("copy.txt", None, "remove the copy")

        tree = self.scan()
        self.assertEqual(tree.returncode, 0, tree.stdout + tree.stderr)

        done = self.scan("--history")
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn(f"listing.txt [bearer-token] in 2 commit(s), oldest {added[:12]}:1", done.stdout)
        self.assertIn("copy.txt [bearer-token] in 2 commit(s)", done.stdout)
        self.assertIn("must not be published", done.stderr)
        self.assertNotIn(PREFIXED_KEY, done.stdout + done.stderr)

    def test_history_scan_finds_a_value_in_a_commit_message(self) -> None:
        self.commit("README.md", "hello\n", "start")
        self.commit("README.md", "hello again\n", f"fix the call\n\nit sent {BEARER} {PREFIXED_KEY}")
        marked = self.git("rev-parse", "HEAD")
        self.commit("README.md", "bye\n", "later")
        self.assertEqual(self.scan().returncode, 0)
        done = self.scan("--history")
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn(f"commit message {marked[:12]} [bearer-token]", done.stdout)
        self.assertNotIn(PREFIXED_KEY, done.stdout + done.stderr)

    def test_history_scan_finds_a_value_in_an_annotated_tag_with_all(self) -> None:
        self.commit("README.md", "hello\n", "start")
        self.git("tag", "-a", "v1", "-m", f"release\n\n{KEY_HEADER}")
        self.git("tag", "light")
        self.assertEqual(self.scan("--history").returncode, 0)
        done = self.scan("--history", "--all")
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("tag message refs/tags/v1 [private-key]", done.stdout)
        self.assertNotIn("refs/tags/light", done.stdout)

    def test_no_file_is_exempt_not_even_the_scanner(self) -> None:
        # The scanner once skipped its own path in every commit.
        (self.repo / "scripts").mkdir()
        self.commit("scripts/check-secrets.sh", f"token='{BEARER} {PREFIXED_KEY}'\n", "scanner with a value")
        tree = self.scan()
        self.assertEqual(tree.returncode, 1, tree.stdout + tree.stderr)
        self.assertIn("scripts/check-secrets.sh:1 [bearer-token]", tree.stdout)
        self.commit("scripts/check-secrets.sh", "token=\n", "remove it")
        self.assertEqual(self.scan().returncode, 0)
        done = self.scan("--history")
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("scripts/check-secrets.sh [bearer-token] in 1 commit(s)", done.stdout)

    def history_digest(self, done: subprocess.CompletedProcess[str], path: str) -> str:
        for line in done.stdout.splitlines():
            if line.startswith(path + " ["):
                return line.rsplit("line sha256:", 1)[1]
        self.fail(f"no finding for {path}: {done.stdout}")

    def test_history_exception_admits_one_reviewed_line_and_nothing_else(self) -> None:
        self.commit("old.txt", f"  ps: curl -H 'Authorization: {BEARER} {PREFIXED_KEY}'\n", "record a listing")
        self.commit("old.txt", None, "remove the listing")
        first = self.scan("--history")
        self.assertEqual(first.returncode, 1, first.stdout + first.stderr)
        digest = self.history_digest(first, "old.txt")
        self.assertEqual(len(digest), 64)
        self.assertIn("history-exceptions.txt", first.stderr)

        (self.repo / "scripts").mkdir()
        exceptions = self.repo / "scripts" / "history-exceptions.txt"
        exceptions.write_text(f"# Revoked; reviewed.\nbearer-token old.txt {digest}\n")
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "record the exception")
        done = self.scan("--history")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("1 finding(s) matched a reviewed exception", done.stdout)
        self.assertNotIn(PREFIXED_KEY, done.stdout + done.stderr)

        # The same line at another path, and another value at the same path,
        # are new findings.
        self.commit("copy.txt", f"ps: curl -H 'Authorization: {BEARER} {PREFIXED_KEY}'\n", "the same line elsewhere")
        elsewhere = self.scan("--history")
        self.assertEqual(elsewhere.returncode, 1, elsewhere.stdout + elsewhere.stderr)
        self.assertIn("copy.txt [bearer-token]", elsewhere.stdout)
        self.assertNotIn("old.txt [", elsewhere.stdout)
        self.commit("copy.txt", None, "remove it")
        self.git("reset", "-q", "--hard", "HEAD~2")
        self.commit("old.txt", f"ps: curl -H 'Authorization: {BEARER} {PREFIXED_KEY}x'\n", "another value, same path")
        other = self.scan("--history")
        self.assertEqual(other.returncode, 1, other.stdout + other.stderr)
        self.assertIn("old.txt [bearer-token] in 1 commit(s)", other.stdout)

    def test_history_exception_never_covers_another_rule_or_a_message(self) -> None:
        added = self.commit("old.txt", f"{BEARER} {PREFIXED_KEY}\n", f"paste {BEARER} {PREFIXED_KEY}")
        first = self.scan("--history")
        digest = self.history_digest(first, "old.txt")
        (self.repo / "scripts").mkdir()
        exceptions = self.repo / "scripts" / "history-exceptions.txt"
        exceptions.write_text(f"# Reviewed.\nprivate-key old.txt {digest}\n")
        wrong_rule = self.scan("--history")
        self.assertEqual(wrong_rule.returncode, 1)
        self.assertIn("old.txt [bearer-token]", wrong_rule.stdout)
        exceptions.write_text(f"# Reviewed.\nbearer-token old.txt {digest}\n")
        message = self.scan("--history")
        self.assertEqual(message.returncode, 1, message.stdout + message.stderr)
        self.assertNotIn("old.txt [", message.stdout)
        self.assertIn(f"commit message {added[:12]} [bearer-token]", message.stdout)

    def test_history_exceptions_do_not_apply_to_the_tree_scan(self) -> None:
        self.commit("old.txt", f"{BEARER} {PREFIXED_KEY}\n", "record a listing")
        digest = self.history_digest(self.scan("--history"), "old.txt")
        (self.repo / "scripts").mkdir()
        (self.repo / "scripts" / "history-exceptions.txt").write_text(f"# Reviewed.\nbearer-token old.txt {digest}\n")
        self.git("add", "-A")
        tree = self.scan()
        self.assertEqual(tree.returncode, 1, tree.stdout + tree.stderr)
        self.assertIn("old.txt:1 [bearer-token]", tree.stdout)

    def test_history_scan_stops_on_an_exceptions_file_it_cannot_read(self) -> None:
        self.commit("README.md", "hello\n", "start")
        (self.repo / "scripts").mkdir()
        exceptions = self.repo / "scripts" / "history-exceptions.txt"
        for bad in ("bearer-token old.txt\n", "bearer-token old.txt abc123\n", "bearer-token old.txt " + "g" * 64 + "\n", "everything\n"):
            exceptions.write_text("# reason\n" + bad)
            done = self.scan("--history")
            self.assertEqual(done.returncode, 2, bad + done.stdout + done.stderr)
            self.assertIn("history-exceptions.txt:2", done.stderr)

    def test_history_exception_without_a_reason_is_refused(self) -> None:
        self.commit("old.txt", f"{BEARER} {PREFIXED_KEY}\n", "record a listing")
        digest = self.history_digest(self.scan("--history"), "old.txt")
        (self.repo / "scripts").mkdir()
        exceptions = self.repo / "scripts" / "history-exceptions.txt"
        # A reason covers the entries directly under it, not ones after a gap.
        for text, line in ((f"bearer-token old.txt {digest}\n", 1), (f"# Reviewed.\n\nbearer-token old.txt {digest}\n", 3)):
            exceptions.write_text(text)
            done = self.scan("--history")
            self.assertEqual(done.returncode, 2, done.stdout + done.stderr)
            self.assertIn(f"history-exceptions.txt:{line} has no reason", done.stderr)
        exceptions.write_text(f"# Revoked.\nbearer-token other.txt {digest}\nbearer-token old.txt {digest}\n")
        self.assertEqual(self.scan("--history").returncode, 0)

    def test_history_exception_names_the_whole_path_and_the_line_alone(self) -> None:
        # A colon in a path once shifted the fields: the path was cut at the
        # colon and the digest covered the line number as well as the line.
        line = f"curl -H 'Authorization: {BEARER} {PREFIXED_KEY}'"
        self.commit("foo:bar", f"\t{line}  \n", "a path with a colon")
        first = self.scan("--history")
        self.assertEqual(first.returncode, 1, first.stdout + first.stderr)
        digest = self.history_digest(first, "foo:bar")
        self.assertEqual(digest, hashlib.sha256((line + "\n").encode()).hexdigest())
        (self.repo / "scripts").mkdir()
        exceptions = self.repo / "scripts" / "history-exceptions.txt"
        exceptions.write_text(f"# Reviewed.\nbearer-token foo {digest}\n")
        self.assertEqual(self.scan("--history").returncode, 1)
        exceptions.write_text(f"# Reviewed.\nbearer-token foo:bar {digest}\n")
        done = self.scan("--history")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)

    def test_history_finding_in_a_path_with_a_blank_cannot_be_excepted(self) -> None:
        self.commit("old notes.txt", f"{BEARER} {PREFIXED_KEY}\n", "a path with a space")
        first = self.scan("--history")
        self.assertEqual(first.returncode, 1, first.stdout + first.stderr)
        self.assertIn("old notes.txt [bearer-token] in 1 commit(s)", first.stdout)
        self.assertIn("no exception can name", first.stdout)
        self.assertNotIn("line sha256:", first.stdout)
        digest = hashlib.sha256(f"{BEARER} {PREFIXED_KEY}\n".encode()).hexdigest()
        (self.repo / "scripts").mkdir()
        (self.repo / "scripts" / "history-exceptions.txt").write_text(f"# Reviewed.\nbearer-token old {digest}\n")
        self.assertEqual(self.scan("--history").returncode, 1)

    def test_history_scan_passes_from_a_commit_without_the_value(self) -> None:
        self.commit("listing.txt", f"{BEARER} {PREFIXED_KEY}\n", "record a listing")
        self.commit("listing.txt", None, "remove the listing")
        # A public history starts from the current tree with no parent.
        tree = self.git("rev-parse", "HEAD^{tree}")
        root = self.git("commit-tree", tree, "-m", "public start")
        done = self.scan("--history", root)
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        self.assertIn("1 commit(s) reachable from", done.stdout)

    def test_history_scan_reads_every_ref_with_all(self) -> None:
        self.commit("README.md", "hello\n", "start")
        self.git("checkout", "-q", "-b", "side")
        self.commit("listing.txt", f"{BEARER} {PREFIXED_KEY}\n", "side listing")
        self.git("checkout", "-q", "main")
        self.assertEqual(self.scan("--history").returncode, 0)
        done = self.scan("--history", "--all")
        self.assertEqual(done.returncode, 1, done.stdout + done.stderr)
        self.assertIn("listing.txt [bearer-token]", done.stdout)

    def test_history_scan_refuses_a_revision_it_cannot_read(self) -> None:
        self.commit("README.md", "hello\n", "start")
        for rev in ("no-such-ref", "--not-an-option"):
            done = self.scan("--history", rev)
            self.assertEqual(done.returncode, 2, done.stdout + done.stderr)
            self.assertNotIn("no credential patterns found", done.stdout)


if __name__ == "__main__":
    unittest.main()
