#!/bin/zsh
set -eu
setopt extendedglob

[[ $# -eq 1 && -x "$1" ]] || {
  print -u2 "usage: incumbent-secret-status.zsh /absolute/path/to/incumbent"
  exit 2
}

incumbent="$1"
typeset output
output="$("$incumbent" secret list)"

typeset -a names states
typeset name service state rest
while IFS=' ' read -r name service state rest; do
  [[ -n "$name" ]] || continue
  [[ "$name" == [A-Za-z0-9._-]## && "$service" == [A-Za-z0-9._-]## ]] || {
    print -u2 "incumbent secret list emitted an unsafe name or service token"
    exit 2
  }
  case "$state" in
    configured) states+=(present_unread) ;;
    missing) states+=(absent) ;;
    *)
      print -u2 "incumbent secret list emitted an unknown state"
      exit 2
      ;;
  esac
  names+=("$name")
done <<< "$output"

(( ${#names[@]} > 0 )) || {
  print -u2 "incumbent secret list emitted no references"
  exit 2
}

typeset present=0
typeset index
print -n '{"references":['
for (( index = 1; index <= ${#names[@]}; index++ )); do
  (( index > 1 )) && print -n ','
  [[ "${states[index]}" == present_unread ]] && (( present += 1 ))
  printf '{"name":"%s","state":"%s"}' "${names[index]}" "${states[index]}"
done
printf '],"counts":{"total":%d,"present":%d}}\n' "${#names[@]}" "$present"
