#!/usr/bin/env python3
"""Read exact current-user launchd scheduling state; never load a job."""
import json
import os
from pathlib import Path
import subprocess


def probe(target):
    result = subprocess.run(
        ['/bin/launchctl', 'print', target],
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
        stderr=subprocess.PIPE, timeout=15, check=False,
    )
    return result.returncode


def main():
    domain = f'gui/{os.getuid()}'
    domain_rc = probe(domain)
    # 125 is the native missing GUI-domain result on a logged-out user.
    # Other failures do not become a false observation of absence.
    if domain_rc not in (0, 113, 125):
        raise RuntimeError(f'GUI domain could not be observed: exit {domain_rc}')
    unit_rc = probe(domain + '/dev.hostctl.storage-auto') if domain_rc == 0 else None
    if unit_rc is not None and unit_rc not in (0, 113):
        raise RuntimeError(f'Native unit could not be observed: exit {unit_rc}')
    directory = Path.home() / 'Library/LaunchAgents'
    while not directory.exists() and directory != directory.parent:
        directory = directory.parent
    writable = directory.is_dir() and os.access(directory, os.W_OK)
    print(json.dumps({
        'available': domain_rc == 0 and writable,
        'loaded': domain_rc == 0 and unit_rc == 0,
        'domain': domain,
        'domain_exit': domain_rc,
        'unit_exit': unit_rc,
    }, sort_keys=True))


if __name__ == '__main__':
    main()
