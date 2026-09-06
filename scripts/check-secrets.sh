#!/bin/sh

# check-secrets scans repository text for credential material and prints only
# locations and rule names. It is deliberately self-contained so CI does not
# depend on a mutable third-party scanner or a network download.
set -eu

mode=worktree
case "${1:-}" in
  "") ;;
  --staged) mode=staged ;;
  --self-test) mode=self-test ;;
  *)
    echo "usage: scripts/check-secrets.sh [--staged|--self-test]" >&2
    exit 2
    ;;
esac

# Keep the signatures assembled so this scanner does not flag its own source.
bearer_prefix='Bear''er'
private_key_pattern='-----BEGIN[[:space:]][A-Z0-9 -]*PRIVATE KEY-----'
github_token_pattern='gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,}'
cloud_key_pattern='A(KIA|SIA)[0-9A-Z]{16}'
slack_token_pattern='xox[baprs]-[A-Za-z0-9-]{20,}'
jwt_pattern='eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}'
bearer_pattern="${bearer_prefix}[[:space:]]+[A-Za-z0-9._~+/=-]{20,}"
url_credential_pattern="https?://[^[:space:]\"']+:[^[:space:]\"']+@"
assignment_pattern="(api[-_]?key|api[-_]?token|access[-_]?token|refresh[-_]?token|client[-_]?secret|password)[[:space:]]*[:=][[:space:]]*[\"']?[A-Za-z0-9._~+/=-]{20,}"

self_test() {
  sample_bearer="${bearer_prefix} ABCDEFGHIJKLMNOPQRSTUVWX123456"
  sample_github="ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
  sample_cloud="AKIA1234567890ABCDEF"
  sample_slack="xoxb-1234567890-1234567890-abcdefghijklmnop"
  sample_jwt="eyJabcdefghijklmnop.eyJabcdefghijklmnop.eyJabcdefghijklmnop"
  sample_url="https://user:password12345678901234567890@example.invalid"
  sample_assignment="api_key: ABCDEFGHIJKLMNOPQRSTUVWX123456"

  printf '%s\n' "$sample_bearer" | grep -Eq "$bearer_pattern"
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

scan() {
  rule=$1
  pattern=$2
  if [ "$mode" = staged ]; then
    raw=$(git grep --cached --no-color -I -n -E "$pattern" -- . ':(exclude)scripts/check-secrets.sh' 2>/dev/null || true)
  else
    raw=$(git grep --no-color -I -n -E "$pattern" -- . ':(exclude)scripts/check-secrets.sh' 2>/dev/null || true)
  fi
  # This is the canonical non-secret AWS documentation fixture used by the
  # storage safety tests. Keep the exception exact and narrowly scoped.
  if [ "$rule" = cloud-access-key ]; then
    raw=$(printf '%s\n' "$raw" | grep -v 'AKIAIOSFODNN7EXAMPLE' || true)
  fi
  matches=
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
echo "check-secrets: scanning ${mode} tracked text (values suppressed)"
scan private-key "$private_key_pattern"
scan github-token "$github_token_pattern"
scan cloud-access-key "$cloud_key_pattern"
scan slack-token "$slack_token_pattern"
scan jwt "$jwt_pattern"
scan bearer-token "$bearer_pattern"
scan url-credential "$url_credential_pattern"
scan credential-assignment "$assignment_pattern"

if [ "$found" -ne 0 ]; then
  echo "check-secrets: potential credential material found; redact it or add a reviewed placeholder before committing" >&2
  exit 1
fi

echo "check-secrets: no credential patterns found"
