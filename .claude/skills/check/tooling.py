#!/usr/bin/env python3
"""Check that what agents are told matches the repository: AGENTS.md and
everything in .claude/.

- Every path they name exists.
- AGENTS.md lists exactly the skills, review agents and hooks there are.
- Skills named in one another exist.

It can't tell whether the words are still true; that takes reading them
(the docs-sync skill).

Usage: tooling.py REPO_ROOT
"""

import json
import pathlib
import re
import sys

ROOT = pathlib.Path(sys.argv[1]).resolve()
CLAUDE = ROOT / ".claude"
# Paths are recognized by their first directory, or as a file at the root.
TOPS = r"(?:\.claude|\.github|charts|cmd|deploy|docs|engine|examples|product)"
PATH = re.compile(rf"(?<![\w./@-])({TOPS}/[\w./*{{}},-]+|[A-Z][\w.-]*\.md)")
# Placeholders, files a script creates, and kubectl's deploy/<name>.
SKIP = re.compile(r"NNNN|/public-pool/charts|\{|\.kubeconfig|\.\.\.|^deploy/pp-")
problems = []


def names(path):
    return path.relative_to(ROOT)


def check_paths(path):
    for found in PATH.findall(path.read_text()):
        target = found.rstrip(".,-/")
        if SKIP.search(found):
            continue
        near = [ROOT, path.parent]
        if not any(
            (b / target).exists() or ("*" in target and any(b.glob(target)))
            for b in near
        ):
            problems.append(f"{names(path)}: {target} doesn't exist")


def same(what, listed, actual):
    for n in sorted(listed - actual):
        problems.append(f"AGENTS.md: names the {what} {n}, which doesn't exist")
    for n in sorted(actual - listed):
        problems.append(f"AGENTS.md: doesn't list the {what} {n}")


agents_md = ROOT / "AGENTS.md"
docs = [agents_md, *sorted(CLAUDE.rglob("*.md"))]
for doc in docs:
    check_paths(doc)

section = agents_md.read_text().split("## Working with Claude Code", 1)[-1]
section = section.split("\n## ", 1)[0]
skills = {p.parent.name for p in CLAUDE.glob("skills/*/SKILL.md")}
same("skill", set(re.findall(r"^\| `/?([\w-]+)` \|", section, re.MULTILINE)), skills)
reviewers = {p.stem for p in CLAUDE.glob("agents/*.md")}
review_text = re.search(r"Review agents.*?\n\n", section, re.DOTALL)
listed = re.findall(r"`([a-z]+-[a-z-]+)`", review_text.group(0) if review_text else "")
same("review agent", set(listed), reviewers)
hooks = {p.name for p in CLAUDE.glob("hooks/*") if p.is_file()}
same("hook", set(re.findall(r"`([\w-]+\.(?:py|sh))`", section)), hooks)

for doc in docs[1:]:
    text = " ".join(doc.read_text().split())
    for skill in re.findall(r"`([\w-]+)` skill|with `([\w-]+)`(?=[.,;]| and)", text):
        name = skill[0]
        if name and name not in skills:
            problems.append(f"{names(doc)}: no skill named {name}")
for d in [*CLAUDE.glob("skills/*/SKILL.md"), *CLAUDE.glob("agents/*.md")]:
    want = d.parent.name if d.name == "SKILL.md" else d.stem
    head = d.read_text().split("---", 2)
    if (
        len(head) < 3
        or f"name: {want}\n" not in head[1]
        or "description: " not in head[1]
    ):
        problems.append(
            f"{names(d)}: front matter needs name: {want} and a description"
        )
settings = json.loads((CLAUDE / "settings.json").read_text())
used = set(re.findall(r"\.claude/hooks/([\w.-]+)", json.dumps(settings)))
for n in sorted(used ^ hooks):
    problems.append(
        f".claude/settings.json: hook {n} is "
        + ("not used" if n in hooks else "missing")
    )

print("\n".join(problems), end="\n" if problems else "")
sys.exit(1 if problems else 0)
