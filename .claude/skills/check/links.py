#!/usr/bin/env python3
"""Check that relative links in Markdown point at files that exist, and so do
full links to this repository's main branch.

Usage: links.py REPO_ROOT
"""

import pathlib
import re
import sys

ROOT = pathlib.Path(sys.argv[1]).resolve()
LINK = re.compile(r"\]\(([^)\s]+)\)")
CROSS = {"https://github.com/Gin-G/public-pool/": ROOT}
bad = 0
for md in sorted(ROOT.rglob("*.md")):
    if "node_modules" in md.parts:
        continue
    text = re.sub(r"```.*?```", "", md.read_text(), flags=re.DOTALL)
    for link in LINK.findall(text):
        target = link.split("#")[0]
        base = md.parent
        for prefix, root in CROSS.items():
            m = re.match(re.escape(prefix) + r"(?:blob|tree)/main/(.*)", target)
            if m:
                base, target = root, m.group(1)
        if not target or re.match(r"[a-z]+:", target):
            continue
        if not (base / target).exists():
            print(f"{md.relative_to(ROOT)}: broken link {link}")
            bad = 1
sys.exit(bad)
