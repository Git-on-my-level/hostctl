#!/usr/bin/env python3
"""Publish claims-v1 from this user's process working directories.

hostctl worktree_reclaim auto requires a live claims document. This writer
opts into that file schema: one claim per cwd under the coverage roots.
It does not name hostctl internals. Rewrite atomically.

Superseded by `hostctl storage publish-claims` (storage.claims_publisher),
which hostctl schedules itself on Darwin and Linux. This script is kept so
existing hosts keep working until they switch; it is not maintained further.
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
    roots: list[str] = []
    seen: set[str] = set()

    def add(path: Path, source: str) -> None:
        if not path.is_absolute():
            sys.exit(f"{source} entry must be absolute: {path}")
        resolved = str(path.resolve())
        if resolved not in seen:
            seen.add(resolved)
            roots.append(resolved)

    for item in raw.split(":"):
        if item.strip():
            add(Path(item).expanduser(), "HOSTCTL_CLAIMS_ROOTS")
    extra = os.environ.get("HOSTCTL_CLAIMS_ROOTS_FILE", "").strip()
    extra_path = Path(extra).expanduser() if extra else document_path().with_name("hostctl-claims-roots")
    if extra:
        if not extra_path.is_file():
            sys.exit(f"HOSTCTL_CLAIMS_ROOTS_FILE is not a file: {extra_path}")
    if extra_path.is_file():
        for line_number, line in enumerate(extra_path.read_text().splitlines(), start=1):
            text = line.strip()
            if not text or text.startswith("#"):
                continue
            add(Path(text).expanduser(), f"{extra_path}:{line_number}")
    if not roots:
        sys.exit("HOSTCTL_CLAIMS_ROOTS is required (colon-separated absolute paths), or list roots in hostctl-claims-roots beside the document")
    return roots


def document_path() -> Path:
    raw = os.environ.get("HOSTCTL_CLAIMS_DOCUMENT", "")
    if not raw:
        sys.exit("HOSTCTL_CLAIMS_DOCUMENT is required")
    path = Path(raw).expanduser()
    if not path.is_absolute():
        sys.exit("HOSTCTL_CLAIMS_DOCUMENT must be absolute")
    return path


def parse_lsof_cwds(output: str) -> list[tuple[str, str]]:
    """Return (pid, cwd) pairs from lsof field output.

    A name with no preceding process id is malformed, not evidence that no
    process is using a directory.  The publisher must never turn a partial
    probe into a fresh empty authority document.
    """
    found: list[tuple[str, str]] = []
    pid = ""
    saw_process = False
    saw_cwd = False
    for line in output.splitlines():
        if line.startswith("p"):
            pid = line[1:]
            if not pid.isdigit():
                raise RuntimeError("lsof emitted a malformed process id")
            saw_process = True
        elif line.startswith("n"):
            if not pid:
                raise RuntimeError("lsof emitted a cwd without a process id")
            path = line[1:]
            if not Path(path).is_absolute():
                raise RuntimeError("lsof emitted a non-absolute cwd")
            found.append((pid, path))
            saw_cwd = True
    if not saw_process or not saw_cwd:
        raise RuntimeError("lsof emitted no complete process cwd records")
    return found


def cwds() -> list[tuple[str, str]]:
    result = subprocess.run(
        ["/usr/sbin/lsof", "-a", "-d", "cwd", "-Fpn", "-u", str(os.getuid())],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode != 0:
        raise RuntimeError(f"lsof cwd probe failed with exit {result.returncode}")
    return parse_lsof_cwds(result.stdout)


def claims_for_processes(records: list[tuple[str, str]], roots: list[str]) -> list[dict[str, str]]:
    found: list[dict[str, str]] = []
    seen: set[tuple[str, str]] = set()
    for pid, cwd in records:
        key = (pid, cwd)
        if not covered(cwd, roots) or key in seen:
            continue
        seen.add(key)
        found.append({"path": cwd, "holder": f"pid-{pid}-cwd", "state": "running"})
    return sorted(found, key=lambda claim: (claim["path"], claim["holder"]))


def atomic_write(dest: Path, doc: dict[str, object]) -> None:
    """Replace the authority document only after a complete probe."""
    dest.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix="hostctl-claims.", dir=str(dest.parent))
    try:
        with os.fdopen(fd, "w") as fh:
            json.dump(doc, fh, indent=2)
            fh.write("\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp, dest)
    except Exception:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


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
    # Probe before creating the destination directory or temporary file. A
    # broken lsof must leave the previous document untouched so its TTL expires
    # visibly; publishing [] here would turn observer failure into permission.
    claims = claims_for_processes(cwds(), roots)
    doc = {
        "protocol": "claims-v1",
        "authority_id": "process-cwd",
        "generated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "ttl_seconds": 180,
        "coverage_roots": roots,
        "claims": claims,
    }
    atomic_write(dest, doc)


if __name__ == "__main__":
    main()
