#!/bin/sh
set -eu

usage() {
  echo "usage: install.sh --binary PATH [--prefix DIR] [--runtime-dir DIR] [--plan | --check]" >&2
  exit 1
}

binary=
prefix=
runtime_dir=
plan=false
check=false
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
    --runtime-dir)
      [ "$#" -ge 2 ] || usage
      runtime_dir=$2
      shift 2
      ;;
    --check)
      check=true
      shift
      ;;
    --plan)
      plan=true
      shift
      ;;
    *) usage ;;
  esac
done

[ "$plan" = false ] || [ "$check" = false ] || usage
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

# The runtime directory holds hostctl's pre-provisioned inodes -- today, the
# per-class advisory lock files. It is NOT under --prefix: the prefix holds
# immutable installed artifacts that an upgrade replaces, while a lock inode must
# keep its identity across upgrades or two hostctl builds would lock different
# files and both believe they hold the class exclusively.
#
# The scheme must stay identical to internal/lock.RuntimeDir, which resolves the
# same path at run time and which `context` reports:
#   darwin: ~/Library/Application Support/hostctl/runtime
#   linux:  ${XDG_STATE_HOME:-~/.local/state}/hostctl/runtime
if [ -z "$runtime_dir" ]; then
  [ -n "${HOME:-}" ] || { echo "install: HOME is required to resolve the runtime directory" >&2; exit 2; }
  case "$(uname -s)" in
    Darwin) runtime_dir="$HOME/Library/Application Support/hostctl/runtime" ;;
    Linux)
      if [ -n "${XDG_STATE_HOME:-}" ]; then
        case "$XDG_STATE_HOME" in
          /*) runtime_dir="$XDG_STATE_HOME/hostctl/runtime" ;;
          *) echo "install: XDG_STATE_HOME must be absolute" >&2; exit 2 ;;
        esac
      else
        runtime_dir="$HOME/.local/state/hostctl/runtime"
      fi
      ;;
    *) echo "install: no hostctl runtime directory scheme for $(uname -s)" >&2; exit 2 ;;
  esac
fi
case "$runtime_dir" in
  /*) ;;
  *) echo "install: --runtime-dir must be absolute" >&2; exit 2 ;;
esac
lockdir=$runtime_dir/locks
storage_lock=$lockdir/storage.lock
secrets_lock=$lockdir/secrets.lock
managed_files_lock=$lockdir/managed-files.lock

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

if [ ! -f "$sentinel" ] && [ -d "$store" ] && [ -n "$(find "$store" -mindepth 1 -maxdepth 1 -print -quit 2>/dev/null)" ]; then
  echo "install: $store exists without the hostctl sentinel and is not empty; refusing to adopt it" >&2
  exit 2
fi

# provision_runtime creates the pre-provisioned runtime inodes. hostctl itself
# never creates them: a read-only command must create nothing, and a mutator that
# created its own lock inode could not tell a broken installation from a healthy
# one -- it would make a fresh inode, lock that, and mutate the host while another
# process held the real lock. Provisioning is idempotent and never truncates an
# existing lock inode, because truncating it would not release anyone's flock but
# would change the file another process is holding.
provision_runtime() {
  mkdir -p "$lockdir"
  chmod 0700 "$runtime_dir"
  chmod 0700 "$lockdir"
  if [ ! -e "$storage_lock" ]; then
    : > "$storage_lock"
  fi
  chmod 0600 "$storage_lock"
  if [ ! -e "$secrets_lock" ]; then
    : > "$secrets_lock"
  fi
  chmod 0600 "$secrets_lock"
  if [ ! -e "$managed_files_lock" ]; then
    : > "$managed_files_lock"
  fi
  chmod 0600 "$managed_files_lock"
}

# Admit a candidate by running its own read-only `install check`. Exit 0 with
# command=install.check and ok=true is the only proof. Older binaries that
# lack the command cannot prove compatibility and must not be activated.
admit_candidate() {
  candidate=$1
  set +e
  check_out=$("$candidate" install check 2>&1)
  check_rc=$?
  set -e
  if [ "$check_rc" -eq 0 ]; then
    case "$check_out" in
      *'"command":"install.check"'*)
        case "$check_out" in
          *'"ok":true'*) return 0 ;;
        esac
        ;;
    esac
    echo "install: candidate install check did not prove compatibility" >&2
    printf '%s\n' "$check_out" >&2
    return 2
  fi
  if [ "$check_rc" -eq 1 ]; then
    echo "install: candidate does not implement install check; compatibility cannot be proven" >&2
    printf '%s\n' "$check_out" >&2
    return 2
  fi
  echo "install: candidate is not compatible with this host's prescribed secret backing" >&2
  printf '%s\n' "$check_out" >&2
  return 2
}

# Explicit candidate preflight emits the candidate's structured, metadata-only
# result. This branch runs before any installer provisioning or activation.
if [ "$check" = true ]; then
  admit_candidate "$binary" || exit $?
  printf '%s\n' "$check_out"
  exit 0
fi

if [ -f "$sentinel" ] && [ -L "$link" ] && [ "$(readlink "$link")" = "$target" ] && [ -f "$target" ]; then
  if [ "$plan" = false ]; then
    provision_runtime
  fi
  echo "install: already installed $version at $target"
  exit 0
fi

if [ "$plan" = true ]; then
  admit_candidate "$binary" || exit $?
  echo "install plan:"
  echo "  verify executable version $version and sha256 $digest"
  echo "  prove candidate secret-backing compatibility via install check"
  echo "  stage a new inode under $store"
  echo "  activate immutable binary $target"
  if [ -e "$link" ] || [ -L "$link" ]; then
    echo "  preserve current $link as $old"
  else
    echo "  no existing $link to preserve"
  fi
  echo "  atomically replace $link with a symlink to $target"
  echo "  write sentinel $sentinel"
  echo "  create owner-only runtime lock directory $lockdir (mode 0700)"
  echo "  provision storage class lock inode $storage_lock (mode 0600)"
  echo "  provision secrets class lock inode $secrets_lock (mode 0600)"
  echo "  provision managed-files class lock inode $managed_files_lock (mode 0600)"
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
created_target=false
if [ ! -f "$target" ]; then
  mv "$stage" "$target"
  created_target=true
else
  rm -f "$stage"
fi

if ! admit_candidate "$target"; then
  # A first install that fails admission must not leave a sentinel-less store
  # that later refuses to adopt itself. An upgrade keeps the staged inode.
  if [ "$created_target" = true ] && [ ! -f "$sentinel" ]; then
    rm -f "$target"
  fi
  exit 2
fi
provision_runtime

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
