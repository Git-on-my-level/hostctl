#!/bin/sh
set -eu

[ "$#" -eq 2 ] && [ -d "$1" ] && [ -d "$2" ] || {
  echo "usage: fixture-managed-files-status.sh /authority /targets" >&2
  exit 2
}

authority=$1
targets=$2
index=0
current=0
absent=0
wrong_link=0
collision=0
source_missing=0
printf '{"references":['
for name in alpha beta gamma; do
  source="$authority/docs/$name"
  target="$targets/$name"
  digest=null
  state=source_missing
  if [ -f "$source" ] && [ ! -L "$source" ]; then
    digest="sha256:$(/usr/bin/sha256sum "$source" | /usr/bin/awk '{print $1}')"
    if [ ! -e "$target" ] && [ ! -L "$target" ]; then
      state=absent
    elif [ ! -L "$target" ]; then
      state=collision
    elif [ "$(/usr/bin/readlink "$target")" = "$source" ]; then
      state=current
    else
      state=wrong_link
    fi
  fi
  case "$state" in
    current) current=$((current + 1)) ;;
    absent) absent=$((absent + 1)) ;;
    wrong_link) wrong_link=$((wrong_link + 1)) ;;
    collision) collision=$((collision + 1)) ;;
    source_missing) source_missing=$((source_missing + 1)) ;;
  esac
  [ "$index" -eq 0 ] || printf ','
  if [ "$digest" = null ]; then
    printf '{"name":"%s","state":"%s","observed_digest":null}' "$name" "$state"
  else
    printf '{"name":"%s","state":"%s","observed_digest":"%s"}' "$name" "$state" "$digest"
  fi
  index=$((index + 1))
done
printf '],"counts":{"total":%d,"current":%d,"absent":%d,"wrong_link":%d,"collision":%d,"source_missing":%d}}\n' "$index" "$current" "$absent" "$wrong_link" "$collision" "$source_missing"
