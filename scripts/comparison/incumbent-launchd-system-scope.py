#!/usr/bin/env python3
"""Read exact system launchd scheduling state; never load a job."""
import json
import os
import subprocess


def probe(target):
    result = subprocess.run(
        ['/bin/launchctl', 'print', target],
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
        stderr=subprocess.PIPE, timeout=15, check=False,
    )
    return (
        result.returncode,
        result.stdout.decode('utf-8', 'replace'),
        result.stderr.decode('utf-8', 'replace'),
    )


def main():
    uid = os.getuid()
    label = f'dev.hostctl.storage-auto.{uid}'
    target = f'system/{label}'
    if not os.path.isfile('/bin/launchctl'):
        print(json.dumps({
            'available': False,
            'loaded': False,
            'target': target,
            'unit_exit': None,
            'stdout': '',
            'stderr': 'launchctl absent',
        }, sort_keys=True))
        return
    unit_rc, stdout, stderr = probe(target)
    # 113 is the native missing system-job result. Other failures do not become
    # a false observation of absence.
    if unit_rc not in (0, 113):
        raise RuntimeError(
            f'Native unit could not be observed: exit {unit_rc}: {stderr.strip()}'
        )
    print(json.dumps({
        'available': True,
        'loaded': unit_rc == 0,
        'target': target,
        'unit_exit': unit_rc,
        'stdout': stdout,
        'stderr': stderr,
    }, sort_keys=True))


if __name__ == '__main__':
    main()
