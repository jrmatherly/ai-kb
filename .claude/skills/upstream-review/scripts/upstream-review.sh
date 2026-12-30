#!/usr/bin/env bash
# upstream-review.sh - list, classify and watermark upstream (Tencent/WeKnora) commits
# for this copied (not forked) repo.
#
# Our first commit is a copy of upstream's source tree at seedSha (identical except the files
# `--diverged` lists), with no shared git history. Two SHAs in .upstream-review/watermark.json
# bound the work:
#   seedSha          the upstream commit we copied from (fixed)
#   lastReviewedSha  the last upstream commit we assessed (advances per review)
# Neither is an ancestor of our HEAD, so ranges are always <sha>..<remote>/<branch> (weknora/main), never a merge-base.
#
# USAGE (from anywhere inside the repo)
#   upstream-review.sh                 fetch upstream, list un-reviewed commits (oldest first)
#   upstream-review.sh --stat          same, plus each touched file with a marker (below)
#   upstream-review.sh --urls          same, plus a github.com commit URL per commit
#   upstream-review.sh --show <sha>    one upstream commit's full diff
#   upstream-review.sh --diverged      files where our HEAD differs from seedSha (our footprint)
#   upstream-review.sh --advance <sha> set lastReviewedSha to the tip SHA printed by the listing you reviewed
#
# Markers in --stat compare our HEAD with the commit's own parent (the pre-image a cherry-pick merges from):
#   =   our file equals the pre-image        git cherry-pick -x <sha> applies cleanly for this file
#   <   equals the seed, not the pre-image   an earlier upstream commit touched it; pick older commits first
#   ~   differs from both                    we changed it; expect conflicts, hand-port or resolve the 3-way
#   x   we removed it                        skip unless we want the file back
#   +   new upstream file                    cherry-pick creates it
#   bin binary file                          inspect by hand
# Only --advance changes tracked files, and only to the watermark file.
set -euo pipefail

REPO_ROOT="$(git rev-parse --show-toplevel)"
STATE="$REPO_ROOT/.upstream-review/watermark.json"
ARCHIVED_GIT="$REPO_ROOT/private/archive/OLD-.git"

die() { echo "ERROR: $*" >&2; exit 1; }
[ -f "$STATE" ] || die "missing $STATE"

require() { [ -n "$2" ] || die "watermark.json: $1 is missing"; }
is_sha()  { [[ "$1" =~ ^[0-9a-f]{40}$ ]] || die "watermark.json: $2 is not a full SHA: $1"; }
is_name() { [[ "$1" =~ ^[A-Za-z0-9._][A-Za-z0-9._/-]*$ ]] || die "watermark.json: $2 is not a safe git name: $1"; }

IFS=$'\t' read -r URL REMOTE BRANCH SEED SEED_DATE WATERMARK WATERMARK_DATE < <(
  jq -r '[.upstreamUrl, .upstreamRemote, .upstreamBranch, .seedSha, .seedDate, .lastReviewedSha, .lastReviewedDate] | map(. // "") | @tsv' "$STATE")
require upstreamUrl "$URL"
require upstreamRemote "$REMOTE";     is_name "$REMOTE" upstreamRemote
require upstreamBranch "$BRANCH";     is_name "$BRANCH" upstreamBranch
require seedSha "$SEED";              is_sha "$SEED" seedSha
require lastReviewedSha "$WATERMARK"; is_sha "$WATERMARK" lastReviewedSha
[[ "$URL" =~ ^https://[A-Za-z0-9._/-]+$ ]] || die "watermark.json: upstreamUrl must be a plain https URL"
TIP="refs/remotes/$REMOTE/$BRANCH"
REFSPEC="+refs/heads/$BRANCH:$TIP"
GH_WEB="${URL%.git}/commit"

g() { git -C "$REPO_ROOT" "$@"; }

ensure_upstream() {
  local have
  if have="$(g remote get-url -- "$REMOTE" 2>/dev/null)"; then
    [ "$have" = "$URL" ] || die "remote '$REMOTE' points at $have, watermark.json says $URL"
  else
    echo "[upstream-review] adding remote $REMOTE -> $URL" >&2
    g remote add --no-tags -- "$REMOTE" "$URL"
  fi
  # First run: seed the remote-tracking ref from the archived upstream .git so the network
  # fetch is incremental instead of the whole history.
  if ! g rev-parse -q --verify "$TIP" >/dev/null && [ -d "$ARCHIVED_GIT" ]; then
    echo "[upstream-review] bootstrapping $TIP from $ARCHIVED_GIT" >&2
    g fetch -q --no-tags -- "$ARCHIVED_GIT" "$REFSPEC"
  fi
  echo "[upstream-review] fetching $REMOTE/$BRANCH" >&2
  if ! g fetch -q --no-tags -- "$REMOTE" "$REFSPEC"; then
    g rev-parse -q --verify "$TIP" >/dev/null || die "fetch failed and no cached $TIP"
    echo "[upstream-review] fetch failed; using cached $TIP" >&2
  fi
  g merge-base --is-ancestor "$WATERMARK" "$TIP" || die "lastReviewedSha is not an ancestor of $REMOTE/$BRANCH (history rewritten?)"
}

# Print one line per file the commit touches: marker, +adds, -dels, path. Three git calls per commit:
# diff-tree --raw gives the pre-image blob, --numstat the counts, cat-file --batch-check our HEAD and seed blobs.
stat_commit() {
  local commit="$1" meta path pre head seed add del i j n=0
  local paths pres heads seeds adds dels; paths=(); pres=(); heads=(); seeds=(); adds=(); dels=()
  while IFS= read -r -d '' meta && IFS= read -r -d '' path; do
    read -r _ _ pre _ <<<"$meta"
    paths[n]="$path"; pres[n]="$pre"; n=$((n+1))
  done < <(g diff-tree --no-commit-id --no-renames -r -z --raw "$commit")
  [ "$n" -gt 0 ] || return 0
  i=0
  while IFS=$'\t' read -r -d '' add del path; do adds[i]="$add"; dels[i]="$del"; i=$((i+1)); done < <(g diff-tree --no-commit-id --no-renames -r -z --numstat "$commit")
  i=0
  while read -r head _ && read -r seed _; do heads[i]="$head"; seeds[i]="$seed"; i=$((i+1)); done < <(
    for ((j=0; j<n; j++)); do printf 'HEAD:%s\n%s:%s\n' "${paths[j]}" "$SEED" "${paths[j]}"; done |
    g cat-file --batch-check='%(objectname) %(objecttype)' | sed 's/^.* missing$/- missing/')
  for ((i=0; i<n; i++)); do
    pre="${pres[i]}"; head="${heads[i]}"; seed="${seeds[i]}"
    if [ "${adds[i]}" = "-" ]; then m=bin
    elif [[ "$pre" =~ ^0+$ ]]; then
      if [ "$head" = "-" ]; then m="+"; elif [ "$head" = "$seed" ]; then m="<"; else m="~"; fi
    elif [ "$head" = "-" ]; then m=x
    elif [ "$head" = "$pre" ]; then m="="
    elif [ "$head" = "$seed" ]; then m="<"
    else m="~"; fi
    [ "$m" = bin ] && printf '      %-3s %5s %5s  %s\n' bin "" "" "${paths[i]}" || printf '      %-3s %5s %5s  %s\n' "$m" "+${adds[i]}" "-${dels[i]}" "${paths[i]}"
  done
}

cmd="${1:-list}"
case "$cmd" in
  --show)
    [ $# -ge 2 ] || die "--show needs a <sha>"
    ensure_upstream
    sha="$(g rev-parse -q --verify "$2^{commit}")" || die "not a commit: $2"
    g show "$sha"; exit 0 ;;
  --diverged)
    g rev-parse -q --verify "$SEED^{commit}" >/dev/null || ensure_upstream
    echo "Files where our HEAD differs from seed $(g rev-parse --short "$SEED"):"
    g diff --stat=120 "$SEED" HEAD; exit 0 ;;
  --advance)
    [ $# -ge 2 ] || die "--advance needs the tip <sha> you reviewed (printed by the listing)"
    ensure_upstream
    NEWSHA="$(g rev-parse -q --verify "$2^{commit}")" || die "not a commit: $2"
    g merge-base --is-ancestor "$NEWSHA" "$TIP" || die "$2 is not on $REMOTE/$BRANCH"
    NEWSHORT="$(g rev-parse --short "$NEWSHA")"
    NEWDATE="$(g log -1 --date=short --pretty=%ad "$NEWSHA")"
    NOW="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    tmp="$(mktemp)"
    jq --arg s "$NEWSHA" --arg ss "$NEWSHORT" --arg d "$NEWDATE" --arg n "$NOW" \
      '.lastReviewedSha=$s | .lastReviewedShaShort=$ss | .lastReviewedDate=$d | .lastAdvancedAt=$n' \
      "$STATE" > "$tmp" && cat "$tmp" > "$STATE" && rm -f "$tmp"
    echo "[upstream-review] watermark -> $NEWSHORT ($NEWDATE). Commit .upstream-review/ to share it." >&2
    exit 0 ;;
  -h|--help) sed -n '2,27p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
  list|--stat|--urls) ;;
  *) die "unknown option '$cmd' (see header)" ;;
esac

ensure_upstream
RANGE="$WATERMARK..$TIP"
COUNT="$(g rev-list --count "$RANGE")"
TIPSHA="$(g rev-parse "$TIP")"
echo "Upstream review: $REMOTE/$BRANCH"
echo "  seed (copied from):  $(g rev-parse --short "$SEED") $SEED_DATE"
echo "  last reviewed:       $(g rev-parse --short "$WATERMARK") $WATERMARK_DATE"
echo "  upstream tip:        $TIPSHA"
echo "  commits to review:   $COUNT"
[ "$COUNT" -eq 0 ] && { echo "Up to date."; exit 0; }

g log --reverse --date=short --pretty='%H%x09%h%x09%ad%x09%p%x09%s' "$RANGE" |
while IFS=$'\t' read -r full short date parents subj; do
  tag=""; case "$parents" in *" "*) tag="  [merge]";; esac
  echo
  echo "* $short  $date  $subj$tag"
  [ "$cmd" = "--urls" ] && echo "    $GH_WEB/$full"
  if [ "$cmd" = "--stat" ] && [ -z "$tag" ]; then
    stat_commit "$full"
  fi
done

echo
echo "Next: classify each commit (see SKILL.md), write .upstream-review/reviews/$(date +%Y-%m-%d)-review.md"
echo "with 'Window: $(g rev-parse --short "$WATERMARK")..$TIPSHA', then: $0 --advance $TIPSHA"
