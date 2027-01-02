#!/bin/sh
set -eu


usage() {
  echo "usage: install.sh --binary PATH [--prefix DIR] [--runtime-dir DIR] [--plan | --check]" >&2
  exit 1
}

platform=$(uname -s)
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
  case "$platform" in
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
launcher=$bindir/hostctl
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
  python3 - "$runtime_dir" "$lockdir" "$storage_lock" "$secrets_lock" "$managed_files_lock" <<'HOSTCTL_RUNTIME_PY'
import os
import stat
import sys

runtime_dir, lockdir, *locks = sys.argv[1:]


def refuse_symlink(path):
    try:
        mode = os.lstat(path).st_mode
    except FileNotFoundError:
        return
    if stat.S_ISLNK(mode):
        print(f"install: refusing symlinked runtime path: {path}", file=sys.stderr)
        sys.exit(2)


for path in (runtime_dir, lockdir, *locks):
    refuse_symlink(path)
os.makedirs(lockdir, exist_ok=True)
for path in (runtime_dir, lockdir):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    os.fchmod(fd, 0o700)
    os.close(fd)
for path in locks:
    try:
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    except FileExistsError:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            print(f"install: lock path is not a regular file: {path}", file=sys.stderr)
            sys.exit(2)
    os.fchmod(fd, 0o600)
    os.close(fd)
HOSTCTL_RUNTIME_PY
}

# Kept inline so the reviewed installer checksum also covers reload behavior.
rebootstrap_launchd() {
  [ "$platform" = Darwin ] || return 0
  python3 - "$launcher" "$storage_lock" <<'HOSTCTL_LAUNCHD_PY'
#!/usr/bin/env python3
"""Reload only installed, explicitly hostctl-derived user LaunchAgents.

A binary inode/symlink change invalidates launchd's cached launch constraints.
Re-bootstrap even when plist bytes are unchanged; kickstart alone cannot repair
that cache. Never enable a disabled unit or touch an incumbent. An owned plist is the
enrollment record: an interrupted bootout must be recoverable on the next install.
"""
import os
import fcntl
import stat
import re
import time
from pathlib import Path
import plistlib
import subprocess
import sys

# The claims publisher comes first: the maintenance tick kicked below reads
# the document it writes, and refuses when that document is stale.
LABELS = ("dev.hostctl.storage-claims", "dev.hostctl.storage-auto", "dev.hostctl.storage-judge", "dev.hostctl.config-source-update")


def reload_agents(home, binary, run=subprocess.run):
    domain = f"gui/{os.getuid()}"
    for label in LABELS:
        path = Path(home) / "Library/LaunchAgents" / (label + ".plist")
        if not path.exists():
            continue
        if path.is_symlink():
            raise RuntimeError(f"refusing symlinked agent: {path}")
        raw = path.read_bytes()
        doc = plistlib.loads(raw)
        args = doc.get("ProgramArguments", [])
        if (b"<!-- hostctl-derived-v1 -->" not in raw or doc.get("Label") != label
                or not args or args[0] != str(binary)):
            raise RuntimeError(f"installed agent does not match hostctl ownership/binary: {path}")
        unit = domain + "/" + label
        before = run(["/bin/launchctl", "print", unit], capture_output=True, text=True, timeout=15)
        if before.returncode == 0 and "state = running" in before.stdout:
            raise RuntimeError(f"agent {unit} is running; retry installation after its tick finishes")
        if before.returncode == 0:
            run(["/bin/launchctl", "bootout", unit], check=True, capture_output=True, text=True, timeout=15)
        # Also recover an owned unit left unloaded by an earlier failed or
        # interrupted install. bootstrap preserves launchd's disabled override;
        # do not use enable to circumvent it. Retry one transient load failure.
        try:
            run(["/bin/launchctl", "bootstrap", domain, str(path)], check=True, capture_output=True, text=True, timeout=15)
        except subprocess.SubprocessError:
            run(["/bin/launchctl", "bootstrap", domain, str(path)], check=True, capture_output=True, text=True, timeout=15)
        run(["/bin/launchctl", "kickstart", unit], check=True, capture_output=True, text=True, timeout=15)
        spawn_deadline = time.monotonic() + 5
        for attempt in range(25):
            remaining = spawn_deadline - time.monotonic()
            if remaining <= 0:
                raise RuntimeError(f"agent {unit} did not prove a successful spawn within 5s")
            after = run(["/bin/launchctl", "print", unit], check=True, capture_output=True, text=True, timeout=remaining)
            if any(s in after.stdout.lower() for s in ("spawn failed", "needs lwcr update", "last exit code = 78")):
                raise RuntimeError(f"agent {unit} still has a spawn failure after re-bootstrap")
            if "state = running" in after.stdout or (re.search(r"\bruns = [1-9][0-9]*", after.stdout) and "last exit code = 0" in after.stdout):
                break
            time.sleep(min(0.2, max(0, spawn_deadline - time.monotonic())))
        else:
            raise RuntimeError(f"agent {unit} did not prove a successful spawn within 5s")
        print(f"install: re-bootstrapped and verified {unit}")


if __name__ == "__main__":
    try:
        # The installer uses the very same existing lock inode as cleanup.
        # Never stop an apply. The verification auto tick waits, bounded, on
        # this lock and runs after release (or records a contention skip).
        fd = os.open(sys.argv[2], os.O_RDWR | os.O_NOFOLLOW)
        try:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) != 0o600 or info.st_uid != os.geteuid():
                raise RuntimeError("insecure storage lock inode")
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            reload_agents(Path.home(), Path(sys.argv[1]))
        finally:
            os.close(fd)
    except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as exc:
        print(f"install: launchd re-bootstrap FAILED: {exc}", file=sys.stderr)
        sys.exit(2)
HOSTCTL_LAUNCHD_PY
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

already_installed() {
  [ -f "$sentinel" ] && [ -f "$target" ] || return 1
  if [ "$platform" = Darwin ]; then
    [ ! -L "$launcher" ] && [ -f "$launcher" ] && [ -x "$launcher" ] &&
      grep -Fxq "target=$target" "$sentinel" && cmp -s "$binary" "$target" && cmp -s "$target" "$launcher"
  else
    [ -L "$launcher" ] && [ "$(readlink "$launcher")" = "$target" ]
  fi
}

if already_installed; then
  if [ "$plan" = false ]; then
    provision_runtime
    rebootstrap_launchd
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
  echo "  retain immutable release at $target"
  if [ -e "$launcher" ] || [ -L "$launcher" ]; then
    echo "  preserve current $launcher as $old"
  else
    echo "  no existing $launcher to preserve"
  fi
  if [ "$platform" = Darwin ]; then
    echo "  atomically replace $launcher with a regular executable for path-based privacy grants"
  else
    echo "  atomically replace $launcher with a symlink to $target"
  fi
  echo "  write sentinel $sentinel"
  echo "  re-bootstrap enrolled hostctl-derived user launchd agents and verify no spawn failures (Darwin)"
  echo "  create owner-only runtime lock directory $lockdir (mode 0700)"
  echo "  provision storage class lock inode $storage_lock (mode 0600)"
  echo "  provision secrets class lock inode $secrets_lock (mode 0600)"
  echo "  provision managed-files class lock inode $managed_files_lock (mode 0600)"
  exit 0
fi

mkdir -p "$store" "$bindir"
stage=$(mktemp "$store/.hostctl-stage.XXXXXX")
old_stage=
activation_stage=
sentinel_stage=
cleanup() {
  rm -f "$stage"
  [ -z "$activation_stage" ] || rm -f "$activation_stage"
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
elif ! cmp -s "$stage" "$target"; then
  echo "install: archived binary does not match the candidate checksum" >&2
  exit 2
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

if [ -e "$launcher" ] || [ -L "$launcher" ]; then
  old_stage=$old.new.$$
  if [ -L "$launcher" ]; then
    ln -s "$(readlink "$launcher")" "$old_stage"
  elif [ -f "$launcher" ]; then
    cp "$launcher" "$old_stage"
    chmod 0755 "$old_stage"
  else
    echo "install: existing $launcher is neither a file nor a symlink" >&2
    exit 2
  fi
  if [ -d "$old" ]; then
    echo "install: previous executable path is a directory: $old" >&2
    exit 2
  fi
  mv -f "$old_stage" "$old"
  old_stage=
fi

if [ "$platform" = Darwin ]; then
  # TCC identifies an unbundled CLI by its resolved executable path as well
  # as its code requirement. Keep that path stable even as the inode changes.
  activation_stage=$(mktemp "$launcher.new.XXXXXX")
  cp "$target" "$activation_stage"
  chmod 0755 "$activation_stage"
  python3 -c 'import os, sys; os.replace(*sys.argv[1:])' "$activation_stage" "$launcher"
else
  activation_stage=$launcher.new.$$
  ln -s "$target" "$activation_stage"
  mv -f "$activation_stage" "$launcher"
fi
activation_stage=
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
rebootstrap_launchd
echo "install: installed $version at $launcher (archive: $target)"
