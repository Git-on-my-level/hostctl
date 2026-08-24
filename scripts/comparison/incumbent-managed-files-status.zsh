#!/bin/zsh
set -eu
setopt extendedglob

[[ $# -eq 1 && -d "$1" ]] || {
  print -u2 "usage: incumbent-managed-files-status.zsh /absolute/path/to/incumbent-document-root"
  exit 2
}

root="${1:A}"
typeset -a records
records=(
  'interactive-shell|home/zshrc|/Users/dazheng/.zshrc'
  'login-profile|home/zprofile|/Users/dazheng/.zprofile'
  'myspace-agent-policy|home/myspace-AGENTS.md|/Users/dazheng/myspace/AGENTS.md'
  'prompt|home/starship.toml|/Users/dazheng/.config/starship.toml'
  'runtime-config|home/mise.toml|/Users/dazheng/.config/mise/config.toml'
  'runtime-lock|home/mise.lock|/Users/dazheng/.config/mise/mise.lock'
  'shell-environment|home/zshenv|/Users/dazheng/.zshenv'
  'terminal-multiplexer|home/tmux.conf|/Users/dazheng/.tmux.conf'
  'terminal-profile|home/iterm2-hermes.json|/Users/dazheng/Library/Application Support/iTerm2/DynamicProfiles/hermes.json'
  'version-control-wrapper|home/bin/git|/Users/dazheng/.local/bin/git'
  'workspace-agent-policy|home/workspace-AGENTS.md|/Users/dazheng/workspace/AGENTS.md'
)

typeset record name relative target source digest state link
typeset -i index=0 current=0 absent=0 wrong_link=0 collision=0 source_missing=0
print -n '{"references":['
for record in "${records[@]}"; do
  name="${record%%|*}"
  relative="${${record#*|}%%|*}"
  target="${record##*|}"
  source="${root}/${relative}"
  digest=null
  state=source_missing
  if [[ -f "$source" && ! -L "$source" ]]; then
    digest="sha256:$(/usr/bin/shasum -a 256 "$source" | /usr/bin/awk '{print $1}')"
    if [[ ! -e "$target" && ! -L "$target" ]]; then
      state=absent
    elif [[ ! -L "$target" ]]; then
      state=collision
    else
      link="$(/usr/bin/readlink "$target")"
      if [[ "$link" == "$source" ]]; then
        state=current
      else
        state=wrong_link
      fi
    fi
  fi
  case "$state" in
    current) (( current += 1 )) ;;
    absent) (( absent += 1 )) ;;
    wrong_link) (( wrong_link += 1 )) ;;
    collision) (( collision += 1 )) ;;
    source_missing) (( source_missing += 1 )) ;;
  esac
  (( index > 0 )) && print -n ','
  if [[ "$digest" == null ]]; then
    printf '{"name":"%s","state":"%s","observed_digest":null}' "$name" "$state"
  else
    printf '{"name":"%s","state":"%s","observed_digest":"%s"}' "$name" "$state" "$digest"
  fi
  (( index += 1 ))
done
printf '],"counts":{"total":%d,"current":%d,"absent":%d,"wrong_link":%d,"collision":%d,"source_missing":%d}}\n' "$index" "$current" "$absent" "$wrong_link" "$collision" "$source_missing"
