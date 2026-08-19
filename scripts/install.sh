#!/bin/sh
set -eu

usage() {
  echo "usage: install.sh --binary PATH [--prefix DIR] [--plan]" >&2
  exit 1
}

binary=
prefix=
plan=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --binary)
      [ "$#" -ge 2 ] || usage
      binary=$2
      shift 2
      ;;
    --prefix)
      [ "$#" -ge 2 ] || usage
      prefix=$2
      shift 2
      ;;
    --plan)
      plan=true
      shift
      ;;
    *) usage ;;
  esac
done

[ -n "$binary" ] || usage
[ -f "$binary" ] || { echo "install: binary is not a regular file: $binary" >&2; exit 2; }
case "$binary" in
  /*) ;;
  *) binary=$(cd "$(dirname "$binary")" && pwd -P)/$(basename "$binary") ;;
esac
if [ -z "$prefix" ]; then
  [ -n "${HOME:-}" ] || { echo "install: HOME is required when --prefix is omitted" >&2; exit 2; }
  prefix=$HOME/.local
fi
case "$prefix" in
  /*) ;;
  *) echo "install: --prefix must be absolute" >&2; exit 2 ;;
esac

version_json=$("$binary" version) || { echo "install: binary did not run on this host" >&2; exit 2; }
version=$(printf '%s\n' "$version_json" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p')
[ -n "$version" ] || { echo "install: binary version could not be read" >&2; exit 2; }
case "$version" in
  *[!ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._+-]*)
    echo "install: binary version contains unsafe path characters" >&2
    exit 2
    ;;
esac
if command -v shasum >/dev/null 2>&1; then
  digest=$(shasum -a 256 "$binary" | awk '{print $1}')
elif command -v sha256sum >/dev/null 2>&1; then
  digest=$(sha256sum "$binary" | awk '{print $1}')
else
  echo "install: neither shasum nor sha256sum is available" >&2
  exit 2
fi
[ ${#digest} -eq 64 ] || { echo "install: binary digest could not be read" >&2; exit 2; }

store=$prefix/lib/hostctl
bindir=$prefix/bin
link=$bindir/hostctl
old=$bindir/hostctl.old
sentinel=$store/.hostctl-install
digest_short=$(printf '%s\n' "$digest" | cut -c1-12)
target=$store/hostctl-$version-$digest_short

if [ -f "$sentinel" ] && [ "$(sed -n '1p' "$sentinel")" != "schema_version=1" ]; then
  echo "install: $sentinel is not a recognized hostctl install sentinel" >&2
  exit 2
fi

if [ -f "$sentinel" ] && [ -L "$link" ] && [ "$(readlink "$link")" = "$target" ] && [ -f "$target" ]; then
  echo "install: already installed $version at $target"
  exit 0
fi

if [ ! -f "$sentinel" ] && [ -d "$store" ] && [ -n "$(find "$store" -mindepth 1 -maxdepth 1 -print -quit 2>/dev/null)" ]; then
  echo "install: $store exists without the hostctl sentinel and is not empty; refusing to adopt it" >&2
  exit 2
fi

if [ "$plan" = true ]; then
  echo "install plan:"
  echo "  verify executable version $version and sha256 $digest"
  echo "  stage a new inode under $store"
  echo "  activate immutable binary $target"
  if [ -e "$link" ] || [ -L "$link" ]; then
    echo "  preserve current $link as $old"
  else
    echo "  no existing $link to preserve"
  fi
  echo "  atomically replace $link with a symlink to $target"
  echo "  write sentinel $sentinel"
  exit 0
fi

mkdir -p "$store" "$bindir"
stage=$(mktemp "$store/.hostctl-stage.XXXXXX")
old_stage=
link_stage=$link.new.$$
sentinel_stage=
cleanup() {
  rm -f "$stage" "$link_stage"
  [ -z "$old_stage" ] || rm -f "$old_stage"
  [ -z "$sentinel_stage" ] || rm -f "$sentinel_stage"
}
trap cleanup EXIT HUP INT TERM
cp "$binary" "$stage"
chmod 0755 "$stage"
if [ ! -f "$target" ]; then
  mv "$stage" "$target"
else
  rm -f "$stage"
fi

if [ -e "$link" ] || [ -L "$link" ]; then
  old_stage=$old.new.$$
  if [ -L "$link" ]; then
    ln -s "$(readlink "$link")" "$old_stage"
  elif [ -f "$link" ]; then
    cp "$link" "$old_stage"
    chmod 0755 "$old_stage"
  else
    echo "install: existing $link is neither a file nor a symlink" >&2
    exit 2
  fi
  mv -f "$old_stage" "$old"
  old_stage=
fi

ln -s "$target" "$link_stage"
mv -f "$link_stage" "$link"
link_stage=
sentinel_stage=$store/.hostctl-install.new.$$
{
  echo "schema_version=1"
  echo "version=$version"
  echo "sha256=$digest"
  echo "target=$target"
} > "$sentinel_stage"
chmod 0600 "$sentinel_stage"
mv -f "$sentinel_stage" "$sentinel"
sentinel_stage=
trap - EXIT HUP INT TERM
echo "install: installed $version at $target"
