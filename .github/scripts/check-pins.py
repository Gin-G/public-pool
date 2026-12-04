#!/usr/bin/env python3
# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""Fails if anything we build or run is pinned by a movable name (ADR-0027 §6):

- every GitHub Action `uses:` a full commit SHA (a tag can be moved);
- the chart's third-party images (OpenBao, CloudNativePG Postgres, the
  preflight test image) are pinned by digest.
"""

import pathlib
import re
import sys

root = pathlib.Path(__file__).resolve().parents[2]
errors = []

for wf in sorted((root / ".github/workflows").glob("*.y*ml")):
    for n, line in enumerate(wf.read_text().splitlines(), 1):
        m = re.search(r"uses:\s*([^\s#]+)", line)
        if (
            m
            and not m.group(1).startswith("./")
            and not re.search(r"@[0-9a-f]{40}$", m.group(1))
        ):
            errors.append(
                f"{wf.relative_to(root)}:{n}: action not pinned by commit SHA: {m.group(1)}"
            )

values = (root / "charts/public-pool/values.yaml").read_text()
for name, pattern in {
    "images.openbao.digest": r'openbao:\s*\{[^}]*digest:\s*"sha256:[0-9a-f]{64}"',
    "engine.hub.database.bundled.imageName": r"imageName:\s*\S+@sha256:[0-9a-f]{64}",
    "preflight.testImage": r"testImage:\s*\S+@sha256:[0-9a-f]{64}",
}.items():
    if not re.search(pattern, values):
        errors.append(
            f"charts/public-pool/values.yaml: {name} must be pinned by digest"
        )

if errors:
    print("Pin check FAILED:\n  - " + "\n  - ".join(errors))
    sys.exit(1)
print("Pin check passed.")
