#!/bin/zsh
set -eu

[[ $# -eq 3 && -d "$1" && -x "$2" && "$3" == /* ]] || {
  print -u2 "usage: incumbent-managed-files-mutation-status.zsh AUTHORITY_ROOT BASE_REPORTER TARGET"
  exit 2
}

root="${1:A}"
base_reporter="$2"
target="$3"
source="$root/home/tmux.conf"
digest="sha256:$(/usr/bin/shasum -a 256 "$source" | /usr/bin/awk '{print $1}')"
state=absent
if [[ -e "$target" || -L "$target" ]]; then
  if [[ ! -L "$target" ]]; then
    state=collision
  elif [[ "$(/usr/bin/readlink "$target")" == "$source" ]]; then
    state=current
  else
    state=wrong_link
  fi
fi

"$base_reporter" "$root" | /usr/bin/jq -c \
  --arg state "$state" --arg digest "$digest" '
    .references += [{name:"zz-mutation-rehearsal",state:$state,observed_digest:$digest}] |
    .counts.total += 1 |
    .counts[$state] += 1
  '
