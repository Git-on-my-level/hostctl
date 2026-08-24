#!/bin/zsh
set -eu
setopt extendedglob

[[ $# -eq 2 && -r "$1" && -x "$2" ]] || {
  print -u2 "usage: incumbent-package-status.zsh /absolute/path/to/Brewfile /absolute/path/to/brew"
  exit 2
}

brewfile="$1"
brew="$2"
typeset -A declared_kind installed
typeset declaration name rest line kind

while IFS= read -r line; do
  [[ -n "$line" ]] || continue
  if [[ "$line" == 'brew "'*'"' ]]; then
    declaration=brew
    kind=formula
  elif [[ "$line" == 'cask "'*'"' ]]; then
    declaration=cask
    kind=cask
  else
    print -u2 "Brewfile contains an unsupported declaration"
    exit 2
  fi
  name="${line#${declaration} \"}"
  name="${name%\"}"
  [[ "$name" == [A-Za-z0-9._+-]## && -z "${declared_kind[$name]-}" ]] || {
    print -u2 "Brewfile contains an unsafe or duplicate package name"
    exit 2
  }
  declared_kind[$name]="$kind"
done < "$brewfile"

(( ${#declared_kind} > 0 )) || {
  print -u2 "Brewfile contains no supported declarations"
  exit 2
}

while IFS=' ' read -r name rest; do
  [[ -n "$name" && -n "$rest" && "$name" == [A-Za-z0-9._+@-]## ]] || {
    print -u2 "Homebrew formula snapshot contains a malformed record"
    exit 2
  }
  installed[formula:${name}]=1
done < <("$brew" list --formula --versions)

while IFS=' ' read -r name rest; do
  [[ -n "$name" && -n "$rest" && "$name" == [A-Za-z0-9._+@-]## ]] || {
    print -u2 "Homebrew cask snapshot contains a malformed record"
    exit 2
  }
  installed[cask:${name}]=1
done < <("$brew" list --cask --versions)

typeset -a names
names=("${(@f)$(printf '%s\n' "${(@k)declared_kind}" | /usr/bin/sort)}")
typeset state
typeset -i index=0 present=0
print -n '{"references":['
for name in "${names[@]}"; do
  kind="${declared_kind[$name]}"
  state=absent
  if [[ -n "${installed[${kind}:${name}]-}" ]]; then
    state=present
    (( present += 1 ))
  fi
  (( index > 0 )) && print -n ','
  printf '{"name":"%s","authority_kind":"%s","state":"%s"}' "$name" "$kind" "$state"
  (( index += 1 ))
done
printf '],"counts":{"total":%d,"present":%d,"absent":%d}}\n' "$index" "$present" "$(( index - present ))"
