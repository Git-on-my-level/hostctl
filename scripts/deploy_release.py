#!/usr/bin/env python3
"""One-shot release transport; no persistent desired state or supervisor changes.

An operator selects one host and an exact reviewed artifact. Default is a local
plan. --apply stages immutable bytes, invokes the existing installer once, and
verifies the installed identity. An uncertain SSH mutation is never retried.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import selectors
import shlex
import subprocess
import sys
import time

SSH = ['ssh', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=15', '-o', 'ServerAliveInterval=5', '-o', 'ServerAliveCountMax=2']


def sha(path):
    if path.is_symlink() or not path.is_file() or path.stat().st_size > 64 * 1024 * 1024:
        raise ValueError('artifact must be a regular file no larger than 64 MiB')
    return hashlib.sha256(path.read_bytes()).hexdigest()


def run_bounded(argv, *, timeout, limit, input_data=None):
    """Run a bounded-output command and kill it on timeout or overflow."""
    process = subprocess.Popen(argv, stdin=subprocess.PIPE if input_data is not None else subprocess.DEVNULL,
                               stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    selector = selectors.DefaultSelector()
    selector.register(process.stdout, selectors.EVENT_READ)
    data = bytearray()
    try:
        if input_data is not None:
            process.stdin.write(input_data)
            process.stdin.close()
        deadline = time.monotonic() + timeout
        while selector.get_map():
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise subprocess.TimeoutExpired(argv, timeout)
            events = selector.select(remaining)
            if not events:
                raise subprocess.TimeoutExpired(argv, timeout)
            for key, _ in events:
                chunk = os.read(key.fileobj.fileno(), min(65536, limit + 1 - len(data)))
                if not chunk:
                    selector.unregister(key.fileobj)
                    continue
                data.extend(chunk)
                if len(data) > limit:
                    raise ValueError('command output exceeded limit')
        return_code = process.wait(timeout=max(0, deadline - time.monotonic()))
        if return_code != 0:
            raise subprocess.CalledProcessError(return_code, argv)
        return bytes(data)
    except BaseException:
        process.kill()
        process.wait()
        raise
    finally:
        selector.close()
        if process.stdout is not None:
            process.stdout.close()


def validate(args):
    if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._-]*', args.host):
        raise ValueError('invalid SSH host alias')
    if not re.fullmatch(r'[0-9a-f]{64}', args.sha256) or sha(args.artifact) != args.sha256:
        raise ValueError('reviewed artifact checksum does not match')
    if not re.fullmatch(r'[0-9a-f]{40}', args.revision):
        raise ValueError('exact 40-character source revision required')
    if not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', args.version):
        raise ValueError('exact release version required')
    if sha(args.installer) != args.installer_sha256:
        raise ValueError('reviewed installer checksum does not match')


def install_script(stage, args, *, activate=False):
    q = shlex.quote
    script = '''set -eu
cd %s
chmod 700 artifact
if command -v sha256sum >/dev/null 2>&1; then
  artifact_hash=$(sha256sum artifact | cut -d ' ' -f 1)
  installer_hash=$(sha256sum install.sh | cut -d ' ' -f 1)
else
  artifact_hash=$(shasum -a 256 artifact | cut -d ' ' -f 1)
  installer_hash=$(shasum -a 256 install.sh | cut -d ' ' -f 1)
fi
test "$artifact_hash" = %s
test "$installer_hash" = %s
if [ "$(uname -s)" = Darwin ]; then /usr/bin/codesign --verify --strict artifact; fi
sh install.sh --binary "$PWD/artifact" --check >preflight.json
sh install.sh --binary "$PWD/artifact" --plan >install-plan.txt
./artifact version --verbose
''' % (q(stage), q(args.sha256), q(args.installer_sha256))
    if activate:
        script = script.replace('./artifact version --verbose', 'sh install.sh --binary "$PWD/artifact" >install-output.txt\n"$HOME/.local/bin/hostctl" version --verbose')
    return script


def verify_version(envelope, args):
    if not isinstance(envelope, dict) or envelope.get('command') != 'version' or envelope.get('ok') is not True:
        raise ValueError('installed version probe failed')
    result = envelope.get('result')
    if not isinstance(result, dict):
        raise ValueError('installed version result is malformed')
    if result.get('schema_version') != '1.0' or not isinstance(result.get('go_version'), str) or not result.get('go_version'):
        raise ValueError('installed version schema is unsupported')
    if result.get('target') not in ('darwin/arm64', 'darwin/amd64', 'linux/amd64'):
        raise ValueError('installed target is unsupported')
    exit_codes = result.get('exit_codes')
    if exit_codes != {'success': 0, 'usage': 1, 'refusal': 2, 'partial': 3,
                      'config': 4, 'operational': 5}:
        raise ValueError('installed exit-code contract is unsupported')
    # Keep this tied to the public provenance fields, not the installer log.
    if result.get('version') != args.version:
        raise ValueError('installed release version mismatch')
    provenance = result.get('provenance')
    if not isinstance(provenance, dict):
        raise ValueError('installed source provenance is missing')
    required = {'revision', 'modified', 'source', 'artifact_path', 'artifact_sha256',
                'artifact_assurance', 'artifact_constraint'}
    if set(provenance) != required:
        raise ValueError('installed source provenance schema is unsupported')
    if provenance.get('revision') != args.revision or provenance.get('modified') is not False:
        raise ValueError('installed source provenance mismatch')
    if provenance.get('source') not in ('release_linker', 'go_build_info'):
        raise ValueError('installed source provenance source is unsupported')
    if not isinstance(provenance.get('artifact_path'), str) or not provenance['artifact_path']:
        raise ValueError('installed artifact path provenance is missing')
    if provenance.get('artifact_sha256') != 'sha256:' + args.sha256:
        raise ValueError('installed artifact checksum mismatch')
    if provenance.get('artifact_assurance') != 'file_at_executable_path' or not isinstance(provenance.get('artifact_constraint'), str):
        raise ValueError('installed artifact assurance is insufficient')


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--host', required=True)
    p.add_argument('--artifact', type=Path, required=True)
    p.add_argument('--sha256', required=True)
    p.add_argument('--installer', type=Path, default=Path(__file__).with_name('install.sh'))
    p.add_argument('--installer-sha256', required=True)
    p.add_argument('--revision', required=True)
    p.add_argument('--version', required=True)
    p.add_argument('--apply', action='store_true')
    args = p.parse_args()
    validate(args)
    evidence = {'host': args.host, 'sha256': args.sha256, 'revision': args.revision,
                'version': args.version, 'installer_sha256': args.installer_sha256,
                'authority': 'operator_selected_one_shot', 'supervisor_mutation': False,
                'applied': False}
    if not args.apply:
        evidence['next_step'] = 'repeat this exact invocation with --apply'
        print(json.dumps(evidence))
        return
    stage = None
    try:
        stage = run_bounded(SSH + [args.host, 'umask 077; mktemp -d /tmp/hostctl-deploy.XXXXXXXX'], timeout=30, limit=4096).decode().strip()
        if not re.fullmatch(r'/tmp/hostctl-deploy\.[A-Za-z0-9]+', stage):
            raise ValueError('unexpected staging identity')
        evidence['stage'] = stage
        for path, leaf in ((args.artifact, 'artifact'), (args.installer, 'install.sh')):
            subprocess.run(['scp', '-q', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=15', str(path.resolve()), args.host + ':' + stage + '/' + leaf], check=True, timeout=180)
        output = run_bounded(SSH + [args.host, 'sh -s'], input_data=install_script(stage, args).encode(), timeout=120, limit=256 * 1024)
        envelope = json.loads(output.decode())
        verify_version(envelope, args)
        # Recheck both staged checksums and native signature immediately before
        # the one installation attempt. No retries after uncertain mutation.
        output = run_bounded(SSH + [args.host, 'sh -s'], input_data=install_script(stage, args, activate=True).encode(), timeout=120, limit=256 * 1024)
        verify_version(json.loads(output.decode()), args)
        evidence.update(applied=True, installed_identity_verified=True,
                        maintenance_health='not_verified', native_schedule='not_verified')
        print(json.dumps(evidence))
    except (OSError, ValueError, subprocess.SubprocessError):
        evidence.update(outcome='uncertain_or_failed', retry='inspect installed version and staged evidence before any retry')
        print(json.dumps(evidence), file=sys.stderr)
        raise SystemExit(1)


if __name__ == '__main__':
    main()
