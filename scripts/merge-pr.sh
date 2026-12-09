#!/usr/bin/env bash
# merge-pr.sh: the one sanctioned way to merge a pull request into main.
#
# GitHub Actions is off for this repository and branch protection is not
# available, so nothing server-side tests a merge. This script tests the exact
# merge that will land — the PR head merged into the current tip of main — by
# running `make ci` on it in a throwaway worktree, records the result as the
# commit status `hostctl/make-ci` on the PR head, and merges only on success,
# only if main has not moved, and only at the tested head commit.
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
#   1  gate failed: make ci failed, a status could not be posted, or the merge
#      call failed; nothing was merged. --main-status: no passing record.
#   2  refused before merging (usage, PR state, conflict, red main, main moved,
#      unreadable state, worktree setup). Nothing was merged.
#   3  merged, but main's resulting tree is not proven to be the tested tree;
#      run `make main-check` next.
#
# Settings: HOSTCTL_MERGE_WORKTREE_DIR is where the throwaway worktree and its
# log go (default $TMPDIR, else /tmp); set it on hosts whose git only allows
# linked worktrees under a managed root. HOSTCTL_MERGE_MAKE names the make
# binary and exists for tests only. No flag or variable selects a target other
# than `ci`.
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
make_bin="${HOSTCTL_MERGE_MAKE:-make}"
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
    say "make ci passed on main ${main_sha:0:7}; recorded $status_context success"
    exit 0
  fi
  post_status "$main_sha" failure \
    || die 1 "make ci FAILED on main ${main_sha:0:7}, and the failure status could not be posted (log: $log_file)"
  die 1 "make ci FAILED on main ${main_sha:0:7}; recorded $status_context failure; ordinary merges are blocked until a --fixes-main PR lands (log: $log_file)"
fi

[ -n "$pr" ] || usage
case "$pr" in
  ''|0*|*[!0-9]*) printf 'merge-pr: PR must be a positive number, got %s\n' "$pr" >&2; usage ;;
esac

# --- 1. Resolve the PR ------------------------------------------------------
pr_fields="$(gh pr view "$pr" --json number,state,isDraft,baseRefName,headRefOid,headRefName \
  --jq '[.number, .state, .isDraft, .baseRefName, .headRefOid, .headRefName] | @tsv')" \
  || die 2 "could not read PR #$pr"
IFS=$'\t' read -r pr_number pr_state pr_draft pr_base head_sha head_name <<<"$pr_fields" \
  || die 2 "could not parse PR #$pr"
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
# The local merge commit is never pushed; only its tree matters. Use the
# caller's identity when there is one so host git policy sees a real owner.
merge_git=(git -C "$merge_wt" -c commit.gpgsign=false)
if ! git -C "$merge_wt" var GIT_COMMITTER_IDENT >/dev/null 2>&1; then
  merge_git+=(-c user.name=hostctl-merge-pr -c user.email=hostctl-merge-pr@example.invalid)
fi
if ! "${merge_git[@]}" merge -q --no-ff --no-edit "$head_sha" >/dev/null 2>&1; then
  if [ -n "$(git -C "$merge_wt" diff --name-only --diff-filter=U)" ]; then
    die 2 "PR #$pr conflicts with main at ${base_sha:0:7}; merge main into the branch first"
  fi
  die 2 "could not merge PR #$pr into main at ${base_sha:0:7}"
fi
tested_tree="$(git -C "$merge_wt" rev-parse 'HEAD^{tree}')"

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

# --- 6. Merge only if main is still the tested base --------------------------
now_main="$(fetch_main)" || die 2 "could not re-fetch origin/main; not merging"
[ "$now_main" = "$base_sha" ] \
  || die 2 "main moved from ${base_sha:0:7} to ${now_main:0:7}; rerun"

if [ "$dry_run" -eq 1 ]; then
  say "dry-run: would run gh pr merge $pr --merge --match-head-commit $head_sha"
  exit 0
fi
gh pr merge "$pr" --merge --match-head-commit "$head_sha" || die 1 "gh pr merge failed for PR #$pr"

# --- 7. Record the result on main only if it is the tested tree --------------
merge_commit="$(gh pr view "$pr" --json mergeCommit --jq '.mergeCommit.oid')" \
  || die 3 "merged, but could not read PR #$pr's merge commit; main's tree is not verified; run make main-check next"
fetch_main >/dev/null || die 3 "merged, but could not re-fetch main; main's tree is not verified; run make main-check next"
merged_tree="$(git rev-parse --verify -q "${merge_commit}^{tree}")" \
  || die 3 "merged, but merge commit ${merge_commit:0:7} is not in the fetched history; main's tree is not verified; run make main-check next"
if [ "$merged_tree" != "$tested_tree" ]; then
  die 3 "merged, but main's tree is not the tested tree (merge commit ${merge_commit:0:7}); run make main-check next"
fi
post_status "$merge_commit" success \
  || die 3 "merged, but could not post the $status_context status on merge commit ${merge_commit:0:7}; run make main-check next"
say "merged PR #$pr as ${merge_commit:0:7}; recorded $status_context success on it"
