#!/usr/bin/env python3
"""Disposable platform comparison; synthetic bytes stay in process/anonymous pipes."""
import json
import os
from pathlib import Path
import secrets
import stat
import subprocess
import sys

mode, binary, config, item = sys.argv[1:]
p = Path(item)

def command(args, value=None):
    r = subprocess.run([binary, '--config', config, '--verbose'] + args, input=value, capture_output=True, timeout=30)
    e = json.loads(r.stdout or r.stderr)  # a failure without a result is on stderr
    for v in values:
        assert v not in r.stdout and v not in r.stderr, 'credential appeared in output'
    return r.returncode, e

values = []
if mode == 'status':
    present = False
    if p.exists():
        st = p.lstat(); parent = p.parent.lstat()
        assert stat.S_ISREG(st.st_mode) and stat.S_IMODE(st.st_mode) == 0o600 and st.st_uid == os.geteuid()
        assert stat.S_ISDIR(parent.st_mode) and stat.S_IMODE(parent.st_mode) == 0o700 and parent.st_uid == os.geteuid()
        present = True
    print(json.dumps({'counts': {'total': 1, 'present': int(present)}, 'state': 'present_unread' if present else 'absent'}))
    sys.exit(0)
assert mode == 'exercise'
assert not p.exists() and not p.is_symlink(), 'fixture item already exists'
values = [secrets.token_urlsafe(72).encode(), secrets.token_urlsafe(72).encode()]
steps = []
try:
    code, e = command(['secrets','set','--ref','headless-file-fixture'], values[0])
    assert code == 0 and e['result']['roundtrip_verified']; steps.append('unattended_create_roundtrip')
    code, e = command(['secrets','set','--ref','headless-file-fixture'], values[1])
    assert code == 2 and any(x['code']=='secret_overwrite_required' for x in e['errors']); steps.append('no_clobber_refusal')
    assert p.read_bytes() == values[0]
    code, e = command(['secrets','resolve','--ref','headless-file-fixture'])
    assert code == 0 and e['result']['route']['kind'] == 'read_file_bytes' and e['result']['route']['path'] == item
    # An independent process receives expected bytes only through stdin.
    r = subprocess.run([sys.executable, '-c', 'import pathlib,sys;sys.exit(0 if pathlib.Path(sys.argv[1]).read_bytes()==sys.stdin.buffer.read() else 1)', item], input=values[0], capture_output=True, timeout=10)
    assert r.returncode == 0 and not r.stdout and not r.stderr; steps.append('independent_headless_exact_readback')
    code, e = command(['secrets','doctor'])
    assert code == 0 and e['result']['references'][0]['verified']; steps.append('audited_doctor')
    p.chmod(0o644)
    code, e = command(['secrets','resolve','--ref','headless-file-fixture'])
    assert code == 2; steps.append('insecure_mode_refused')
    p.chmod(0o600)
finally:
    if p.exists():
        p.chmod(0o600)
        assert p.read_bytes() in values, 'refusing to delete changed fixture'
        p.unlink()
print(json.dumps({'ok': True, 'steps': steps, 'cleanup': 'exact_fixture_removed', 'leak_detected': False}))
