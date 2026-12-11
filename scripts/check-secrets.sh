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
#
# History cannot be edited the way a tree can, so --history alone reads
# scripts/history-exceptions.txt: one reviewed line per finding that is not a
# live credential, naming the rule, the path and the SHA-256 of the exact line.
# A different value at the same path, or the same line anywhere else, is still
# a finding. Commit and tag messages have no exceptions.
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
# A vendor key that needs no "Bearer" or "api_key:" beside it to be one. This
# repository's history holds three of them, captured from process listings.
vendor_key_pattern='omi_(mcp|dev)_[A-Za-z0-9]{24,}'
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
  sample_vendor="omi_""mcp_0123456789abcdef0123456789abcdef"

  printf '%s\n' "$sample_bearer" | grep -Eq "$bearer_pattern"
  printf '%s\n' "$sample_prefixed_bearer" | grep -Eq "$bearer_pattern"
  printf '%s\n' "$sample_github" | grep -Eq "$github_token_pattern"
  printf '%s\n' "$sample_cloud" | grep -Eq "$cloud_key_pattern"
  printf '%s\n' "$sample_slack" | grep -Eq "$slack_token_pattern"
  printf '%s\n' "$sample_jwt" | grep -Eq "$jwt_pattern"
  printf '%s\n' "$sample_url" | grep -Eq "$url_credential_pattern"
  printf '%s\n' "$sample_assignment" | grep -Eq "$assignment_pattern"
  printf '%s\n' "$sample_vendor" | grep -Eq "$vendor_key_pattern"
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

# line_digest prints the SHA-256 of standard input.
line_digest() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum
  else
    shasum -a 256
  fi | cut -c1-64
}

# The exceptions are "rule path digest", one per line. The # lines directly
# above an entry, or above the run of entries it belongs to, are its reason,
# and an entry with none is refused: an exception nobody justified is not a
# reviewed one. Anything else means the file cannot be trusted to say what it
# excepts, so the scan stops.
history_exceptions_file=scripts/history-exceptions.txt
history_exceptions=
if [ "$mode" = history ] && [ -f "$history_exceptions_file" ]; then
  malformed=$(awk '
    /^#/ { reason = 1; next }
    NF == 0 { reason = 0; next }
    !(NF == 3 && $3 ~ /^[0-9a-f]+$/ && length($3) == 64) { print FILENAME ":" NR " is not \"rule path sha256\""; next }
    !reason { print FILENAME ":" NR " has no reason: say in a # line above it why it is not a live credential" }' "$history_exceptions_file")
  if [ -n "$malformed" ]; then
    printf '%s\n' "$malformed" | sed 's/^/check-secrets: /' >&2
    exit 2
  fi
  history_exceptions=$(awk '!/^#/ && NF == 3 { print $1 " " $2 " " $3 }' "$history_exceptions_file")
fi
excepted=0

# history_grep prints one record per match over every listed commit:
# commit:path, line number and text, separated by the unit separator. git
# prints the path verbatim and ends it with a NUL, so a path may hold a colon
# without shifting the fields an exception is matched on.
field_separator=$(printf '\037')
history_grep() {
  xargs sh -c 'git grep -z --no-color -I -n -E -e "$0" "$@" -- .' "$1" \
    < "$history_commits" 2> "$scan_errors" | tr '\000' '\037' || true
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
    # One line per path and matching line: the same file usually carries a
    # value through many commits. Commits are listed newest first, so the last
    # one seen is the oldest that holds it. The digest is of the line with the
    # blanks around it removed, which is what an exception names. A path with a
    # blank in it cannot be written in the exceptions file, so it is reported
    # without a digest and can never be excepted.
    tab=$(printf '\t')
    lines=$(printf '%s\n' "$raw" | awk -v FS="$field_separator" '
      NF < 3 { unparsed = 1; next }
      {
        colon = index($1, ":")
        commit = substr($1, 1, colon - 1)
        path = substr($1, colon + 1)
        text = $3
        for (i = 4; i <= NF; i++) text = text FS $i
        gsub(/^[ \t]+|[ \t]+$/, "", text)
        key = path SUBSEP text
        if (!((key, commit) in seen)) { seen[key, commit] = 1; commits[key]++ }
        oldest[key] = substr(commit, 1, 12) ":" $2
        paths[key] = path
        texts[key] = text
      }
      END {
        if (unparsed) print "unparsed"
        for (key in commits) {
          if (paths[key] ~ /[ \t]/) {
            shown = paths[key]
            gsub(/\t/, " ", shown)
            printf "blank\t%d\t%s\t%s\n", commits[key], oldest[key], shown
          } else {
            printf "named\t%d\t%s\t%s\t%s\n", commits[key], oldest[key], paths[key], texts[key]
          }
        }
      }' | sort)
    while IFS="$tab" read -r kind count oldest path text; do
      case "$kind" in
        "") continue ;;
        unparsed)
          echo "check-secrets: the ${rule} history scan returned a record that could not be read, such as a path holding a line break" >&2
          exit 2
          ;;
        blank)
          found=1
          printf '%s [%s] in %s commit(s), oldest %s, in a path holding a blank, which no exception can name\n' "$path" "$rule" "$count" "$oldest"
          continue
          ;;
      esac
      digest=$(printf '%s\n' "$text" | line_digest)
      if printf '%s\n' "$history_exceptions" | grep -Fxq -e "${rule} ${path} ${digest}"; then
        excepted=$((excepted + 1))
        continue
      fi
      found=1
      printf '%s [%s] in %s commit(s), oldest %s, line sha256:%s\n' "$path" "$rule" "$count" "$oldest" "$digest"
    done <<EOF_LINES
$lines
EOF_LINES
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
scan vendor-key "$vendor_key_pattern"

if [ "$found" -ne 0 ] && [ "$mode" = history ]; then
  echo "check-secrets: potential credential material found in history; these commits must not be published as they are. Rotate any real credential. A line that is not a live credential (a revoked key, a test fixture, a scanner sample) may be recorded in ${history_exceptions_file} with its reason; otherwise start the public history from a commit without it" >&2
  exit 1
fi
if [ "$mode" = history ] && [ "$excepted" -ne 0 ]; then
  echo "check-secrets: ${excepted} finding(s) matched a reviewed exception in ${history_exceptions_file}"
fi
if [ "$found" -ne 0 ]; then
  echo "check-secrets: potential credential material found; redact it or add a reviewed placeholder before committing" >&2
  exit 1
fi

echo "check-secrets: no credential patterns found"
