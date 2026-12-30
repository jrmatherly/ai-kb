"""Tests for check_doc_claims: run with `python3 -I scripts/test_check_doc_claims.py`."""

import contextlib
import io
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import check_doc_claims  # noqa: E402

TREE = {
    "Makefile": "GO := go\nbuild: deps\n\tgo build\n",
    "scripts/run.sh": 'echo "$AIKB_PORT" "$S3_ENDPOINT"\n',
    "cli/cmd/root.go": "",
    "config/models.json.example": "{}",
    ".gitignore": "dist/\n",
    "web/.gitignore": "/out\n",
}


class CheckDocClaimsTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        subprocess.run(["git", "init", "-q", tmp.name], check=True)
        for name, text in TREE.items():
            self.write(name, text)

    def write(self, name, text):
        (self.root / name).parent.mkdir(parents=True, exist_ok=True)
        (self.root / name).write_text(text, encoding="utf-8")

    def stale(self, text, doc="README.md"):
        self.write(doc, text)
        return sorted(name for _, _, _, name in check_doc_claims.stale_claims(str(self.root)))

    def test_paths(self):
        self.assertEqual(self.stale("`scripts/run.sh:3` `scripts/` `./cli/cmd/root.go#L1`"), [])
        self.assertEqual(self.stale("see `scripts/gone.sh` and `cli/cmd/gone.go:12`"), ["cli/cmd/gone.go", "scripts/gone.sh"])
        self.assertEqual(self.stale("```bash\nbash scripts/gone.sh --flag\n./scripts/gone2.sh\n```"), ["scripts/gone.sh", "scripts/gone2.sh"])

    def test_quoted_path_at_the_start_of_a_line(self):
        for text in ("  `scripts/gone.sh` x", "**`scripts/gone.sh`**", "(`scripts/gone.sh`)", "|`scripts/gone.sh`|x|"):
            self.assertEqual(self.stale(text), ["scripts/gone.sh"], text)

    def test_wrapped_prose_is_not_a_command(self):
        self.assertEqual(self.stale("make sure that\n  scripts/cli are both\nOLD_NAME=x"), [])

    def test_path_relative_to_a_folder_above_the_doc(self):
        self.assertEqual(self.stale("`cmd/root.go`", "cli/docs/guide.md"), [])
        self.assertEqual(self.stale("`cmd/gone.go`", "cli/docs/guide.md"), ["cmd/gone.go"])

    def test_not_a_path_claim(self):
        self.assertEqual(self.stale("see `other/repo` `scripts/*.sh` `scripts/<name>.sh` `/scripts/x`"), [])
        self.assertEqual(self.stale("the file scripts/gone.sh in prose"), [])

    def test_ignored_and_example_paths(self):
        self.assertEqual(self.stale("`web/dist/app.js` `web/dist` `web/out/x` `config/models.json`"), [])
        self.assertEqual(self.stale("`web/DIST/x`"), ["web/DIST/x"])
        self.assertEqual(self.stale("`scripts/out/x`"), ["scripts/out/x"])

    def test_ignored_path_below_a_local_symlink(self):
        os.symlink(self.root / "cli", self.root / "web/dist")
        self.assertEqual(self.stale("`web/dist/app.js`"), [])

    def test_make_targets(self):
        self.assertEqual(self.stale("`make build` `make -C cli build`\n```\nmake build && make gone\n```"), ["gone"])
        self.assertEqual(self.stale("`make bu-*` and we make sure"), [])

    def test_variables(self):
        self.assertEqual(self.stale("`AIKB_PORT` `S3_ENDPOINT=x` AIKB_* `AIKB_PORT_*`"), [])
        self.assertEqual(self.stale("AIKB_GONE, `OLD_NAME`\n```\nexport OLD_FLAG=1\n```"), ["AIKB_GONE", "OLD_FLAG", "OLD_NAME"])
        self.assertEqual(self.stale('```\nSESSION_ID=$(curl x)\n```\nplain OLD_NAME'), [])

    def test_variable_beside_a_byte_that_is_not_utf8(self):
        (self.root / "latin1.txt").write_bytes(b"LATIN_NAME \xe9\n")
        self.stale("`LATIN_NAME`")

    def test_a_git_error_is_not_a_pass(self):
        with tempfile.TemporaryDirectory() as no_repo, self.assertRaises(SystemExit):
            list(check_doc_claims.stale_claims(no_repo))

    def test_history_is_skipped(self):
        self.assertEqual(self.stale("`scripts/gone.sh`", "CHANGELOG.md"), [])

    def test_exit_status_and_allowlist(self):
        self.write("scripts/doc-claims-allowlist.txt", "# why\nscripts/gone.sh\n")
        self.write("README.md", "`scripts/gone.sh`")
        self.assertEqual(check_doc_claims.main(str(self.root)), 0)
        self.write("README.md", "`scripts/gone2.sh`")
        with contextlib.redirect_stdout(io.StringIO()) as out, contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(check_doc_claims.main(str(self.root)), 1)
        self.assertEqual(out.getvalue(), "README.md:1: no such path: scripts/gone2.sh\n")


if __name__ == "__main__":
    unittest.main()
