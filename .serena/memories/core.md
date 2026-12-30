# AI KB (ai-kb, copy of Tencent/WeKnora)

- `CLAUDE.md` (= `AGENTS.md` symlink) holds the project rules, `.claude/rules/*.md` the per-area ones (plain Markdown; `paths:` says which files each covers). Memories only add what those do not say.
- Source map (root Go module `github.com/jrmatherly/ai-kb`):
  - `cmd/server` entry (`main.go`, `bootstrap.go`); other binaries `cmd/desktop`, `cmd/download`, `cmd/milvus-migrate`.
  - `internal/handler` HTTP handlers (Gin) -> `internal/application/service` -> `internal/application/repository`; `internal/types` shared types, `internal/infrastructure/{chunker,docparser,web_fetch,web_search}`, `internal/models` (provider/protocol/catalog layers), `internal/agent`, `internal/mcp`, `internal/mcpserver`, `internal/sandbox`, `internal/localsandbox`, `internal/router`, `internal/middleware`.
  - Separate Go modules: `cli/` (own AGENTS.md, CHANGELOG, Makefile), `client/` (Go SDK), `third_party/anydoc-go/`. The Go packages `docreader/{client,proto}` belong to the root module.
  - `frontend/` Vue 3 app, traps in `mem:frontend/core`. `docreader/` Python gRPC parser, layout and tests in `mem:docreader/core`.
  - `config/*.yaml` (builtin agents, agent type presets, models overlay), `helm/`, `docker/`, `docker-compose*.yml`, `website-docs/` docs site, `docs/` swagger output.
- Upstream archive and cherry-pick mechanics: `mem:upstream`. Commands not in the validate skill: `mem:suggested_commands`. Repo traps: `mem:conventions`.
