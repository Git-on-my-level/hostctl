#!/bin/sh
set -eu

if [ "$#" -eq 1 ] && [ "$1" = "--tpm2-probe" ]; then
  set +e
  probe=$(systemd-creds has-tpm2 2>/dev/null)
  probe_exit=$?
  set -e
  case "$probe" in
    yes*) result=yes; available=true ;;
    partial*) result=partial; available=false ;;
    no*) result=no; available=false ;;
    *) result=indeterminate; available=false ;;
  esac
  printf '{"authority":"systemd-creds","probe":"has-tpm2","result":"%s","available":%s,"exit_code":%s}\n' \
    "$result" "$available" "$probe_exit"
  exit 0
fi

[ "$#" -eq 4 ] || {
  echo "usage: linux-secret-status.sh --tpm2-probe | FILE_NAME FILE_PATH SEALED_NAME SEALED_PATH" >&2
  exit 2
}

file_name=$1
file_path=$2
sealed_name=$3
sealed_path=$4

state() {
  path=$1
  if [ ! -e "$path" ] && [ ! -L "$path" ]; then
    printf absent
    return
  fi
  if [ -f "$path" ] && [ ! -L "$path" ]; then
    mode=$(stat -c '%a' "$path" 2>/dev/null || printf unknown)
    owner=$(stat -c '%u' "$path" 2>/dev/null || printf unknown)
    if [ "$mode" = 600 ] && [ "$owner" = "$(id -u)" ]; then
      printf present_unread
      return
    fi
  fi
  printf indeterminate
}

file_state=$(state "$file_path")
sealed_state=$(state "$sealed_path")
present=0
[ "$file_state" = present_unread ] && present=$((present + 1))
[ "$sealed_state" = present_unread ] && present=$((present + 1))

tpm2=false
if command -v systemd-creds >/dev/null 2>&1; then
  probe=$(systemd-creds has-tpm2 2>/dev/null || true)
  case "$probe" in
    yes*) tpm2=true ;;
  esac
fi

# Names are fixed recipe identifiers and paths are never emitted. No value is
# opened: the platform comparison is lstat/stat metadata plus the TPM2 probe.
printf '{"counts":{"total":2,"present":%s},"references":[{"name":"%s","state":"%s"},{"name":"%s","state":"%s"}],"hardware_sealed_available":%s}\n' \
  "$present" "$file_name" "$file_state" "$sealed_name" "$sealed_state" "$tpm2"
