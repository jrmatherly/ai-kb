#!/usr/bin/env python3
"""check_doc_claims.py - find repo paths, make targets and variables that tracked Markdown names but the repo lacks.

A claim is only what is written as one, so prose does not match:
  path      `dir/file` in backticks, or the command a line of a code block starts with, when its first folder exists
  target    `make name` in backticks or as a command in a code block
  variable  `NAME_LIKE_THIS` or `NAME=...` in backticks, NAME=... at the start of a code line, and any AIKB_ name

A path may be relative to the root or to any folder above the doc. A gitignored path (a build output) is not checked,
and one with a tracked `.example` is a file the reader creates. A variable is known when any file other than Markdown
names it. Names that are absent on purpose are in doc-claims-allowlist.txt.
Exit 1 when a claim is stale.
"""
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

# History, vendored code and test or sample data are not claims about this tree.
SKIP = re.compile(r"(^|/)(CHANGELOG\.md$|testdata/|sample-data/)|^(third_party|docs/superpowers|\.upstream-review/reviews)/")
VAR = r"[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+"
PATH_CLAIM = re.compile(r"`([^`\s]+)`|^\s*(?:\$ )?(?:(?:bash|sh|node|python3?(?: -I)?) )?([^\s`]+/[^\s`]+)")
TARGET_CLAIM = re.compile(r"(?:^\s*(?:\$ )?|`|&& |; )make (?:-C \S+ )?([a-z][\w-]*)(?![\w*-])")
VAR_CLAIM = re.compile(rf"`({VAR})`|(?:`|^\s*(?:export )?)({VAR})=(?!\$\()|\b(AIKB_[A-Z0-9_]*[A-Z0-9])\b(?!\*)")


def git(root, *args, stdin=None):
    run = subprocess.run(["git", "-C", root, *args], capture_output=True, encoding="utf-8", errors="replace", input=stdin)
    if run.returncode not in (0, 1):  # 1 is "no match" for grep and check-ignore
        sys.exit(f"check_doc_claims.py: git {args[0]}: {run.stderr.strip()}")
    return run.stdout


def stale_claims(root):
    """Yield (doc, line number, kind, name) for every claim that does not resolve."""
    read = lambda f: (Path(root) / f).read_text(encoding="utf-8")
    listed = git(root, "ls-files", "-zco", "--exclude-standard").split("\0")
    files = {f for f in listed if f and os.path.lexists(os.path.join(root, f))}
    paths = files | {str(p) for f in files for p in Path(f).parents}
    targets = {t for f in files if Path(f).name == "Makefile" for t in re.findall(r"^([\w.-]+)\s*:(?!=)", read(f), re.M)}
    variables = set(re.findall(VAR, git(root, "grep", "--untracked", "-hIE", "[A-Z0-9]_[A-Z0-9]", "--", ".", ":!*.md")))

    missing_paths = []
    for doc in sorted(f for f in files if f.endswith(".md") and not SKIP.search(f)):
        if (Path(root) / doc).is_symlink():
            continue
        bases = [str(p) for p in Path(doc).parents]
        fenced = False
        for number, line in enumerate(read(doc).splitlines(), 1):
            if line.lstrip().startswith("```"):
                fenced = not fenced
            if not fenced:
                line = "- " + line  # wrapped prose can start with "make sure": keep the ^ patterns to code blocks
            for quoted, command in PATH_CLAIM.findall(line):
                name = re.sub(r"(:\d+(-\d+)?|#.*)$", "", quoted or command).removeprefix("./").rstrip("/")
                if not re.fullmatch(r"[\w.][\w.@+-]*(/[\w.@+-]+)+", name) or "..." in name:
                    continue
                near = [os.path.normpath(os.path.join(b, name)) for b in bases]
                first = [os.path.normpath(os.path.join(b, name.split("/")[0])) for b in bases]
                if any(f in paths for f in first) and not any(n in paths or n + ".example" in paths for n in near):
                    missing_paths.append((doc, number, name, near))
            for name in TARGET_CLAIM.findall(line):
                if name not in targets:
                    yield doc, number, "make target", name
            for name in {a or b or c for a, b, c in VAR_CLAIM.findall(line)}:
                if name not in variables:
                    yield doc, number, "variable", name

    ignored = gitignored(root, files, {n for *_, near in missing_paths for n in near})
    for doc, number, name, near in missing_paths:
        if ignored.isdisjoint(near):
            yield doc, number, "path", name


def gitignored(root, files, names):
    """The names that the repo's .gitignore files match, asked in an empty repo: the answer must not depend on local
    symlinks (a shared node_modules, a .venv) or build outputs, which make check-ignore fail or differ from CI."""
    with tempfile.TemporaryDirectory() as empty:
        git(empty, "init", "-q")
        for f in files:
            if Path(f).name == ".gitignore":
                (Path(empty) / f).parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(Path(root) / f, Path(empty) / f)
        # With a trailing slash too, because nothing exists there and `dist/` only matches a folder.
        asked = "\0".join(q for n in names if not n.startswith("..") for q in (n, n + "/"))
        out = git(empty, "-c", "core.excludesFile=/dev/null", "-c", "core.ignorecase=false", "check-ignore", "-z", "--stdin", stdin=asked)
        return {q.rstrip("/") for q in out.split("\0")}


def main(root):
    lines = (Path(root) / "scripts/doc-claims-allowlist.txt").read_text(encoding="utf-8").splitlines()
    allowed = {l for l in lines if l and not l.startswith("#")}
    stale = [c for c in stale_claims(root) if c[3] not in allowed]
    for doc, number, kind, name in sorted(stale):
        print(f"{doc}:{number}: no such {kind}: {name}")
    if stale:
        print("Correct the docs above, or list a name that is absent on purpose in scripts/doc-claims-allowlist.txt.", file=sys.stderr)
    return 1 if stale else 0


if __name__ == "__main__":
    sys.exit(main(str(Path(__file__).resolve().parent.parent)))
