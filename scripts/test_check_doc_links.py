import io
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
import tempfile
import unittest

import check_doc_links

REPO = Path(__file__).resolve().parent.parent


class CheckDocLinksTest(unittest.TestCase):
    def tree(self, files):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        for name, body in files.items():
            path = root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(body, encoding="utf-8")
        return root

    def test_repository_has_no_broken_relative_links(self):
        broken = check_doc_links.broken_links(REPO)
        self.assertEqual(broken, [], "broken relative Markdown links: %r" % broken)

    def test_repository_scan_looks_at_the_normative_documents(self):
        scanned = {p.relative_to(REPO).as_posix() for p in check_doc_links.markdown_files(REPO)}
        for name in ("README.md", "SPEC.md", "PLAN.md", "VISION.md", "AGENTS.md"):
            self.assertIn(name, scanned)

    def test_reports_missing_targets_and_accepts_existing_ones(self):
        root = self.tree({
            "README.md": "\n".join([
                "[ok](docs/a.md) [ok dir](docs/) [ok anchor](docs/a.md#part)",
                "[gone](docs/gone.md#x) ![img](img/missing.png)",
                "[ref]: docs/also-gone.md",
                "[root](/docs/a.md) [angle](<docs/a.md>)",
            ]),
            "docs/a.md": "[up](../README.md) [sibling](missing.md)\n",
        })
        broken = check_doc_links.broken_links(root)
        self.assertEqual(broken, [
            ("README.md", 2, "docs/gone.md#x"),
            ("README.md", 2, "img/missing.png"),
            ("README.md", 3, "docs/also-gone.md"),
            ("docs/a.md", 1, "missing.md"),
        ])

    def test_ignores_urls_fragments_and_code(self):
        root = self.tree({
            "README.md": "\n".join([
                "[web](https://example.com/x.md) [mail](mailto:a@b.c) [here](#section)",
                "`[code](missing.md)`",
                "```",
                "[fenced](missing.md)",
                "```",
            ]),
        })
        self.assertEqual(check_doc_links.broken_links(root), [])

    def test_language_tag_does_not_end_fence(self):
        root = self.tree({
            "README.md": "\n".join([
                "```",
                "[sample](missing.md)",
                "```sh",
                "[still sample](also-missing.md)",
                "```   ",
                "[after](gone.md)",
                "~~~",
                "~~~ python",
                "[tilde sample](missing.md)",
                "~~~~",
                "[after tilde](gone-too.md)",
                "[kept](README.md)",
            ]),
        })
        self.assertEqual(check_doc_links.broken_links(root), [
            ("README.md", 6, "gone.md"),
            ("README.md", 11, "gone-too.md"),
        ])

    def test_skips_hidden_paths_except_github(self):
        root = self.tree({
            ".work/notes.md": "[x](missing.md)\n",
            ".brief.md": "[x](missing.md)\n",
            ".github/PULL_REQUEST_TEMPLATE.md": "[x](missing.md)\n",
        })
        self.assertEqual(check_doc_links.broken_links(root), [(".github/PULL_REQUEST_TEMPLATE.md", 1, "missing.md")])

    def test_main_exit_codes(self):
        good = self.tree({"README.md": "[x](README.md)\n"})
        bad = self.tree({"README.md": "[x](nope.md)\n"})
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            self.assertEqual(check_doc_links.main([str(good)]), 0)
            self.assertEqual(check_doc_links.main([str(bad)]), 1)
            self.assertEqual(check_doc_links.main([str(good / "absent")]), 2)


if __name__ == "__main__":
    unittest.main()
