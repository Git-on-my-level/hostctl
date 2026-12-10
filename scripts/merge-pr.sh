#!/usr/bin/env bash
# merge-pr.sh: the one sanctioned way to merge a pull request into main.
#
# GitHub Actions is off for this repository and branch protection is not
# available, so nothing server-side tests a merge. This script builds the merge
# commit — the PR head merged into the current tip of main — in a throwaway
# worktree, runs `make ci` on that exact commit, records the result as the
# commit status `hostctl/make-ci` on the PR head, and on success lands the
# tested commit itself with a plain (never forced) `git push <sha>:main`. That
# push is a fast-forward only while main is still the tested base, so if main
# moved the remote rejects it and nothing is merged. GitHub marks the PR merged
# because its head is now contained in main.
#
# The landing push goes through this checkout's own git hooks: where the
# repository's pre-push hook is installed it re-runs its fast tier on the way
# out. That is accepted, never bypassed.
#
# Usage:
#   scripts/merge-pr.sh [--dry-run] [--fixes-main] <PR number>
#   scripts/merge-pr.sh --main-status
#   scripts/merge-pr.sh [--dry-run] --check-main
#
# --check-main runs `make ci` on the tip of origin/main itself and records the
# result there, so a red main is recorded red and blocks ordinary merges.
#
# Exit codes:
#   0  merged (or, with --dry-run, would merge; with --main-status, main is
#      green; with --check-main, make ci passed on main and was recorded)
#   1  gate failed: make ci failed, a status could not be posted, or the
#      landing push failed; nothing was merged. --main-status: no passing record.
#   2  refused before merging (usage, PR state, conflict, red main, main moved,
#      unreadable state, worktree setup). Nothing was merged.
#   3  the push succeeded, but origin/main is not the pushed commit, its
#      status could not be recorded (run `make main-check` next), or GitHub
#      still does not show the PR as merged after a bounded wait.
#
# Settings: HOSTCTL_MERGE_WORKTREE_DIR is where the throwaway worktree and its
# log go (default $TMPDIR, else /tmp); set it on hosts whose git only allows
# linked worktrees under a managed root. HOSTCTL_MERGE_REREAD_DEADLINE_SECONDS
# (default 4500) and HOSTCTL_MERGE_REREAD_PAUSE_SECONDS (default 60) bound how
# long a failed pre-landing re-read of the PR is retried: `gh pr view` spends
# the account's GraphQL budget, which other tools share and which refills
# hourly, so the default outlasts one refill rather than discarding a passing
# make ci. A deadline of 0 restores a single attempt. No flag or variable selects the make
# binary or a target other than `ci`; tests put a fake make first on PATH.
set -euo pipefail

status_context="hostctl/make-ci"
ci_target="ci"

die() { # die <exit code> <message>
  printf 'merge-pr: %s\n' "$2" >&2
  exit "$1"
}
say() { printf 'merge-pr: %s\n' "$*"; }
warn() { printf 'merge-pr: WARNING: %s\n' "$*" >&2; }

usage() {
  printf 'usage: scripts/merge-pr.sh [--dry-run] [--fixes-main] <PR number>\n       scripts/merge-pr.sh --main-status\n       scripts/merge-pr.sh [--dry-run] --check-main\n' >&2
  exit 2
}

dry_run=0
fixes_main=0
main_status_only=0
check_main=0
pr=""
for arg in "$@"; do
  case "$arg" in
    --dry-run) dry_run=1 ;;
    --fixes-main) fixes_main=1 ;;
    --main-status) main_status_only=1 ;;
    --check-main) check_main=1 ;;
    -h|--help) usage ;;
    -*) printf 'merge-pr: unknown flag %s\n' "$arg" >&2; usage ;;
    *)
      [ -z "$pr" ] || { printf 'merge-pr: more than one PR given\n' >&2; usage; }
      pr="$arg"
      ;;
  esac
done

repo_root="$(git rev-parse --show-toplevel)" || die 2 "not inside a git repository"
cd "$repo_root"

# main_make_ci_state <sha>: prints the recorded hostctl/make-ci state for a
# commit ("" when none). Returns non-zero when the status cannot be read.
main_make_ci_state() {
  gh api "repos/{owner}/{repo}/commits/$1/status" \
    --jq ".statuses[] | select(.context == \"$status_context\") | .state"
}

fetch_main() { # prints the fetched tip of origin/main
  git fetch -q --no-tags origin refs/heads/main >&2 || return 1
  git rev-parse --verify -q 'FETCH_HEAD^{commit}'
}

if [ "$main_status_only" -eq 1 ]; then
  [ -z "$pr" ] && [ "$dry_run" -eq 0 ] && [ "$fixes_main" -eq 0 ] && [ "$check_main" -eq 0 ] || usage
  main_sha="$(fetch_main)" || die 1 "could not fetch origin/main"
  state="$(main_make_ci_state "$main_sha")" || die 1 "could not read the $status_context status of main at ${main_sha:0:7}"
  state="$(printf '%s\n' "$state" | head -n 1)"
  if [ "$state" = success ]; then
    say "main at ${main_sha:0:7}: $status_context success"
    exit 0
  fi
  die 1 "main has no passing make-ci record at ${main_sha:0:7}${state:+ (recorded: $state)}"
fi

# Never let the caller's make invocation leak into `make ci`: `make merge-pr
# PR=1 GO=true` would otherwise pass every Go step through MAKEFLAGS.
unset MAKEFLAGS MFLAGS MAKEOVERRIDES MAKELEVEL GNUMAKEFLAGS GO CONTAINER GOFLAGS
make_bin="make"
description=""

post_status() { # post_status <sha> <state>; uses $description
  if [ "$dry_run" -eq 1 ]; then
    say "dry-run: would post $status_context=$2 on ${1:0:7}: $description"
    return 0
  fi
  gh api --method POST "repos/{owner}/{repo}/statuses/$1" \
    -f "state=$2" -f "context=$status_context" -f "description=$description" >/dev/null
}

work_parent=""
wt_prefix=""
merge_wt=""

# Remove exactly the worktree this run created: never an empty path, never a
# path outside the mktemp prefix. Failing to clean up beats deleting the wrong
# directory.
cleanup_merge_worktree() {
  [ -n "$merge_wt" ] && [ -n "$wt_prefix" ] || return 0
  case "$merge_wt" in
    "$wt_prefix"?*) ;;
    *) warn "not removing unexpected worktree path"; return 0 ;;
  esac
  if git -C "$repo_root" worktree list --porcelain | grep -qxF "worktree $merge_wt"; then
    git -C "$repo_root" worktree remove --force "$merge_wt" >/dev/null 2>&1 \
      || warn "could not remove the temporary worktree $merge_wt"
  fi
  if [ -d "$merge_wt" ] && ! git -C "$repo_root" worktree list --porcelain | grep -qxF "worktree $merge_wt"; then
    rm -rf -- "$merge_wt"
  fi
  return 0
}

# make_worktree <commit>: a throwaway detached worktree of <commit> in $merge_wt.
make_worktree() {
  work_parent="${HOSTCTL_MERGE_WORKTREE_DIR:-${TMPDIR:-/tmp}}"
  work_parent="$(cd "$work_parent" && pwd -P)" || die 2 "worktree directory is not usable"
  wt_prefix="$work_parent/hostctl-merge-pr."
  trap cleanup_merge_worktree EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  merge_wt="$(mktemp -d "${wt_prefix}XXXXXX")" || die 2 "could not create a temporary directory"
  git worktree add -q --detach "$merge_wt" "$1" || die 2 "could not create the temporary worktree"
}

# run_ci <log label> <what>: runs exactly `make ci` in $merge_wt, streaming to
# the terminal and a log file. Sets $log_file; returns make's status.
log_file=""
run_ci() {
  log_file="$(mktemp "$work_parent/hostctl-merge-pr-$1.XXXXXX")" || die 2 "could not create a log file"
  say "running '$make_bin $ci_target' on $2"
  say "log: $log_file"
  (cd "$merge_wt" && "$make_bin" "$ci_target") 2>&1 | tee "$log_file"
}

if [ "$check_main" -eq 1 ]; then
  [ -z "$pr" ] && [ "$fixes_main" -eq 0 ] || usage
  main_sha="$(fetch_main)" || die 2 "could not fetch origin/main"
  make_worktree "$main_sha"
  description="make ci on main ${main_sha:0:7}"
  if run_ci main "main ${main_sha:0:7}"; then
    post_status "$main_sha" success \
      || die 1 "make ci passed on main ${main_sha:0:7}, but the $status_context status could not be posted"
    if [ "$dry_run" -eq 1 ]; then
      say "make ci passed on main ${main_sha:0:7}; dry-run, nothing recorded"
    else
      say "make ci passed on main ${main_sha:0:7}; recorded $status_context success"
    fi
    exit 0
  fi
  post_status "$main_sha" failure \
    || die 1 "make ci FAILED on main ${main_sha:0:7}, and the failure status could not be posted (log: $log_file)"
  [ "$dry_run" -eq 1 ] && die 1 "make ci FAILED on main ${main_sha:0:7}; dry-run, nothing recorded (log: $log_file)"
  die 1 "make ci FAILED on main ${main_sha:0:7}; recorded $status_context failure; ordinary merges are blocked until a --fixes-main PR lands (log: $log_file)"
fi

[ -n "$pr" ] || usage
case "$pr" in
  ''|0*|*[!0-9]*) printf 'merge-pr: PR must be a positive number, got %s\n' "$pr" >&2; usage ;;
esac
# Validated now, not after make ci: a typo must not cost a whole CI run.
reread_deadline="${HOSTCTL_MERGE_REREAD_DEADLINE_SECONDS:-4500}"
reread_pause="${HOSTCTL_MERGE_REREAD_PAUSE_SECONDS:-60}"
for value in "$reread_deadline" "$reread_pause"; do
  case "$value" in
    ''|*[!0-9]*) die 2 "HOSTCTL_MERGE_REREAD_DEADLINE_SECONDS and HOSTCTL_MERGE_REREAD_PAUSE_SECONDS must be whole numbers of seconds" ;;
  esac
done

# --- 1. Resolve the PR ------------------------------------------------------
pr_fields="$(gh pr view "$pr" --json number,state,isDraft,baseRefName,headRefOid,headRefName,headRepositoryOwner \
  --jq '[.number, .state, .isDraft, .baseRefName, .headRefOid, .headRefName, .headRepositoryOwner.login] | @tsv')" \
  || die 2 "could not read PR #$pr"
IFS=$'\t' read -r pr_number pr_state pr_draft pr_base head_sha head_name head_owner <<<"$pr_fields" \
  || die 2 "could not parse PR #$pr"
pr_title="$(gh pr view "$pr" --json title --jq '.title')" || die 2 "could not read the title of PR #$pr"
[ -n "$head_name" ] && [ -n "$head_owner" ] || die 2 "PR #$pr has no head branch or owner"
[ "$pr_number" = "$pr" ] || die 2 "gh answered for PR #$pr_number, not #$pr"
[ "$pr_state" = OPEN ] || die 2 "PR #$pr is $pr_state, not OPEN"
[ "$pr_draft" = false ] || die 2 "PR #$pr is a draft"
[ "$pr_base" = main ] || die 2 "PR #$pr targets $pr_base, not main"
case "$head_sha" in
  *[!0-9a-f]*|'') die 2 "PR #$pr has an unexpected head sha" ;;
esac
[ "${#head_sha}" -eq 40 ] || die 2 "PR #$pr has an unexpected head sha"

# --- 2. Fetch main and the PR head -------------------------------------------
base_sha="$(fetch_main)" || die 2 "could not fetch origin/main"
git fetch -q --no-tags origin "refs/pull/$pr/head" || die 2 "could not fetch the head of PR #$pr"
fetched_head="$(git rev-parse --verify -q 'FETCH_HEAD^{commit}')" || die 2 "could not resolve the head of PR #$pr"
[ "$fetched_head" = "$head_sha" ] \
  || die 2 "PR #$pr head moved: GitHub says ${head_sha:0:7}, fetched ${fetched_head:0:7}; rerun"
say "PR #$pr ($head_name) head ${head_sha:0:7}; main ${base_sha:0:7}"

# --- 3. A red main is fixed before anything else merges ----------------------
main_state="$(main_make_ci_state "$base_sha")" \
  || die 2 "could not read the $status_context status of main at ${base_sha:0:7}"
main_state="$(printf '%s\n' "$main_state" | head -n 1)"
case "$main_state" in
  success) say "main at ${base_sha:0:7} has a passing $status_context record" ;;
  failure|error)
    if [ "$fixes_main" -eq 1 ]; then
      warn "main at ${base_sha:0:7} is recorded $main_state; proceeding because --fixes-main was given"
    else
      die 2 "main at ${base_sha:0:7} is recorded $main_state for $status_context; fix main first, or pass --fixes-main if this PR is that fix"
    fi
    ;;
  *) warn "main at ${base_sha:0:7} has no $status_context record${main_state:+ (state: $main_state)}; it predates the gate or was merged around it" ;;
esac

# --- 4. Merge in a throwaway worktree ----------------------------------------
make_worktree "$base_sha"
# This merge commit is the commit that lands on main, so it carries the
# caller's own identity and the conventional GitHub merge message.
git -C "$merge_wt" var GIT_COMMITTER_IDENT >/dev/null 2>&1 \
  || die 2 "git has no committer identity here; set user.name and user.email"
if ! git -C "$merge_wt" merge -q --no-ff \
  -m "Merge pull request #$pr from $head_owner/$head_name" -m "$pr_title" "$head_sha" >/dev/null 2>&1; then
  if [ -n "$(git -C "$merge_wt" diff --name-only --diff-filter=U)" ]; then
    die 2 "PR #$pr conflicts with main at ${base_sha:0:7}; merge main into the branch first"
  fi
  die 2 "could not merge PR #$pr into main at ${base_sha:0:7}"
fi
tested_sha="$(git -C "$merge_wt" rev-parse 'HEAD^{commit}')"

# --- 5. make ci on the merge -------------------------------------------------
ci_ok=0
if run_ci "$pr" "${head_sha:0:7} merged into main ${base_sha:0:7}"; then
  ci_ok=1
fi

description="make ci on ${head_sha:0:7} merged into main ${base_sha:0:7}"
if [ "$fixes_main" -eq 1 ]; then
  description="$description (fixes-main)"
fi

if [ "$ci_ok" -ne 1 ]; then
  post_status "$head_sha" failure || warn "could not post the failure status on ${head_sha:0:7}"
  die 1 "make ci FAILED on ${head_sha:0:7} merged into main ${base_sha:0:7}; not merging (log: $log_file)"
fi
say "make ci passed"
post_status "$head_sha" success \
  || die 1 "could not post the $status_context status on ${head_sha:0:7}; not merging"

# --- 6. Land the tested commit, only as a fast-forward of the tested base ---
now_main="$(fetch_main)" || die 2 "could not re-fetch origin/main; not merging"
[ "$now_main" = "$base_sha" ] \
  || die 2 "main moved from ${base_sha:0:7} to ${now_main:0:7}; rerun"

# The PR itself must still be the one that was tested: an open, non-draft PR
# whose head is the tested head. A head pushed during the run is untested.
# Only a failed read is retried, typically an exhausted GraphQL budget; an
# answer that reads is judged at once, and nothing lands without one.
reread_start=$SECONDS
reread_attempt=1
until recheck="$(gh pr view "$pr" --json state,isDraft,headRefOid \
  --jq '[.state, .isDraft, .headRefOid] | @tsv')"; do
  reread_waited=$((SECONDS - reread_start))
  [ "$reread_waited" -lt "$reread_deadline" ] || die 2 "could not re-read PR #$pr before landing; nothing merged"
  say "could not re-read PR #$pr before landing (attempt $reread_attempt, ${reread_waited}s of ${reread_deadline}s); make ci passed, retrying in ${reread_pause}s"
  sleep "$reread_pause"
  reread_attempt=$((reread_attempt + 1))
done
IFS=$'\t' read -r now_state now_draft now_head <<<"$recheck" || die 2 "could not parse PR #$pr before landing; nothing merged"
[ "$now_head" = "$head_sha" ] \
  || die 2 "PR #$pr head moved from ${head_sha:0:7} to ${now_head:0:7} during the run; rerun"
[ "$now_state" = OPEN ] || die 2 "PR #$pr became $now_state during the run; nothing merged"
[ "$now_draft" = false ] || die 2 "PR #$pr became a draft during the run; nothing merged"
# Main is checked again after the re-read, which may have waited for a long
# time: the fast-forward push would reject a moved main too, but this refuses
# it before anything is pushed and says why.
now_main="$(fetch_main)" || die 2 "could not re-fetch origin/main; not merging"
[ "$now_main" = "$base_sha" ] \
  || die 2 "main moved from ${base_sha:0:7} to ${now_main:0:7}; rerun"

if [ "$dry_run" -eq 1 ]; then
  say "dry-run: would push the tested merge ${tested_sha:0:7} to main (fast-forward of ${base_sha:0:7})"
  exit 0
fi
# A plain push: the remote accepts it only as a fast-forward of main, so a main
# that moved after the check above rejects it and nothing lands.
if ! git push -q origin "$tested_sha:refs/heads/main"; then
  now_main="$(fetch_main)" || die 1 "push of ${tested_sha:0:7} to main failed and main could not be re-fetched; nothing is known to have merged"
  if [ "$now_main" != "$tested_sha" ]; then
    if [ "$now_main" != "$base_sha" ]; then
      die 2 "main moved from ${base_sha:0:7} to ${now_main:0:7}; push rejected, nothing merged; rerun"
    fi
    die 1 "push of ${tested_sha:0:7} to main failed; nothing merged"
  fi
  warn "push reported failure, but main is the tested merge ${tested_sha:0:7}"
fi

# --- 7. Record the result on the landed commit ------------------------------
landed="$(fetch_main)" \
  || die 3 "pushed ${tested_sha:0:7}, but could not re-fetch main to confirm it; run make main-check next"
[ "$landed" = "$tested_sha" ] \
  || die 3 "pushed ${tested_sha:0:7}, but origin/main is ${landed:0:7}, not the pushed commit; run make main-check next"
post_status "$tested_sha" success \
  || die 3 "merged as ${tested_sha:0:7}, but could not post the $status_context status on it; run make main-check next"
say "merged PR #$pr as ${tested_sha:0:7}; recorded $status_context success on it"

merged_state=""
for attempt in 1 2 3 4 5 6; do
  merged_state="$(gh pr view "$pr" --json state --jq '.state' 2>/dev/null || true)"
  if [ "$merged_state" = MERGED ]; then break; fi
  if [ "$attempt" -lt 6 ]; then sleep 2; fi
done
if [ "$merged_state" != MERGED ]; then
  die 3 "the tested merge DID land on main as ${tested_sha:0:7}, but GitHub still shows PR #$pr as ${merged_state:-unknown} after ~10s; the PR needs a look"
fi
