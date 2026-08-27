#!/bin/zsh
set -eu

[[ $# -eq 4 && -x "$1" && -d "$2" && -r "$3" && -x "$4" ]] || {
  print -u2 "usage: package-owner-reversal-window.zsh HOSTCTL CONFIG BREWFILE BREW"
  exit 2
}

hostctl="$1"
config="$2"
brewfile="$3"
brew="$4"

inventory_digest() {
  { "$brew" list --formula --versions; "$brew" list --cask --versions; } |
    LC_ALL=C /usr/bin/sort |
    /usr/bin/shasum -a 256 |
    /usr/bin/awk '{print "sha256:" $1}'
}

hostctl_verdict() {
  "$hostctl" packages doctor --config "$config" | /opt/homebrew/bin/jq -c '
    if .ok == true and .result.counts.total == 42 and
       .result.counts.present == 42 and .result.counts.current == 42 and
       .result.counts.outdated == 0
    then {owner:"hostctl", state:"healthy", total:42, current:42, outdated:0}
    else error("hostctl package projection is not healthy") end'
}

before_digest="$(inventory_digest)"
forward_before="$(hostctl_verdict)"
HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_ANALYTICS=1 \
  "$brew" bundle check --file="$brewfile" >/dev/null
reverse='{"owner":"homebrew-bundle","state":"satisfied"}'
forward_after="$(hostctl_verdict)"
after_digest="$(inventory_digest)"

/opt/homebrew/bin/jq -cn \
  --arg before_digest "$before_digest" \
  --arg after_digest "$after_digest" \
  --argjson forward_before "$forward_before" \
  --argjson reverse "$reverse" \
  --argjson forward_after "$forward_after" '
  {
    schema_version:"1.0",
    sequence:[$forward_before,$reverse,$forward_after],
    inventory_before:$before_digest,
    inventory_after:$after_digest,
    inventory_unchanged:($before_digest == $after_digest),
    mutated:false
  } |
  if .inventory_unchanged then . else error("package inventory changed during ownership reversal") end'
