#!/bin/zsh
set -euo pipefail

if (( $# != 5 )); then
  print -u2 "usage: service-owner-reversal-window.zsh HOSTCTL CONFIG PLIST LABEL LAUNCHCTL"
  exit 2
fi

hostctl="$1"
config="$2"
plist="$3"
label="$4"
launchctl_bin="$5"
jq_bin="/opt/homebrew/bin/jq"
domain="gui/${UID}"
target="${domain}/${label}"
initial_loaded=false
final_parked=false

[[ -x "$hostctl" && -d "$config" && -f "$plist" && -x "$launchctl_bin" && -x "$jq_bin" ]] || {
  print -u2 "service ownership fixture input unavailable"
  exit 2
}
[[ "$label" == "com.dazheng.mac-health" ]] || {
  print -u2 "service ownership fixture refuses an unexpected incumbent"
  exit 2
}
plist_label="$(/usr/bin/plutil -extract Label raw -o - "$plist")"
[[ "$plist_label" == "$label" ]] || {
  print -u2 "incumbent plist label mismatch"
  exit 2
}

is_loaded() {
  "$launchctl_bin" print "$target" >/dev/null 2>&1
}

snapshot() {
  local output
  output="$("$hostctl" services doctor --config "$config")" || return 1
  print -rn -- "$output" | "$jq_bin" -ce '
    select(.ok == true and .result.state == "healthy") |
    select(.result.counts.total == 5 and .result.counts.satisfied == 5) |
    {
      counts: {total: .result.counts.total, satisfied: .result.counts.satisfied},
      references: [.result.references[] | {
        name, authority_name, authority_kind, expect, state, activity, satisfied
      }]
    }'
}

restore_on_failure() {
  local exit_code=$?
  trap - EXIT
  if (( exit_code != 0 )) && [[ "$initial_loaded" == true ]] && ! is_loaded; then
    "$launchctl_bin" bootstrap "$domain" "$plist" >/dev/null 2>&1 || true
  fi
  exit "$exit_code"
}
trap restore_on_failure EXIT

is_loaded || {
  print -u2 "incumbent must be loaded before the reversal window"
  exit 1
}
initial_loaded=true
baseline="$(snapshot)" || {
  print -u2 "baseline native service projection is not healthy"
  exit 1
}

"$launchctl_bin" bootout "$domain" "$plist" >/dev/null
! is_loaded || {
  print -u2 "incumbent remained loaded after forward park"
  exit 1
}
parked="$(snapshot)" || exit 1
[[ "$parked" == "$baseline" ]] || {
  print -u2 "native service projection changed during forward park"
  exit 1
}

"$launchctl_bin" bootstrap "$domain" "$plist" >/dev/null
is_loaded || {
  print -u2 "incumbent reversal did not restore the exact unit"
  exit 1
}
restored="$(snapshot)" || exit 1
[[ "$restored" == "$baseline" ]] || {
  print -u2 "native service projection changed during reversal"
  exit 1
}

"$launchctl_bin" bootout "$domain" "$plist" >/dev/null
! is_loaded || {
  print -u2 "incumbent remained loaded after final park"
  exit 1
}
final="$(snapshot)" || exit 1
[[ "$final" == "$baseline" ]] || {
  print -u2 "native service projection changed after final park"
  exit 1
}
final_parked=true

"$jq_bin" -cn \
  --arg incumbent "$label" \
  '{
    schema_version: "1.0",
    incumbent: $incumbent,
    owner_sequence: ["hostctl_observation", "incumbent_reversal", "hostctl_observation"],
    native_reference_count: 5,
    native_projection_unchanged: true,
    reversal_exercised: true,
    incumbent_final_state: "parked",
    incumbent_artifact_retained: true
  }'
