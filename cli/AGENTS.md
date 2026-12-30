# AGENTS.md

This is the AI KB CLI (`aikb`), a command-line client for the AI KB RAG server. The module path is `github.com/jrmatherly/ai-kb/cli`.

The wire contract for AI agents *consuming* `aikb` output (JSON shape, exit codes, error format) is documented below and in [README.md](README.md). Read this file if you're integrating with the CLI binary. Build, test and architecture details follow the wire contract sections.

## Wire contract for AI agents

This CLI's primary consumers include AI agents (Claude Code, Cursor, Gemini CLI,
etc.). Output format is the agent-facing API. **Every error message and every
JSON field you write becomes part of an agent's decision-making input.**

### Stdout (success path)

Commands emit a symmetric envelope under `--format json`, the default. `auth token`
prints the raw token by default and needs an explicit `--format json`;
`doc download --output -` writes the raw bytes and never an envelope;
`session resume` and `mcp serve` never emit it. Optional
fields are `omitempty`, so they only appear when populated:

```json
// list (kb list, doc list, ...): data is an array, meta carries count
{
  "ok": true,
  "data": [ {"id": "kb_abc", "name": "prod"} ],
  "meta": {"count": 1},
  "profile": "prod"
}

// single resource (kb view, doc view, ...): data is an object
{
  "ok": true,
  "data": {"id": "kb_abc", "name": "prod", "description": "..."},
  "profile": "prod"
}

// mutation success with no payload (some delete / edit paths)
{"ok": true, "profile": "prod"}
```

`data` is omitted on mutation-only success (no payload). `meta` carries
`count`, `has_more`, `total_count` (result size before client-side `--limit`),
batch `successes`/`failures`, `hint`, and `dry_run`/`plan`, and is omitted
when empty. `profile` echoes the resolved profile name and is omitted when no
profile is configured.

### Stderr (error path)

Errors emit an error envelope on stderr (`--format json`, the default) or prose
`code: message\nhint: ...\nretry: ...` (`--format text`):

```json
{
  "ok": false,
  "error": {
    "type": "auth.unauthenticated",
    "message": "fetch current user: HTTP error 401",
    "exit_code": 3,
    "hint": "run `aikb auth login`",
    "retry_argv": ["aikb", "auth", "login"],
    "retry_after_seconds": 0,
    "retryable": false,
    "risk": {"level": "destructive", "action": "noun.verb"},
    "detail": {}
  }
}
```

`type` is the typed code and `exit_code` the process exit code (see [Error code reference](#error-code-reference)
below). `hint` is prose; `retry_argv` is the suggested next argv as a JSON
string array. For non-destructive errors agents may execute it; on exit-10
(`input.confirmation_required`) it is informational only - the human must
approve the destructive write explicitly. See "Exit-10 anti-patterns" for
details.
`retry_after_seconds` mirrors HTTP `Retry-After`. `retryable` says whether
re-running the same command may succeed (true for transient failures such as
timeouts and rate limits, false for deterministic ones such as auth or bad
input) and is omitted when unknown. `risk` tags high-risk writes.
`detail` carries structured per-error context (e.g. `unknown_subcommand`'s
`available[]` list).

### Chat / session ask output

The default `--format json` buffers a bounded answer-event projection into one
envelope (`{ok:true,data:{events:[...],session_id,...}}`); `--reference` and
`--verbose` widen it. `--format ndjson` emits one JSON object per line with no
envelope: the CLI injects one `init` line at the head, then SDK
`StreamResponse` objects pass through verbatim:

```jsonl
{"type":"init","session_id":"...","kb_id":"...","profile":"..."}
{"response_type":"thinking","content":"..."}
{"response_type":"tool_call","tool_calls":[]}
{"response_type":"answer","content":"Hello"}
{"response_type":"complete","done":true}
```

`session ask` puts `agent_id` in `init` instead of `kb_id`. For prose
rendering, pass `--format text`.

### CLI vs server SDK contract boundary

The CLI wire contract covers:

- ✅ Envelope wire shape (success + error)
- ✅ CLI-injected events (`init` only)
- ✅ NDJSON line shape (one bare JSON object per line)
- ✅ Passthrough discipline (CLI doesn't rename SDK events)

The CLI wire contract does NOT cover:

- ❌ Specific SDK event names (`answer` / `tool_call` / `complete` / ...)
- ❌ SDK event field shapes (server's own version contract)

The CLI contract and the server's wire contract are versioned independently:
agents pin against the CLI surface, while server-side event shape evolves on
its own track.

### The one rule

Every error message you write will be parsed by an AI to decide its next action.
Make errors structured, actionable, and specific.

### Environment variables

| Variable | Purpose |
| --- | --- |
| `AIKB_HOST` | Server base URL for stateless env-credential auth (with `AIKB_API_KEY` or `AIKB_TOKEN`); no profile or `auth login` needed. |
| `AIKB_API_KEY` | API key sent as `X-API-Key`. Zero-disk; `auth token` echoes it with `profile: "(env)"`. |
| `AIKB_TOKEN` | Bearer JWT, the alternative to `AIKB_API_KEY`. |
| `AIKB_PROFILE` | Active profile name. Equivalent to the global `--profile <name>` flag; overridden by `--profile`. Useful in CI scripts that cannot pass global flags. |
| `AIKB_FORMAT` | Default `--format` value (`text \| json \| ndjson`). Overridden by explicit `--format`; overrides config.yaml `defaults.format`. Invalid values ignored silently. `--jq` still selects JSON over a `text` default. |
| `AIKB_KB_ID` | Default KB ID for commands that accept `--kb`. Overridden by `--kb`. |
| `AIKB_LOG_LEVEL` | SDK debug log level (`error \| warn \| info \| debug`). Overridden by `--log-level`. |
| `AIKB_AGENT_HELP` | Set to `1` to emit structured JSON agent-help (machine-readable) instead of human help text when `--help` is invoked. |

> **Note for agents - machine-readable version and help:** The `--version` flag
> and `--help` flag on the root command bypass `--format json` and always emit
> prose (cobra built-in paths). For machine-readable output use the `version`
> subcommand (`aikb version --format json`) or `AIKB_AGENT_HELP=1
> aikb <cmd> --help` (or `aikb schema <cmd>`).

## Versioning and breaking changes

`CHANGELOG.md` `### Breaking` sections are authoritative. The payload carries no
`schema_version`: the binary version is the contract version.

For agents: pin the release tag in your skill's `tested_against` field; bump
`tested_against` only after manually validating against the new CLI.

## Build, Test, and Lint

```bash
go build -o aikb .                              # build (from cli/)
go test -count=1 ./...                             # unit + contract tests
go test -run TestFoo ./internal/format/            # single test
go test ./acceptance/contract/ -args -update       # refresh wire goldens
go test -tags acceptance_e2e ./acceptance/e2e/...  # live-server e2e (gated by env)
go vet ./...
```

Both `go test -count=1 ./...` and `go vet ./...` must pass before committing.

## Architecture

Entry point: `main.go` → `cmd.Execute(ctx)` → `cmd.NewRootCmd(cmdutil.New())`.

Key packages:

- `cmd/<name>/` - cobra command implementations, one subdir per top-level command
- `internal/cmdutil/` - `Factory`, `FormatOptions`, typed `Error`, exit-code mapping, destructive-write confirm, KB id-or-name resolve
- `internal/format/` - JSON, NDJSON and jq writers
- `internal/iostreams/` - global IO singleton + TTY detection + `SetForTest` swap
- `internal/secrets/` - `Store` interface; `KeyringStore` primary, `FileStore` 0600 fallback, `MemStore` for tests
- `internal/prompt/` - `TTYPrompter` (password no-echo) + `AgentPrompter` (non-TTY no-prompt sentinel)
- `internal/sse/` - `Accumulator` for chat / session ask SSE streams
- `internal/mcp/` - curated 10-tool stdio MCP server (wired by `cmd/mcp/serve.go`)
- `client/` (sibling module at the repo root) - the Go SDK

## Command Structure

A command `aikb foo bar` lives in `cmd/foo/bar.go` with `bar_test.go`.

### Canonical Examples

- **Command + tests**: `cmd/kb/list.go` and `list_test.go`
- **Destructive write + confirm protocol**: `cmd/kb/delete.go`
- **SSE streaming command**: `cmd/chat/chat.go`
- **Factory wiring**: `internal/cmdutil/factory.go`

### The Options + Narrow Service Pattern

Every command follows this structure (see `cmd/kb/list.go`):

1. `Options` struct with flag-bound fields
2. `Service` interface declaring only the SDK methods this command calls. `*sdk.Client` satisfies it implicitly via duck typing.
3. `NewCmd<Verb>(f *cmdutil.Factory) *cobra.Command` constructor - flag registration + `cmdutil.AddFormatFlag`
4. Separate `run<Verb>(ctx, opts, fopts, svc, args...)` with the business logic - the test injection point

Key rules:

- Each command owns its own `Service` interface; do NOT share interfaces across `cmd/*` packages. Per-file dependency graph is the goal.
- Lazy-init `f.Client()` / `f.Secrets()` / `f.Prompter()` inside `RunE`, not the constructor (else `--help` forces auth).
- Required flags: `_ = cmd.MarkFlagRequired("name")` - cobra returns the error only on registration-time typo.
- New subtrees register in `cmd/root.go NewRootCmd`. Verb subtrees register their leaves in the subtree's own `NewCmd`.

### Command Examples and Help Text

Use a Go raw string with `aikb` as the example prefix. Keep one-line `Short` ≤ 70 chars; `Long` may run multi-paragraph; `Example` always includes `aikb` so copy-paste works:

```go
Example: `  aikb kb view <id>
  aikb kb view kb_abc --format json
  aikb kb view kb_abc --format json --jq '.data | {id, name}'`,
```

### JSON Output

Add `--format` / `--jq` via `cmdutil.AddFormatFlag(cmd, fieldNames...)`. In `RunE`:

```go
fopts, err := cmdutil.CheckFormatFlag(c)
if err != nil { return err }
fopts.ResolveDefault(iostreams.IO.IsStdoutTTY())
// ...
if fopts.WantsJSON() {
    return fopts.Emit(iostreams.IO.Out, result, meta) // meta: *output.Meta or nil
}
```

`Emit` is the single source for the JSON envelope - it honors `--format json|ndjson` and `--jq <expr>` filtering. Never call `format.WriteJSON*` directly from a command. See `cmd/kb/list.go`.

### Destructive Writes

Commands that delete / empty / overwrite call `cmdutil.ConfirmDestructive(p, yes, fopts.WantsJSON(), verb, what, id, action, retryArgv)` before mutation (tagged with `cmdutil.SetRisk`); reversible updates call `cmdutil.ConfirmWrite` with the same arguments (tagged with `cmdutil.SetWriteRisk`). In non-TTY OR JSON-output mode without `-y`, it returns `CodeInputConfirmationRequired` → exit 10. See `internal/cmdutil/confirm.go`.

## Testing

### Narrow Service Fakes

Each command's `runX(ctx, opts, fopts, svc, ...)` takes its interface, not `*sdk.Client`. Tests inject plain-struct fakes:

```go
type fakeBarSvc struct {
    gotID string
    resp  *sdk.Bar
    err   error
}
func (f *fakeBarSvc) GetBar(_ context.Context, id string) (*sdk.Bar, error) {
    f.gotID = id
    return f.resp, f.err
}
```

No mocking library; the narrow-interface design makes fakes 5 lines each.

### IOStreams in Tests

```go
out, errBuf := iostreams.SetForTest(t)  // bytes.Buffer sinks, non-TTY
ios, _ := iostreams.SetForTestWithTTY(t) // simulate terminal
```

### Confirm Prompts

Use `testutil.ConfirmPrompter{Answer: bool, Err: error}` from `internal/testutil/`. Single source for the prompt double - do NOT re-define `confirmPrompter` per package.

### Assertions

Use `testify`: `require` for error checks, `assert` for value comparisons.

### Acceptance: Wire-Shape Goldens

`acceptance/contract/wire_test.go` drives the in-process cobra tree against `httptest.Server` fixtures and compares stdout to `acceptance/testdata/wire/<case>.json`. Error-path cases also assert stderr contains the typed code substring (e.g. `auth.unauthenticated`). Update goldens with `go test ./acceptance/contract/ -args -update`.

## Code Style

- Add godoc to every exported function, type, and constant. Explain *why*, not *what* - the name already says *what*.
- Don't comment to restate the code. Delete comments that narrate the next line.
- Don't reference task numbers, commit SHAs, or version tags in inline comments - they belong in CHANGELOG or git log.
- No em dashes (U+2014) in Go source or docs. Use ASCII `-` or rewrite the sentence.
- Don't add a helper for a single caller - inline.

## Error Handling

Typed error helpers in `internal/cmdutil/errors.go`:

- `cmdutil.NewError(code, msg)` - fresh typed error
- `cmdutil.WrapHTTP(err, format, args...)` - wrap an SDK error + classify from HTTP status (404 → `resource.not_found`, 401 → `auth.unauthenticated`, …). Use at every SDK call site.
- `cmdutil.Wrapf(code, err, format, args...)` - explicit wrap with a chosen code
- `cmdutil.NewFlagError(err)` - flag / argument problem → exit 2
- `cmdutil.SilentError` - exit 1 without printing (when output already emitted)
- `cmd.MarkFlagsMutuallyExclusive("a", "b")` - cobra-level mutex

Errors go to STDERR via `cmdutil.PrintError(w, err)`: the error envelope by default, prose under `--format text`. STDOUT stays empty on failure, except for `cmdutil.RunBatch` commands and `doc wait`: they write the results to stdout, exit non-zero and write no error to stderr.

User-facing exit-code mapping lives in [README.md "Exit codes"](README.md#exit-codes). When adding a new `ErrorCode` constant, also append to `AllCodes()` so the acceptance contract picks it up.

## Error code reference

> **Audience:** AI agents and scripted callers parsing `aikb` stderr.
> Code authors writing new error sites - see [`## Error Handling`](#error-handling) above.

When `aikb` exits non-zero under the default `--format json`, stderr carries
the error envelope above: branch on `error.type` and `error.exit_code`. Under
`--format text` it is a structured triplet:

```text
<code>: <message>
hint: <actionable next step>
```

Text-mode consumers parse the first colon to extract the typed code. The exit code class (see [`README.md` "Exit codes"](README.md#exit-codes)) controls retry / surface decisions; the typed code disambiguates within a class.

<!-- ERROR_REFERENCE_START -->
<!-- DO NOT EDIT manually below this marker. Add new codes to
     internal/cmdutil/errors.go + register in AllCodes() + add a row here.
     The CI scan in errors_doc_test.go enforces parity. -->

| Code | Exit | Retryable | Default hint |
| --- | --- | --- | --- |
| `auth.unauthenticated` | 3 | no (run `auth login`) | run `aikb auth login` |
| `auth.token_expired` | 3 | yes (after refresh) | your session expired; run `aikb auth login` to re-authenticate |
| `auth.bad_credential` | 3 | no (re-login) | run `aikb auth login` |
| `auth.forbidden` | 3 | no | active profile lacks permission for this resource |
| `auth.cross_tenant_blocked` | 3 | no | verify tenant profile with `aikb auth status` |
| `auth.tenant_mismatch` | 3 | no | verify tenant profile with `aikb auth status` |
| `input.invalid_argument` | 5 (value) / 2 (cobra parse) | no | see `aikb <command> --help` for valid usage |
| `input.missing_flag` | 5 | no | see `aikb <command> --help` for valid usage |
| `input.confirmation_required` | 10 | **NO automatic retry** | high-risk write - re-run with `-y/--yes` after the user explicitly approves |
| `input.unknown_subcommand` | 5 | no | (no canonical hint; the command path has no such subcommand, the detail carries the `available` list, retry with `<path> --help`) |
| `resource.not_found` | 4 | no | verify the resource ID and try again |
| `resource.already_exists` | 1 | no | (no canonical hint; the error names the duplicate: a name, an already-uploaded file's content or a URL) |
| `resource.locked` | 1 | maybe (transient lock) | (no canonical hint; check resource state) |
| `server.error` | 7 | yes (with backoff for 5xx) | (no canonical hint) |
| `server.timeout` | 7 | yes (with backoff) | request timed out; retry, or run `aikb doctor` to check connectivity |
| `server.rate_limited` | 6 | yes (back off, then retry) | rate-limited; retry after a few seconds |
| `server.session_create_failed` | 1 | yes (with backoff) | could not create a chat session; pass `--session` to reuse an existing session |
| `server.incompatible_version` | 7 | no (upgrade required) | run `aikb doctor` to see version skew details |
| `network.error` | 7 | yes (with backoff) | check base URL reachability with `aikb doctor` |
| `operation.timeout` | 124 | yes (raise `--timeout`) | wait timed out; raise `--timeout` or check the underlying job |
| `operation.failed` | 1 | no (target reached terminal failure) | (no canonical hint; the error names the targets that reached a terminal failure, e.g. doc parse_status=failed) |
| `operation.cancelled` | 1 (`main` raises it to 130 when the root context was signal-cancelled, the Unix convention) | no | operation cancelled by signal (Ctrl-C / SIGTERM) |
| `local.config_corrupt` | 1 | no (manual fix) | remove `~/.config/aikb/config.yaml` and re-run `aikb auth login` |
| `local.profile_not_found` | 1 | no | (no canonical hint; check `aikb profile list`) |
| `local.file_io` | 1 | no | check file permissions under `$XDG_CONFIG_HOME/aikb/` |
| `local.kb_id_required` | 1 | no | run `aikb link` to bind this directory to a knowledge base, or pass `--kb` |
| `local.kb_not_found` | 1 | no | list available with `aikb kb list` |
| `local.keychain_denied` | 1 | no (system-level) | verify keyring access; falls back to file storage |
| `local.project_link_corrupt` | 1 | no | remove `.aikb/project.yaml` and run `aikb link` again |
| `local.sse_stream_aborted` | 1 | yes (rerun chat / session ask) | the streaming answer was cut off mid-flight; retry, or pass `--format json` to buffer the full response |
| `local.unimplemented` | 1 | no | (no canonical hint; planned in a future release) |
| `local.upload_file_not_found` | 1 | no | verify the path is correct and readable |
| `local.user_aborted` | 1 | no (user said no) | no action taken; pass `-y/--yes` to skip the confirmation prompt |
| `internal.error` | 1 | no | (no canonical hint; an untyped error reached the top, a bug or unmapped dependency error, and a recurring one is a classification gap worth reporting) |

<!-- ERROR_REFERENCE_END -->

## Exit-10 anti-patterns

Exit code 10 (`input.confirmation_required`) means the CLI wants the user's explicit
approval. Show the user the envelope and wait. Never add `-y/--yes`, run
`retry_argv`, retry with backoff or switch to another verb on your own, and never
carry one approval over to a later call.

## Stream recovery

`aikb session resume` replays all stored events of a message from the first one, then
tails new ones. The replay merges answer fragments: discard what you collected from
the dropped stream and rebuild it from the replay, without repeating side effects.
Where the ids come from and how long the buffer lives:
[README.md "Resuming streams"](README.md#resuming-streams).

## Dry-run contract

`--dry-run` is available on every mutation command except `auth login`, `chat` and
`session ask`, and on `aikb api` for any write (`-X POST/PUT/PATCH/DELETE`, or a
body, which implies POST; GET is refused, exit 2). It prints the success envelope without `data`, with
`meta.dry_run: true` and `meta.plan`, and exits 0. Examples:
[README.md "Dry-run preview"](README.md#dry-run-preview).

- It is offline: no SDK call, no `Factory.Client()`, no name resolution, no writes. It works without a profile.
- It never asks for confirmation (no exit 10), with or without `-y`.
- `plan.args` holds the raw user input: names are not resolved, and an update lists only the fields the user set.
- `plan.body` of `aikb api` echoes the full body to stdout, secrets included.

## Risk metadata

Agents see the same `risk.action` string (in the form `noun.verb`) on three independent surfaces:

1. **Error envelope** - `envelope.error.risk` (`{level, action}`) on an exit-10 confirmation-required error, so the agent can decide whether to escalate to the user. `level` is `destructive` or `write` (reversible updates). `aikb schema <cmd>` reports each command's `risk`; `doc.delete_all`, `api.delete`, `api.put` and `api.patch` appear only in the envelope.

2. **Help text** - a `Risk: <action> (<level>)` line prepended to the top of `--help` output on every gated cobra command. `aikb api` is intentionally excluded: it is a generic HTTP passthrough whose risk depends on the method, so a static Risk: line would mislead for non-DELETE methods.

3. **MCP tool annotations** - `Tool.Annotations.destructiveHint` / `readOnlyHint` / `idempotentHint` / `openWorldHint` on every tool returned by `aikb mcp serve`.

The three surfaces do not auto-sync: each is wired separately so agents that only consume one surface still get the signal, and a new destructive command must set the first two.

## MCP Tool Surface

`aikb mcp serve` exposes 10 read and chat tools and no destructive ones, because a
user JWT or a full-access key still has write access. The list is registered by hand
in `registerTools` (`internal/mcp/tools.go`); adding a tool is a deliberate API
expansion.

## Command surface design SOP

Before specifying any CLI command, do this in order:

1. `grep -A 50 "type Foo struct" client/foo.go` - dump SDK request/response schemas.
2. List every field with type and source line.
3. For each field, decide: hot-path flag / config-file only / hidden / never-expose.
4. Cross-check pagination signatures: an SDK `(ctx, id, page, pageSize)` shape demands `--limit` + `--all-pages` + `--page-size` on the CLI side.
5. ONLY THEN consult mainstream CLI conventions to choose flag names, positionals, mutex, and confirm semantics.
6. Decide which fields are "top use case" (flag) / "advanced" (`--config-file` or escape hatch via `aikb api`). Don't try to flag-cover every SDK field - mature CLIs that curate ship a tighter surface; CLIs that 1:1 mirror their API pay the UX cost.

## CRUD command flag conventions

CRUD commands follow the **hard-required-flags** pattern: every required input is a flag or positional, and a missing one yields an immediate `input.invalid_argument` exit (exit 2, a Cobra parse error). The contrast is **TTY-prompts-fill**, where missing input opens an interactive prompt; that pattern is reserved for `auth login` (the one command where a human must be at the terminal).

Required-input idioms in this codebase:

- Positional required: `cobra.ExactArgs(N)` or `cobra.MinimumNArgs(1)`
- Flag required: `cmd.MarkFlagRequired("flag")`
- Custom required (e.g., `agent update` needs at-least-one-edit-flag): RunE-level validation that returns `input.invalid_argument`
- Mutex: `cmd.MarkFlagsMutuallyExclusive("a", "b")`

- **Agent help blob**: Commands MAY call
  `cmdutil.SetAgentHelp(cmd, cmdutil.AgentHelp{...})` to expose a stable
  JSON used_for / required_flags / examples / output / warnings shape.
  Activated by `AIKB_AGENT_HELP=1` at `--help` time. Warnings are
  always rendered in human help (stderr, not env-gated). Applied to
  every leaf command; `aikb schema` enumerates them. A new command adds
  its own call in its `NewCmd`.

## Status / check verb pair pattern

When a resource has both a cheap "is it alive?" probe and a deeper
"verify its dependencies / aggregate state" probe, expose them as two
verbs so the verb itself communicates cost:

- `status <id>` - single HTTP, returns reachable + cheap fields.
- `check  <id>` - 1 + N HTTP, adds derived state that needs follow-up
  calls (e.g., aggregating `failed_count` via doc-list page-walk,
  probing every KB in an agent's scope).

Current pairs: `kb status` / `kb check`, `agent status` / `agent check`.
The deep verb's `Long` help text must enumerate the extra HTTP calls so
cost is predictable.

## Long-poll wait commands

`doc wait <doc-id> [<doc-id>...]` is the model for any future
`wait` command:

- Always wait-all on multi-target (no fail-fast flag); compose in shell
  (`wait id1 && wait id2`) when fail-fast is needed.
- Exponential backoff with jitter (initial `--interval`, cap 15s).
- Concurrency capped (5 in flight); large fan-out via `xargs -P`.
- Exit-code priority: failed (1) > timeout (124) > completed (0). The
  failed bucket is `operation.failed`, not `server.error` - a target's
  own terminal failure is not a transient transport issue.
- Validate `--format` / `--jq` before polling so an invalid flag does
  not cost the caller a multi-minute poll.
