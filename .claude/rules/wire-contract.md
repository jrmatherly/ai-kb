---
paths:
  - "internal/router/**"
  - "internal/handler/**"
  - "client/**"
  - "cli/**"
  - "frontend/src/api/**"
  - "extension/src/shared/api.ts"
  - "mcp-server/**"
  - "miniprogram/utils/request.js"
  - "packages/dsh-ai-kb/src/client.ts"
---

# Wire contract

The router (`internal/router`) and handler of an HTTP route must agree on method, path, query and body names with every consumer: the Go SDK (`client/`, its own module), the CLI (`cli/`, built on the SDK), the frontend (`frontend/src/api/`), the browser extension (`extension/src/shared/api.ts`), the MCP server (`mcp-server/`), the Mini Program (`miniprogram/`) and the DeepSeek plugin (`packages/dsh-ai-kb/`).

- Changing a route or a parameter name: search every consumer (`rg -n '<path-fragment>|<param>' client cli frontend/src/api extension/src/shared mcp-server miniprogram packages/dsh-ai-kb/src`) and change them in the same commit.
- Adding a route: the handler's swagger annotations, `make docs`, and the page under `website-docs/04-api/` that documents it.
- The `wire-contract-reviewer` agent checks a diff for this; run it before committing a route change.
