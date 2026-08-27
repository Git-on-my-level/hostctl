#!/bin/zsh
set -euo pipefail

repo="${0:A:h:h:h}"
root="$(mktemp -d "${TMPDIR:-/tmp}/hostctl-service-owner-test.XXXXXX")"
[[ "$root" == "${TMPDIR:-/tmp}/hostctl-service-owner-test."* ]] || exit 1
trap 'rm -rf -- "$root"' EXIT

state="${root}/loaded"
calls="${root}/calls"
config="${root}/config"
mkdir -p "$config"
: >"$state"
: >"$calls"

plist="${root}/com.dazheng.mac-health.plist"
/usr/bin/plutil -create xml1 "$plist"
/usr/bin/plutil -insert Label -string com.dazheng.mac-health "$plist"

fake_launchctl="${root}/launchctl"
cat >"$fake_launchctl" <<'ZSH'
#!/bin/zsh
set -euo pipefail
print -r -- "$*" >>"$SERVICE_TEST_CALLS"
case "$1" in
  print) [[ -f "$SERVICE_TEST_STATE" ]] ;;
  bootout) rm -f -- "$SERVICE_TEST_STATE" ;;
  bootstrap) : >"$SERVICE_TEST_STATE" ;;
  *) exit 2 ;;
esac
ZSH
chmod +x "$fake_launchctl"

fake_hostctl="${root}/hostctl"
cat >"$fake_hostctl" <<'ZSH'
#!/bin/zsh
set -euo pipefail
if [[ -n "${SERVICE_TEST_FAIL_AFTER:-}" ]]; then
  count=0
  [[ -f "$SERVICE_TEST_COUNT" ]] && count="$(<"$SERVICE_TEST_COUNT")"
  (( count += 1 ))
  print -rn -- "$count" >"$SERVICE_TEST_COUNT"
  (( count <= SERVICE_TEST_FAIL_AFTER )) || exit 1
fi
cat <<'JSON'
{"ok":true,"result":{"state":"healthy","counts":{"total":5,"satisfied":5},"references":[{"name":"a","authority_name":"a","authority_kind":"agent","expect":"loaded","state":"loaded","activity":"waiting","satisfied":true},{"name":"b","authority_name":"b","authority_kind":"agent","expect":"running","state":"loaded","activity":"running","satisfied":true},{"name":"c","authority_name":"c","authority_kind":"agent","expect":"loaded","state":"loaded","activity":"waiting","satisfied":true},{"name":"d","authority_name":"d","authority_kind":"agent","expect":"loaded","state":"loaded","activity":"waiting","satisfied":true},{"name":"e","authority_name":"e","authority_kind":"agent","expect":"running","state":"loaded","activity":"running","satisfied":true}]}}
JSON
ZSH
chmod +x "$fake_hostctl"

export SERVICE_TEST_CALLS="$calls"
export SERVICE_TEST_STATE="$state"
output="$("${repo}/scripts/comparison/service-owner-reversal-window.zsh" \
  "$fake_hostctl" "$config" "$plist" com.dazheng.mac-health "$fake_launchctl")"

print -rn -- "$output" | /opt/homebrew/bin/jq -e '
  .native_projection_unchanged == true and
  .reversal_exercised == true and
  .incumbent_final_state == "parked"' >/dev/null
[[ ! -e "$state" ]] || { print -u2 "fixture did not finish parked"; exit 1; }
[[ "$(<"$calls")" == *"bootout gui/${UID} ${plist}"* ]] || exit 1
[[ "$(<"$calls")" == *"bootstrap gui/${UID} ${plist}"* ]] || exit 1

: >"$state"
: >"$calls"
export SERVICE_TEST_COUNT="${root}/count"
export SERVICE_TEST_FAIL_AFTER=1
if "${repo}/scripts/comparison/service-owner-reversal-window.zsh" \
  "$fake_hostctl" "$config" "$plist" com.dazheng.mac-health "$fake_launchctl" >/dev/null 2>&1; then
  print -u2 "fixture accepted a failed post-park projection"
  exit 1
fi
[[ -e "$state" ]] || { print -u2 "failure path did not restore the incumbent"; exit 1; }
[[ "$(<"$calls")" == *"bootstrap gui/${UID} ${plist}"* ]] || exit 1

print "Service ownership reversal focused test passed."
