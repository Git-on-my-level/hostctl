#!/usr/bin/env python3
"""Fail when a relative Markdown link points at a file that does not exist.

Scans every Markdown file under the repository root, skipping hidden paths
(other than .github) and build output. Inline links ``[text](target)``,
images, and reference definitions ``[label]: target`` are checked. Links with
a URL scheme, pure ``#fragment`` links, and anything inside fenced code blocks
or inline code spans are not checked. Fragments are stripped; only the file or
directory must exist.

Exit 0 when every link resolves, 1 when any does not, 2 on a usage or read
error. Prints one ``path:line: target`` per broken link.
"""
import argparse
import os
import re
import sys
from pathlib import Path

SKIP_DIRS = {"dist", "node_modules"}
INLINE = re.compile(r"!?\[(?:[^\]\\]|\\.)*\]\(\s*(<[^>]*>|[^\s()]*(?:\([^\s()]*\)[^\s()]*)*)(?:\s+(?:\"[^\"]*\"|'[^']*'|\([^)]*\)))?\s*\)")
REFERENCE = re.compile(r"^\s{0,3}\[[^\]]+\]:\s*(<[^>]*>|\S+)")
SCHEME = re.compile(r"^[A-Za-z][A-Za-z0-9+.-]*:")
FENCE = re.compile(r"^\s{0,3}(`{3,}|~{3,})(.*)")
CODE_SPAN = re.compile(r"(`+)(?:(?!\1).)+?\1")


def markdown_files(root):
    for dirpath, dirnames, filenames in os.walk(root):
        rel = Path(dirpath).relative_to(root)
        dirnames[:] = sorted(
            d for d in dirnames
            if d not in SKIP_DIRS and (not d.startswith(".") or (rel == Path(".") and d == ".github"))
        )
        for name in sorted(filenames):
            if name.endswith(".md") and not name.startswith("."):
                yield Path(dirpath) / name


def link_targets(text):
    """Yield (line_number, target) for every link outside code."""
    fence = None
    for number, line in enumerate(text.splitlines(), 1):
        match = FENCE.match(line)
        if fence is not None:
            if (
                match
                and match.group(1)[0] == fence[0]
                and len(match.group(1)) >= len(fence)
                and match.group(2).strip(" \t") == ""
            ):
                fence = None
            continue
        if match:
            fence = match.group(1)
            continue
        line = CODE_SPAN.sub("", line)
        reference = REFERENCE.match(line)
        if reference:
            yield number, reference.group(1)
            continue
        for inline in INLINE.finditer(line):
            yield number, inline.group(1)


def is_checked(target):
    return bool(target) and not target.startswith("#") and not SCHEME.match(target)


def resolve(root, source, target):
    if target.startswith("<") and target.endswith(">"):
        target = target[1:-1]
    path = target.split("#", 1)[0].split("?", 1)[0]
    if not path:
        return None
    if path.startswith("/"):
        return root / path.lstrip("/")
    return source.parent / path


def broken_links(root):
    root = Path(root).resolve()
    broken = []
    for source in markdown_files(root):
        text = source.read_text(encoding="utf-8")
        for number, target in link_targets(text):
            if not is_checked(target.strip("<>")):
                continue
            resolved = resolve(root, source, target)
            if resolved is not None and not resolved.exists():
                broken.append((source.relative_to(root).as_posix(), number, target))
    return broken


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("root", nargs="?", default=Path(__file__).resolve().parent.parent)
    args = parser.parse_args(argv)
    root = Path(args.root)
    if not root.is_dir():
        print(f"check_doc_links: {root} is not a directory", file=sys.stderr)
        return 2
    try:
        broken = broken_links(root)
    except (OSError, UnicodeDecodeError) as err:
        print(f"check_doc_links: {err}", file=sys.stderr)
        return 2
    for path, number, target in broken:
        print(f"{path}:{number}: {target}")
    if broken:
        print(f"check_doc_links: {len(broken)} broken relative link(s)", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
