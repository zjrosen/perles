#!/usr/bin/env python3
"""Bare code fence check for the docs site (run by `make docs-check`).

Fails on any opening code fence with no language (``` or ~~~ with an empty info string) in a Markdown
file under docs/, excluding docs/proposals/. It tracks open/close state per file, so a closing fence is
never counted as an opener: a fence closes only on the same character, at least as long as its opener,
with nothing after it. Fences may be indented (lists, admonitions) or quoted (>).

Why `zensical build --strict` cannot see this: a bare fence is valid Markdown; it just renders without
syntax highlighting or a language label, so strict has nothing to report.

Known bare fences that later docs steps remove are listed in an allowlist file (one docs/-relative
path:line per line, # comments allowed). An allowlist entry whose line is no longer a bare opening fence
(it now has a language, or the line is gone) is reported as stale and fails, so the list only shrinks.
A missing docs/ or allowlist file fails too.

Usage: check_bare_fences.py [--root DIR] [--allowlist FILE]   (DIR defaults to the repository root;
FILE defaults to bare-fence-allowlist.txt beside this script). Python 3, stdlib only.
"""

import argparse
import os
import re
import sys

NAME = "fence-check"
HERE = os.path.dirname(os.path.abspath(__file__))
DEFAULT_ROOT = os.path.normpath(os.path.join(HERE, "..", ".."))
DEFAULT_ALLOWLIST = os.path.join(HERE, "bare-fence-allowlist.txt")

# Optional blockquote markers and indentation, then a run of 3+ backticks or tildes, then the info string.
FENCE_RE = re.compile(r"^(?:\s*>)*\s*(`{3,}|~{3,})(.*)$")


def bare_openers(lines):
    """Return the 1-based line numbers of opening fences with no language."""
    bare = []
    open_fence = None  # (char, length) of the fence we are inside
    for lineno, line in enumerate(lines, 1):
        m = FENCE_RE.match(line.rstrip("\n"))
        if not m:
            continue
        run, info = m.group(1), m.group(2).strip()
        if open_fence is None:
            if run[0] == "`" and "`" in info:
                continue  # inline code such as ```a``` is not a fence
            open_fence = (run[0], len(run))
            if not info:
                bare.append(lineno)
        elif run[0] == open_fence[0] and len(run) >= open_fence[1] and not info:
            open_fence = None
    return bare


def read_allowlist(path):
    entries = []
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.split("#", 1)[0].strip()
            if line:
                rel, _, num = line.rpartition(":")
                entries.append((rel, int(num)))
    return entries


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=DEFAULT_ROOT, help="tree holding docs/")
    parser.add_argument("--allowlist", default=DEFAULT_ALLOWLIST, help="known bare fences (path:line)")
    args = parser.parse_args()

    docs = os.path.join(args.root, "docs")
    if not os.path.isdir(docs):
        print(f"{NAME}: {docs} is missing")
        return 1
    if not os.path.isfile(args.allowlist):
        print(f"{NAME}: allowlist {args.allowlist} is missing")
        return 1
    found = set()
    for dirpath, dirnames, filenames in os.walk(docs):
        rel_dir = os.path.relpath(dirpath, docs)
        if rel_dir == "proposals" or rel_dir.startswith("proposals" + os.sep):
            dirnames[:] = []
            continue
        dirnames.sort()
        for name in sorted(filenames):
            if not name.endswith(".md"):
                continue
            rel = os.path.relpath(os.path.join(dirpath, name), docs).replace(os.sep, "/")
            with open(os.path.join(dirpath, name), encoding="utf-8") as f:
                for lineno in bare_openers(f.readlines()):
                    found.add((rel, lineno))

    allowed = set(read_allowlist(args.allowlist))
    errors = [f"docs/{rel}:{n}: opening code fence has no language" for rel, n in sorted(found - allowed)]
    errors += [
        f"stale allowlist entry {rel}:{n}: line is no longer a bare opening fence; remove it from the allowlist"
        for rel, n in sorted(allowed - found)
    ]

    for err in errors:
        print(f"{NAME}: {err}")
    if errors:
        return 1
    print(f"{NAME}: OK ({len(allowed)} allowlisted)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
