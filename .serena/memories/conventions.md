# Conventions not in CLAUDE.md or .claude/rules

- DTOs live in `internal/handler/dto`; cross-cutting code in `internal/{errors,logger,middleware,tracing,utils}`.
- `cli/**` is excluded from the root hook's gofmt pass (own module, own CI).
- Go tests sit next to the code, several per-feature files per handler. Frontend tests are `*.test.ts` and `*.test.mjs` under `frontend/src` (plus `frontend/mcpProxy.test.ts`), run by `tsx --test`. docreader tests are `docreader/tests/test_*.py` (unittest).
- Dotfiles: root `.gitignore` ignores `.*` and re-includes a short list; any other tracked dotfile needs `git add -f` or a `!` line.
- `scripts/rebrand/keep.tsv` shields `weknora/<branch>` git refs, which are ours.
