#!/usr/bin/env python3
"""External-to-site link check for the docs site (run by `make docs-check` after the build).

Scans the repository files outside docs_dir that link into the site (README.md, AGENTS.md,
CONTRIBUTING.md, ORCHESTRATION.md, internal/orchestration/controlplane/README.md; missing files are
skipped) for two link forms:
  - published URLs, https://zjrosen.github.io/perles/<path>[#fragment];
  - repository paths to a docs page, docs/<page>.md[#fragment] (optionally ./docs/ or /docs/).
Each must resolve to a page in the built site/. A #fragment must match an id="..." attribute in that
built page's HTML, never a slug recomputed from the Markdown, so it agrees with what the browser sees.

Why `zensical build --strict` cannot see this: strict only validates links inside docs/. These files
live outside docs_dir, so a renamed heading or a moved page silently breaks every link to it from the
README and contributor docs.

Usage: check_external_links.py [--root DIR]   (DIR defaults to the repository root; the self-test
passes a fixture root holding the scanned files and site/). Python 3, stdlib only, no network.
"""

import argparse
import html.parser
import os
import re
import sys
import urllib.parse

NAME = "link-check"
DEFAULT_ROOT = os.path.normpath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".."))

SCANNED = [
    "README.md",
    "AGENTS.md",
    "CONTRIBUTING.md",
    "ORCHESTRATION.md",
    "internal/orchestration/controlplane/README.md",
]

SITE_URL = "zjrosen.github.io/perles/"

# Characters that end a link in Markdown or HTML: whitespace, closing brackets, quotes, backticks.
_END = r"[^\s()\[\]<>\"'`]"
URL_RE = re.compile(r"https?://" + re.escape(SITE_URL) + r"(" + _END + r"*)")
# docs/ must start a path (line start, after whitespace or an opening delimiter, or after ./ or /), so
# paths such as github.com/gastownhall/beads/blob/main/docs/x.md or internal/.../docs/README.md are
# not taken for this repository's docs pages.
DOC_PATH_RE = re.compile(r"(?:^|(?<=[\s(\[<\"'`]))(?:\.?/)?docs/(" + _END + r"+?\.md)(?![\w/-])(#" + _END + r"*)?")


class _IDCollector(html.parser.HTMLParser):
    def __init__(self):
        super().__init__()
        self.ids = set()

    def handle_starttag(self, tag, attrs):
        for name, value in attrs:
            if name == "id" and value:
                self.ids.add(value)

    handle_startendtag = handle_starttag


class Site:
    def __init__(self, site_dir):
        self.dir = site_dir
        self._ids = {}

    def ids(self, page):
        if page not in self._ids:
            collector = _IDCollector()
            with open(os.path.join(self.dir, page), encoding="utf-8") as f:
                collector.feed(f.read())
            self._ids[page] = collector.ids
        return self._ids[page]

    def resolve_url_path(self, path):
        """Map a URL path under the site root to a built file (site/-relative), or None."""
        path = urllib.parse.unquote(path)
        candidates = [path + "index.html"] if path == "" or path.endswith("/") else [path, path + "/index.html"]
        for candidate in candidates:
            if os.path.isfile(os.path.join(self.dir, candidate)):
                return candidate
        return None

    def resolve_doc(self, md):
        """Map a docs/-relative Markdown path to its built page (directory URLs), or None."""
        page = md[: -len(".md")]
        if page == "index" or page.endswith("/index"):
            page = page[: -len("index")]
        else:
            page += "/"
        return self.resolve_url_path(page)


def find_links(text):
    """Yield (line number, link text, kind, path, fragment) for each site link in text."""
    for lineno, line in enumerate(text.splitlines(), 1):
        for m in URL_RE.finditer(line):
            link = m.group(1).rstrip(".,;:")
            path, _, fragment = link.partition("#")
            path = path.split("?", 1)[0]
            yield lineno, "https://" + SITE_URL + link, "url", path, fragment
        for m in DOC_PATH_RE.finditer(line):
            md, fragment = m.group(1), (m.group(2) or "")[1:].rstrip(".,;:")
            yield lineno, "docs/" + md + ("#" + fragment if fragment else ""), "doc", md, fragment


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=DEFAULT_ROOT, help="tree holding the scanned files and site/")
    args = parser.parse_args()

    site = Site(os.path.join(args.root, "site"))
    if not os.path.isdir(site.dir):
        print(f"{NAME}: {site.dir} is missing (run the build first)")
        return 1

    errors = []
    checked = 0
    for rel in SCANNED:
        source = os.path.join(args.root, rel)
        if not os.path.isfile(source):
            continue
        with open(source, encoding="utf-8") as f:
            text = f.read()
        for lineno, link, kind, path, fragment in find_links(text):
            if kind == "doc" and path.startswith("proposals/"):
                continue  # excluded from the site by exclude_docs
            checked += 1
            page = site.resolve_url_path(path) if kind == "url" else site.resolve_doc(path)
            if page is None:
                errors.append(f"{rel}:{lineno}: {link}: no built page in site/ for it")
                continue
            if fragment and urllib.parse.unquote(fragment) not in site.ids(page):
                errors.append(f"{rel}:{lineno}: {link}: fragment #{fragment} is not an id in site/{page}")

    for err in errors:
        print(f"{NAME}: {err}")
    if errors:
        return 1
    print(f"{NAME}: OK ({checked} links)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
