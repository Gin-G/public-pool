#!/usr/bin/env python3
"""PreToolUse hook: stop file edits that break rules CI can't undo, or catches late.

- A committed migration must never change: installed hubs have already run it.
- The chart's CRD files are copies; edit the originals.
- engine/ never imports product/ (ADR-0001).

Reads the tool call on stdin. Prints a denial, or nothing to let it through.
Any problem in here lets the call through: CI still checks all three.
"""

import json
import os
import pathlib
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
PRODUCT_IMPORT = '"github.com/Gin-G/public-pool/product'


def reason(path, new_text):
    rel = os.path.relpath(os.path.realpath(path), ROOT)
    if rel.startswith("engine/hub/store/migrations/") and rel.endswith(".sql"):
        tracked = subprocess.run(
            ["git", "cat-file", "-e", f"HEAD:{rel}"],
            cwd=ROOT,
            check=False,
            capture_output=True,
            timeout=5,
        )
        if tracked.returncode == 0:
            return f"{rel} is committed, and installed hubs have already applied it. Add a new migration with the next number instead."
    if rel.startswith("charts/public-pool/files/crds/"):
        name = os.path.basename(rel)
        src = "engine/crds" if ".engine." in name else "product/crds"
        return f"{rel} is a copy. Edit {src}/{name}, then cp it here."
    if rel.startswith("engine/") and rel.endswith(".go") and PRODUCT_IMPORT in new_text:
        return "engine/ must never import product/ (ADR-0001). Add an extension point in engine/ and wire it up in cmd/."
    return None


def main():
    call = json.load(sys.stdin).get("tool_input", {})
    path = call.get("file_path")
    if not path:
        return
    why = reason(path, call.get("new_string") or call.get("content") or "")
    if why:
        print(
            json.dumps(
                {
                    "hookSpecificOutput": {
                        "hookEventName": "PreToolUse",
                        "permissionDecision": "deny",
                        "permissionDecisionReason": why,
                    }
                }
            )
        )


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, AttributeError, subprocess.SubprocessError) as e:
        print(f"guard.py: {e}", file=sys.stderr)
