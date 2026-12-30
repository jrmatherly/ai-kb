# Upstream provenance

- Workflow, markers, deviations and adoption rules: the `upstream-review` skill (`.claude/skills/upstream-review/SKILL.md`). State: `.upstream-review/`.
- Seed commit `97796c637aa53713edc846bd0a39470d687f0fdf`. Our first commit is the seed tree minus `.github/` with an edited `.gitignore`.
- `private/archive/` (gitignored) holds `OLD-.git` (full upstream clone, `git --git-dir=private/archive/OLD-.git log ...`), `OLD-.github` and `removed/<path>` backups of every upstream file we delete.
- `git cherry-pick -x` works without shared history: its base is the picked commit's own parent, and the merge is per hunk, so translated files still take non-overlapping upstream hunks.
