#!/usr/bin/env python3
"""Publish claims-v1 from this user's process working directories.

hostctl worktree_reclaim auto requires a live claims document. This writer
opts into that file schema: one claim per cwd under the coverage roots.
It does not name hostctl internals. Rewrite atomically.
"""
from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
from datetime import datetime, timezone
from pathlib import Path


def coverage_roots() -> list[str]:
    raw = os.environ.get("HOSTCTL_CLAIMS_ROOTS", "")
    roots = [Path(p).expanduser().resolve() for p in raw.split(":") if p.strip()]
    if not roots:
        sys.exit("HOSTCTL_CLAIMS_ROOTS is required (colon-separated absolute paths)")
    return [str(p) for p in roots]


def document_path() -> Path:
    raw = os.environ.get("HOSTCTL_CLAIMS_DOCUMENT", "")
    if not raw:
        sys.exit("HOSTCTL_CLAIMS_DOCUMENT is required")
    return Path(raw).expanduser()


def cwds() -> list[str]:
    try:
        out = subprocess.check_output(
            ["/usr/sbin/lsof", "-a", "-d", "cwd", "-Fn", "-u", str(os.getuid())],
            stderr=subprocess.DEVNULL,
            text=True,
        )
    except subprocess.CalledProcessError:
        return []
    found: list[str] = []
    for line in out.splitlines():
        if line.startswith("n"):
            found.append(line[1:])
    return found


def covered(path: str, roots: list[str]) -> bool:
    try:
        resolved = str(Path(path).resolve())
    except OSError:
        resolved = path
    for root in roots:
        if resolved == root or resolved.startswith(root.rstrip("/") + "/"):
            return True
    return False


def main() -> None:
    roots = coverage_roots()
    dest = document_path()
    dest.parent.mkdir(parents=True, exist_ok=True)
    claims = []
    seen = set()
    for cwd in cwds():
        if not covered(cwd, roots) or cwd in seen:
            continue
        seen.add(cwd)
        claims.append({"path": cwd, "holder": f"uid-{os.getuid()}-cwd", "state": "running"})
    doc = {
        "protocol": "claims-v1",
        "authority_id": "process-cwd",
        "generated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "ttl_seconds": 180,
        "coverage_roots": roots,
        "claims": claims,
    }
    fd, tmp = tempfile.mkstemp(prefix="hostctl-claims.", dir=str(dest.parent))
    try:
        with os.fdopen(fd, "w") as fh:
            json.dump(doc, fh, indent=2)
            fh.write("\n")
        os.replace(tmp, dest)
    except Exception:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


if __name__ == "__main__":
    main()
