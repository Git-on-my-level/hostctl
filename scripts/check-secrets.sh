#!/bin/sh

# check-secrets scans repository text for credential material and prints only
# locations and rule names. It is deliberately self-contained so CI does not
# depend on a mutable third-party scanner or a network download.
#
# The default and --staged modes read the current tree. --history reads every
# commit reachable from a revision (HEAD by default, or --all for every ref),
# which is what a push publishes: a credential removed from the tree is still
# in the commits before the removal. It reads each commit's tracked text and
# its message, and with --all the message of every annotated tag.
#
# No file is exempt, this one included, so every sample below is assembled
# from pieces that do not match a rule as written.
set -eu

usage() {
  echo "usage: scripts/check-secrets.sh [--staged|--self-test|--history [REV|--all]]" >&2
  exit 2
}

mode=worktree
history_rev=HEAD
case "${1:-}" in
  "") ;;
  --staged) mode=staged ;;
  --self-test) mode=self-test ;;
  --history)
    mode=history
    [ "$#" -le 2 ] || usage
    history_rev=${2:-HEAD}
    ;;
  *) usage ;;
esac
if [ "$mode" != history ] && [ "$#" -gt 1 ]; then
  usage
fi

# Keep the signatures assembled so this scanner does not flag its own source.
# It scans itself like any other file.
bearer_prefix='Bear''er'
private_key_pattern='-----BEGIN[[:space:]][A-Z0-9 -]*PRIVATE KEY-----'
github_token_pattern='gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}'
cloud_key_pattern='A(KIA|SIA)[0-9A-Z]{16}'
slack_token_pattern='xox[baprs]-[A-Za-z0-9-]{20,}'
jwt_pattern='eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}'
bearer_pattern="${bearer_prefix}[[:space:]]+[A-Za-z0-9._~+/=_-]{20,}"
url_credential_pattern="https?://[^[:space:]\"']+:[^[:space:]\"']+@"
assignment_pattern="(api[-_]?key|api[-_]?token|access[-_]?token|refresh[-_]?token|client[-_]?secret|password)[[:space:]]*[:=][[:space:]]*[\"']?[A-Za-z0-9._~+/=_-]{20,}"

self_test() {
  sample_bearer="${bearer_prefix} ABCDEFGHIJKLMNOPQRSTUVWX123456"
  # Vendor keys are often prefixed with underscores, such as vendor_kind_VALUE.
  sample_prefixed_bearer="${bearer_prefix} abc_def_ABCDEFGHIJKLMNOPQRSTUVWX"
  sample_github="gh""p_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
  sample_cloud="AK""IA1234567890ABCDEF"
  sample_slack="xo""xb-1234567890-1234567890-abcdefghijklmnop"
  sample_jwt="ey""Jabcdefghijklmnop.ey""Jabcdefghijklmnop.ey""Jabcdefghijklmnop"
  sample_url="https:""//user:password12345678901234567890@example.invalid"
  sample_assignment="api_""key: ABCDEFGHIJKLMNOPQRSTUVWX123456"

  printf '%s\n' "$sample_bearer" | grep -Eq "$bearer_pattern"
  printf '%s\n' "$sample_prefixed_bearer" | grep -Eq "$bearer_pattern"
  printf '%s\n' "$sample_github" | grep -Eq "$github_token_pattern"
  printf '%s\n' "$sample_cloud" | grep -Eq "$cloud_key_pattern"
  printf '%s\n' "$sample_slack" | grep -Eq "$slack_token_pattern"
  printf '%s\n' "$sample_jwt" | grep -Eq "$jwt_pattern"
  printf '%s\n' "$sample_url" | grep -Eq "$url_credential_pattern"
  printf '%s\n' "$sample_assignment" | grep -Eq "$assignment_pattern"
  if printf '%s\n' "${bearer_prefix} <REDACTED>" | grep -Eq "$bearer_pattern"; then
    echo "check-secrets self-test: redacted bearer value matched" >&2
    exit 1
  fi
}

if [ "$mode" = self-test ]; then
  self_test
  echo "check-secrets self-test: passed"
  exit 0
fi

self_test

# git grep exits 1 for no match and prints nothing on stderr. Anything it does
# print there means the scan did not run, and a scan that did not run must not
# pass: a pattern that starts with a dash was once read as an option, and the
# private-key rule silently matched nothing.
scan_errors=$(mktemp)
history_commits=$(mktemp)
trap 'rm -f "$scan_errors" "$history_commits"' EXIT
if [ "$mode" = history ]; then
  case "$history_rev" in
    --all) ;;
    -*) usage ;;
    *)
      git rev-parse --verify --quiet "${history_rev}^{commit}" >/dev/null || {
        echo "check-secrets: ${history_rev} is not a commit" >&2
        exit 2
      }
      ;;
  esac
  git rev-list "$history_rev" > "$history_commits"
  if [ ! -s "$history_commits" ]; then
    echo "check-secrets: no commits to scan" >&2
    exit 2
  fi
fi

# history_grep prints commit:path:line:text for one pattern over every listed
# commit.
history_grep() {
  xargs sh -c 'git grep --no-color -I -n -E -e "$0" "$@" -- .' "$1" \
    < "$history_commits" 2> "$scan_errors" || true
}

# message_grep prints the id of every listed commit whose message matches.
message_grep() {
  git log --format=%H -E --grep="$1" "$history_rev" 2>> "$scan_errors" || true
}

# tag_grep prints every annotated tag whose tag object matches. Tags are only
# part of what is published when every ref is.
tag_grep() {
  [ "$history_rev" = --all ] || return 0
  git for-each-ref --format='%(objecttype) %(refname)' refs/tags 2>> "$scan_errors" |
    while read -r type ref; do
      [ "$type" = tag ] || continue
      if git cat-file -p "$ref" 2>> "$scan_errors" | grep -Eq -e "$1"; then
        printf '%s\n' "$ref"
      fi
    done
}

# tree_grep prints path:line:text for one pattern over the index or the tree.
tree_grep() {
  git grep "$@" --no-color -I -n -E -e "$pattern" -- . 2> "$scan_errors" || true
}

scan() {
  rule=$1
  pattern=$2
  messages=
  tags=
  if [ "$mode" = staged ]; then
    raw=$(tree_grep --cached)
  elif [ "$mode" = history ]; then
    raw=$(history_grep "$pattern")
    messages=$(message_grep "$pattern")
    tags=$(tag_grep "$pattern")
  else
    raw=$(tree_grep)
  fi
  if [ -s "$scan_errors" ]; then
    echo "check-secrets: the ${rule} scan failed:" >&2
    cat "$scan_errors" >&2
    exit 2
  fi
  # This is the canonical non-secret AWS documentation fixture used by the
  # storage safety tests. Keep the exception exact and narrowly scoped.
  if [ "$rule" = cloud-access-key ]; then
    raw=$(printf '%s\n' "$raw" | grep -v 'AKIAIOSFODNN7EXAMPLE' || true)
  fi
  matches=
  if [ -n "$raw" ] && [ "$mode" = history ]; then
    # One line per path: the same file usually carries a value through many
    # commits. Commits are listed newest first, so the last one seen is the
    # oldest that holds it.
    matches=$(printf '%s\n' "$raw" | awk -F: -v rule="$rule" '
      { if (!(($2, $1) in seen)) { seen[$2, $1] = 1; commits[$2]++ } oldest[$2] = substr($1, 1, 12) ":" $3 }
      END { for (path in commits) printf "%s [%s] in %d commit(s), oldest %s\n", path, rule, commits[path], oldest[path] }' | sort)
    if [ -n "$matches" ]; then
      found=1
      printf '%s\n' "$matches"
    fi
  fi
  if [ -n "$messages" ]; then
    found=1
    printf '%s\n' "$messages" | while read -r commit; do
      printf 'commit message %s [%s]\n' "$(printf '%s' "$commit" | cut -c1-12)" "$rule"
    done
  fi
  if [ -n "$tags" ]; then
    found=1
    printf '%s\n' "$tags" | while read -r ref; do
      printf 'tag message %s [%s]\n' "$ref" "$rule"
    done
  fi
  if [ "$mode" = history ]; then
    return 0
  fi
  if [ -n "$raw" ]; then
    matches=$(printf '%s\n' "$raw" | awk -F: '{print $1 ":" $2}' | sort -u)
  fi
  if [ -n "$matches" ]; then
    found=1
    printf '%s\n' "$matches" | while IFS=: read -r path line; do
      printf '%s:%s [%s]\n' "$path" "$line" "$rule"
    done
  fi
}

found=0
if [ "$mode" = history ]; then
  echo "check-secrets: scanning tracked text in $(wc -l < "$history_commits" | tr -d ' ') commit(s) reachable from ${history_rev} (values suppressed)"
else
  echo "check-secrets: scanning ${mode} tracked text (values suppressed)"
fi
scan private-key "$private_key_pattern"
scan github-token "$github_token_pattern"
scan cloud-access-key "$cloud_key_pattern"
scan slack-token "$slack_token_pattern"
scan jwt "$jwt_pattern"
scan bearer-token "$bearer_pattern"
scan url-credential "$url_credential_pattern"
scan credential-assignment "$assignment_pattern"

if [ "$found" -ne 0 ] && [ "$mode" = history ]; then
  echo "check-secrets: potential credential material found in history; these commits must not be published. Start the public history from a commit without them, and rotate any real credential" >&2
  exit 1
fi
if [ "$found" -ne 0 ]; then
  echo "check-secrets: potential credential material found; redact it or add a reviewed placeholder before committing" >&2
  exit 1
fi

echo "check-secrets: no credential patterns found"
