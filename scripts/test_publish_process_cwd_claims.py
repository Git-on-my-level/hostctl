#!/usr/bin/env python3
from __future__ import annotations

import importlib.util
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest import mock


SCRIPT = Path(__file__).with_name("publish-process-cwd-claims.py")
SPEC = importlib.util.spec_from_file_location("publish_process_cwd_claims", SCRIPT)
assert SPEC and SPEC.loader
publisher = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(publisher)


class PublisherTests(unittest.TestCase):
    def test_lsof_records_preserve_process_ownership_and_sort(self) -> None:
        records = publisher.parse_lsof_cwds("p22\nfcwd\nn/work/b\np11\nfcwd\nn/work/a\n")
        claims = publisher.claims_for_processes(records, ["/work"])
        self.assertEqual(
            claims,
            [
                {"path": "/work/a", "holder": "pid-11-cwd", "state": "running"},
                {"path": "/work/b", "holder": "pid-22-cwd", "state": "running"},
            ],
        )

    def test_partial_lsof_output_is_not_an_empty_answer(self) -> None:
        for output in ("", "p22\n", "n/work/a\n", "px\nfcwd\n/work/a\n"):
            with self.subTest(output=output), self.assertRaises(RuntimeError):
                publisher.parse_lsof_cwds(output)

    def test_probe_failure_leaves_previous_document_untouched(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            destination = root / "claims.json"
            destination.write_text("previous\n")
            environment = {
                "HOSTCTL_CLAIMS_ROOTS": str(root),
                "HOSTCTL_CLAIMS_DOCUMENT": str(destination),
            }
            with mock.patch.dict(os.environ, environment, clear=False), mock.patch.object(
                publisher, "cwds", side_effect=RuntimeError("lsof unavailable")
            ):
                with self.assertRaisesRegex(RuntimeError, "lsof unavailable"):
                    publisher.main()
            self.assertEqual(destination.read_text(), "previous\n")

    def test_complete_probe_replaces_document_with_schema(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            destination = root / "state" / "claims.json"
            environment = {
                "HOSTCTL_CLAIMS_ROOTS": str(root),
                "HOSTCTL_CLAIMS_DOCUMENT": str(destination),
            }
            with mock.patch.dict(os.environ, environment, clear=False), mock.patch.object(
                publisher, "cwds", return_value=[("42", str(root / "checkout"))]
            ):
                publisher.main()
            document = json.loads(destination.read_text())
            self.assertEqual(document["protocol"], "claims-v1")
            self.assertEqual(document["authority_id"], "process-cwd")
            self.assertEqual(document["coverage_roots"], [str(root.resolve())])
            self.assertEqual(document["claims"][0]["holder"], "pid-42-cwd")

    def test_roots_file_unions_with_stale_launchd_env(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env_root = root / "scratch"
            extra_root = root / "workspace"
            env_root.mkdir()
            extra_root.mkdir()
            destination = root / "state" / "claims.json"
            roots_file = destination.parent / "hostctl-claims-roots"
            roots_file.parent.mkdir()
            roots_file.write_text(f"{extra_root}\n{env_root}\n")
            environment = {
                "HOSTCTL_CLAIMS_ROOTS": str(env_root),
                "HOSTCTL_CLAIMS_DOCUMENT": str(destination),
            }
            with mock.patch.dict(os.environ, environment, clear=False), mock.patch.object(
                publisher, "cwds", return_value=[("7", str(extra_root / "tree"))]
            ):
                publisher.main()
            document = json.loads(destination.read_text())
            self.assertEqual(
                document["coverage_roots"],
                [str(env_root.resolve()), str(extra_root.resolve())],
            )
            self.assertEqual(
                Path(document["claims"][0]["path"]).resolve(),
                (extra_root / "tree").resolve(),
            )


if __name__ == "__main__":
    unittest.main()
