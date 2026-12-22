#!/usr/bin/env python3
"""Pin the released images into a chart's values.yaml (release workflow).

    release-values.py VALUES_YAML IMAGES_FILE VERSION

IMAGES_FILE has one line per image, "<component> <repository> <digest>", as
written by build-images.sh. Each listed component's line under `images:` is
rewritten to that repository, tag VERSION, and digest (the digest wins at
install time; the tag is there for people reading the values). Only the line
is replaced, so comments and layout in values.yaml stay as they are.
"""

import re
import sys


def main() -> int:
    values_path, images_path, version = sys.argv[1:4]
    images = {}
    with open(images_path) as f:
        for line in f:
            if line.strip():
                component, repo, digest = line.split()
                images[component] = (repo, digest)
    with open(values_path) as f:
        full = f.read()
    # Only the top-level `images:` block: other blocks (e.g. openbao.hub) can
    # have lines that look the same.
    m = re.search(r"^images:\n(?:(?:[ \t]+.*|[ \t]*#.*|)\n)*", full, re.MULTILINE)
    if not m:
        print("no top-level images: block", file=sys.stderr)
        return 1
    text = m.group(0)
    for component, (repo, digest) in images.items():
        pattern = re.compile(
            rf"^(  {component}:\s*)\{{[^}}\n]*\}}[ \t]*$", re.MULTILINE
        )
        new = f'{{ repository: {repo}, tag: "{version}", digest: "{digest}", pullPolicy: IfNotPresent }}'
        text, n = pattern.subn(lambda m, new=new: m.group(1) + new, text)
        if n != 1:
            print(
                f"images.{component}: expected one line to replace, found {n}",
                file=sys.stderr,
            )
            return 1
    with open(values_path, "w") as f:
        f.write(full[: m.start()] + text + full[m.end() :])
    return 0


if __name__ == "__main__":
    sys.exit(main())
