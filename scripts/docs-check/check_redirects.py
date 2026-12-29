#!/usr/bin/env python3
"""Redirect check for the docs site (run by `make docs-check` after the build).

For each entry in zensical.toml's [project.plugins.redirects.redirect_maps] table it checks that:
  - the source file is absent under docs/ (a moved page must be deleted in the same commit),
  - the target page exists under docs/,
  - the build wrote the redirect stub site/<old-without-.md>/index.html.

Why `zensical build --strict` cannot see this: strict validates links between pages, not the redirect
map. A redirect whose target was later moved or deleted builds a stub that points nowhere, and nothing
in strict mode notices a stub that was never generated.

Usage: check_redirects.py [--root DIR]   (DIR defaults to the repository root; the self-test passes a
fixture root holding a zensical.toml, docs/ and site/). Python 3.11+ (tomllib), stdlib only.
"""

import argparse
import os
import sys

try:
    import tomllib
except ModuleNotFoundError:  # Python < 3.11
    sys.exit("redirect-check: needs Python 3.11+ (tomllib); run it through `make docs-check`")

NAME = "redirect-check"
DEFAULT_ROOT = os.path.normpath(os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".."))


def stub_path(old):
    """Return the site/-relative path of the redirect stub zensical writes for source page `old`."""
    page = old[: -len(".md")] if old.endswith(".md") else old
    if page == "index" or page.endswith("/index"):
        page = page[: -len("index")].rstrip("/")
    return os.path.join(page, "index.html") if page else "index.html"


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", default=DEFAULT_ROOT, help="tree holding zensical.toml, docs/ and site/")
    args = parser.parse_args()

    config_path = os.path.join(args.root, "zensical.toml")
    try:
        with open(config_path, "rb") as f:
            config = tomllib.load(f)
    except (OSError, tomllib.TOMLDecodeError) as err:
        print(f"{NAME}: cannot read {config_path}: {err}")
        return 1

    redirects = config.get("project", {}).get("plugins", {}).get("redirects", {}).get("redirect_maps", {})
    if not isinstance(redirects, dict):
        print(f"{NAME}: redirect_maps must be a table of strings to strings")
        return 1

    docs = os.path.join(args.root, "docs")
    site = os.path.join(args.root, "site")
    for path in (docs, site):
        if not os.path.isdir(path):
            print(f"{NAME}: {path} is missing" + (" (run the build first)" if path == site else ""))
            return 1
    errors = []
    for old, new in redirects.items():
        if not isinstance(new, str):
            errors.append(f"{old}: target must be a string, got {type(new).__name__}")
            continue
        if os.path.exists(os.path.join(docs, old)):
            errors.append(f"{old}: source file docs/{old} still exists (delete it in the same commit)")
        target = new.split("#", 1)[0]
        if not os.path.isfile(os.path.join(docs, target)):
            errors.append(f"{old}: target page docs/{target} is missing")
        stub = stub_path(old)
        if not os.path.isfile(os.path.join(site, stub)):
            errors.append(f"{old}: redirect stub site/{stub} is missing (run the build first)")

    for err in errors:
        print(f"{NAME}: {err}")
    if errors:
        return 1
    print(f"{NAME}: OK ({len(redirects)} redirects)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
