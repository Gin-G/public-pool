#!/usr/bin/env python3
# Copyright Public Pool contributors
# SPDX-License-Identifier: Apache-2.0
"""Fails if anything we build or run is pinned by a movable name (ADR-0027 §6):

- every GitHub Action `uses:` a full commit SHA (a tag can be moved);
- every Dockerfile `FROM` names a digest (stubs under product/images/base
  that say sha256:TODO are skipped: they can't build by accident);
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

for df in sorted(root.rglob("Dockerfile")):
    rel = df.relative_to(root)
    if "node_modules" in rel.parts or "charts" in rel.parts:
        continue
    for n, line in enumerate(df.read_text().splitlines(), 1):
        m = re.match(r"\s*FROM\s+(?:--platform=\S+\s+)?(\S+)", line, re.IGNORECASE)
        if not m:
            continue
        ref = m.group(1)
        if "sha256:TODO" in ref or re.fullmatch(
            r"[a-z0-9_-]+", ref
        ):  # a stub, or an earlier stage
            continue
        if not re.search(r"@sha256:[0-9a-f]{64}$", ref):
            errors.append(f"{rel}:{n}: base image not pinned by digest: {ref}")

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

# The services image installs product/requirements.lock with --require-hashes:
# it must pin exactly what pyproject.toml asks for.
import tomllib

deps = tomllib.loads((root / "product/pyproject.toml").read_text())["project"][
    "dependencies"
]
lock = (root / "product/requirements.lock").read_text().lower()
for d in deps:
    name, _, ver = d.partition("==")
    if not re.search(
        rf"^{re.escape(name.lower())}=={re.escape(ver)} \\$", lock, re.MULTILINE
    ):
        errors.append(
            f"product/requirements.lock doesn't pin {d}: regenerate it (docs/releasing.md)"
        )
if "--hash=sha256:" not in lock:
    errors.append("product/requirements.lock has no hashes")

if errors:
    print("Pin check FAILED:\n  - " + "\n  - ".join(errors))
    sys.exit(1)
print("Pin check passed.")
