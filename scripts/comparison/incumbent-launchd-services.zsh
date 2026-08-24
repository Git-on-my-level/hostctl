#!/bin/zsh
set -euo pipefail

config="${1:-}"
if [[ -z "$config" || "$config" != /* || ! -f "$config" ]]; then
  print -u2 "usage: incumbent-launchd-services.zsh /absolute/path/to/services.json"
  exit 2
fi

uid="$(id -u)"

observe() {
  /usr/bin/jq -r '.references | to_entries | sort_by(.key)[] | [.key, .value.authority.name, .value.authority.kind, .value.expect] | @tsv' "$config" |
  while IFS=$'\t' read -r name label kind expect; do
    output=""
    command_rc=0
    output="$(/bin/launchctl print "gui/${uid}/${label}" 2>/dev/null)" || command_rc=$?
    state="absent"
    activity="not_loaded"
    if (( command_rc == 0 )); then
      state="loaded"
      native_state="$(print -r -- "$output" | /usr/bin/awk -F' = ' '/^[[:space:]]*state = / {print $2; exit}')"
      case "$native_state" in
        running) activity="running" ;;
        "not running") activity="waiting" ;;
        *) print -u2 "launchctl returned an unknown state for ${label}"; exit 1 ;;
      esac
	  if [[ "$activity" == waiting ]]; then
	    last_exit="$(print -r -- "$output" | /usr/bin/awk -F' = ' '/^[[:space:]]*last exit code = -?[0-9]+$/ {print $2; exit}')"
	    if [[ -n "$last_exit" && "$last_exit" != 0 ]]; then
	      activity="failed"
	    fi
	  fi
    elif (( command_rc != 113 )); then
      print -u2 "launchctl could not determine ${label}"
      exit 1
    fi
    satisfied=false
    if [[ "$state" == loaded && ( ( "$expect" == loaded && ( "$activity" == running || "$activity" == waiting ) ) || ( "$expect" == running && "$activity" == running ) ) ]]; then
      satisfied=true
    fi
    /usr/bin/jq -nc --arg name "$name" --arg authority_name "$label" --arg authority_kind "$kind" --arg expect "$expect" --arg state "$state" --arg activity "$activity" --argjson satisfied "$satisfied" \
      '{name:$name,authority_name:$authority_name,authority_kind:$authority_kind,expect:$expect,state:$state,activity:$activity,satisfied:$satisfied}'
  done
}

observe | /usr/bin/jq -s '{references:.,counts:{total:length,loaded:map(select(.state=="loaded"))|length,absent:map(select(.state=="absent"))|length,running:map(select(.activity=="running"))|length,waiting:map(select(.activity=="waiting"))|length,satisfied:map(select(.satisfied))|length,unsatisfied:map(select(.satisfied|not))|length}}'
