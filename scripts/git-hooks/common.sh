#!/usr/bin/env bash
# Shared helpers for the AI KB git hooks and scripts/validate.sh.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

hook_skip() {
  [[ "${SKIP_HOOKS:-}" == "1" ]]
}

log_step() {
  printf '→ %s\n' "$*"
}

log_ok() {
  printf '✓ %s\n' "$*"
}

log_fail() {
  printf '✗ %s\n' "$*" >&2
}

# The one markdownlint-cli2 pin, run as `npx --yes "$MARKDOWNLINT_CLI2"` by validate.sh and pre-commit;
# .claude/hooks/post-edit.sh reads it from this line.
# shellcheck disable=SC2034
MARKDOWNLINT_CLI2=markdownlint-cli2@0.23.3

# File types we expect hand-edited in PRs (skip sample-data / generated blobs).
WHITESPACE_PATHSPECS=(
  '*.go'
  '*.ts' '*.tsx' '*.vue' '*.js' '*.mjs'
  '*.yaml' '*.yml' '*.json'
  '*.sh' '*.sql'
  'Makefile'
)

# Best-effort fetch so the push base matches origin/main.
ensure_origin_main() {
  git -C "$ROOT" fetch origin main --quiet 2>/dev/null || true
}

# Prefer the open PR's base SHA when gh is available.
pr_diff_base_ref() {
  ensure_origin_main
  if command -v gh >/dev/null 2>&1; then
    local base_sha
    base_sha="$(gh pr view --json baseRefOid --jq .baseRefOid 2>/dev/null || true)"
    if [[ -n "$base_sha" && "$base_sha" != "null" ]]; then
      printf '%s\n' "$base_sha"
      return
    fi
  fi
  if git -C "$ROOT" rev-parse --verify origin/main >/dev/null 2>&1; then
    printf '%s\n' "origin/main"
    return
  fi
  printf '%s\n' "main"
}

check_whitespace() {
  log_step "git diff --check (source files)"
  if [[ "${1:-}" == "--cached" ]]; then
    if git -C "$ROOT" diff --cached --quiet -- "${WHITESPACE_PATHSPECS[@]}"; then
      log_ok "no staged source changes to check"
      return 0
    fi
    git -C "$ROOT" diff --check --cached -- "${WHITESPACE_PATHSPECS[@]}"
  else
    if git -C "$ROOT" diff --quiet "$@" -- "${WHITESPACE_PATHSPECS[@]}"; then
      log_ok "no changed source files to check"
      return 0
    fi
    git -C "$ROOT" diff --check "$@" -- "${WHITESPACE_PATHSPECS[@]}"
  fi
  log_ok "no whitespace errors"
}

check_gofmt_files() {
  local mode="$1" # check | write
  shift
  local -a files=("$@")
  if [[ ${#files[@]} -gt 0 ]]; then
    local -a existing=()
    local f rel
    for f in "${files[@]}"; do
      if [[ -f "$f" ]]; then
        existing+=("$f")
        continue
      fi
      rel="${f#"$ROOT"/}"
      if [[ -f "$ROOT/$rel" ]]; then
        existing+=("$ROOT/$rel")
      fi
    done
    files=("${existing[@]}")
  fi
  [[ ${#files[@]} -gt 0 ]] || return 0

  local unformatted
  if [[ "$mode" == "write" ]]; then
    log_step "gofmt (auto-format staged Go files)"
    gofmt -w "${files[@]}"
    # Re-stage formatted files.
    git -C "$ROOT" add -- "${files[@]}"
    log_ok "gofmt applied"
    return 0
  fi

  log_step "gofmt (check)"
  unformatted="$(gofmt -l "${files[@]}")"
  if [[ -n "$unformatted" ]]; then
    log_fail "the following Go files are not gofmt-formatted:"
    printf '%s\n' "$unformatted" >&2
    log_fail "run: gofmt -w <files>  (or commit again after pre-commit auto-format)"
    return 1
  fi
  log_ok "gofmt"
}

# $2 is the module directory (cli, client): each Go module is linted from its own root.
run_golangci_if_available() {
  local from_rev="$1" module="${2:-.}"
  if ! command -v golangci-lint >/dev/null 2>&1; then
    log_step "golangci-lint not installed; skip (install: https://golangci-lint.run)"
    return 0
  fi
  log_step "golangci-lint run --new-from-rev=$from_rev ./... ($module)"
  (
    cd "$ROOT/$module"
    # Wait for another checkout's run (worktrees share the lock) instead of failing on it.
    golangci-lint run --allow-serial-runners --new-from-rev="$from_rev" ./...
  )
  log_ok "golangci-lint ($module)"
}

run_app_vet_test() {
  # Use the same application package set as CI, including callers of changed
  # packages. Testing only directly changed packages misses contract regressions.
  (
    cd "$ROOT"
    local package_list
    package_list="$(go list ./...)"
    local -a pkgs=()
    while IFS= read -r line; do
      [[ -z "$line" || "$line" == *"/docreader/"* ]] && continue
      pkgs+=("$line")
    done <<< "$package_list"
    if [[ ${#pkgs[@]} -eq 0 ]]; then
      log_fail "no application packages found"
      exit 1
    fi
    log_step "go vet (all app packages, like CI)"
    go vet "${pkgs[@]}"
    log_ok "go vet"
    run_go_test_packages "${pkgs[@]}"
  )
}

run_go_test_packages() {
  local -a pkgs=("$@")
  if [[ ${#pkgs[@]} -eq 0 ]]; then
    log_step "no Go packages; skip go test"
    return 0
  fi
  if [[ "${HOOK_SKIP_TEST:-}" == "1" ]]; then
    log_step "HOOK_SKIP_TEST=1; skip go test"
    return 0
  fi
  log_step "go test (${#pkgs[@]} app package(s), unchanged ones from the test cache)"
  (
    cd "$ROOT"
    # Match app.yml: a developer's custom log template must not alter assertions.
    # No -race: it makes a run several times slower, and app.yml runs every Go change with it.
    LOG_FORMAT="" go test "${pkgs[@]}"
  )
  log_ok "go test"
}

# npm writes node_modules/.package-lock.json on every install, so a lockfile newer than it means stale deps.
ensure_npm_deps() {
  local dir="$1"
  # A worktree may link node_modules to the main checkout; npm ci through the link would wipe that one.
  if [[ -L "$dir/node_modules" ]]; then
    log_step "$dir/node_modules is a symlink; not reinstalling (run npm ci where it points if it is stale)"
    return 0
  fi
  if [[ ! -f "$dir/node_modules/.package-lock.json" || "$dir/package-lock.json" -nt "$dir/node_modules/.package-lock.json" ]]; then
    log_step "npm ci ($dir)"
    npm --prefix "$dir" ci --no-audit --no-fund
  fi
}
