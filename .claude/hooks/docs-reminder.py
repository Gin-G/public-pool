#!/usr/bin/env python3
"""Stop hook: code changed, but no docs and nothing in .claude/ did?

Asks Claude once per session to look (AGENTS.md, "Keeping docs current"), and
then lets it stop. Changes only to tests don't count. Any problem in here lets
it stop.
"""

import json
import pathlib
import re
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[2]
CODE = re.compile(r"^(cmd|engine|product|deploy|\.github|charts)/")
TEST = re.compile(r"_test\.go$|(^|/)tests?/|-test\.py$")
DOCS = re.compile(r"\.md$|^\.claude/|openapi\.yaml$")


def changed(repo):
    out = subprocess.run(
        ["git", "status", "--porcelain", "--untracked-files=all"],
        cwd=repo,
        check=True,
        capture_output=True,
        text=True,
        timeout=10,
    ).stdout
    return [line[3:].split(" -> ")[-1].strip('"') for line in out.splitlines()]


def main():
    call = json.load(sys.stdin)
    if call.get("stop_hook_active"):
        return
    session = re.sub(r"[^\w-]", "", str(call.get("session_id", "")))
    if not session:
        return
    seen = pathlib.Path(tempfile.gettempdir()) / f"public-pool-docs-reminder-{session}"
    if seen.exists():
        return
    files = changed(ROOT)
    code = [
        f for f in files if CODE.search(f) and not TEST.search(f) and not DOCS.search(f)
    ]
    if not code or any(DOCS.search(f) for f in files):
        return
    seen.touch()
    reason = (
        f"Code changed ({', '.join(code[:3])}{', …' if len(code) > 3 else ''}) but no docs and "
        "nothing in .claude/. If the change makes a doc, AGENTS.md, a skill or an agent untrue, "
        "fix it now (docs-sync skill). If not, say so in a few words and stop."
    )
    print(json.dumps({"decision": "block", "reason": reason}))


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, AttributeError, subprocess.SubprocessError) as e:
        print(f"docs-reminder.py: {e}", file=sys.stderr)
