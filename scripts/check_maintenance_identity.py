#!/usr/bin/env python3
"""Read-only byte comparison of installed maintenance readers with this source."""
import argparse
import hashlib
import json
from pathlib import Path
import subprocess

FILES = {
    'maintenance_monitor.py': 'hostctl-maintenance-monitor.py',
    'maintenance_sources.py': 'maintenance_sources.py',
}


def digest(path):
    with path.open('rb') as stream:
        data = stream.read(1024 * 1024 + 1)
    if len(data) > 1024 * 1024:
        raise ValueError('script_size_limit')
    return hashlib.sha256(data).hexdigest()


def compare(source_dir, installed_dir):
    rows = []
    for source_name, installed_name in FILES.items():
        expected = digest(source_dir / source_name)
        try:
            observed = digest(installed_dir / installed_name)
            state = 'same' if observed == expected else 'drifted'
        except (OSError, ValueError):
            observed, state = None, 'unavailable'
        rows.append({'source_file': source_name, 'installed_file': installed_name,
                     'expected_sha256': expected, 'observed_sha256': observed,
                     'state': state})
    return {'schema_version': 1, 'ok': all(row['state'] == 'same' for row in rows),
            'assurance': 'file_bytes_only_not_loaded_process_or_release_authentication',
            'files': rows}


def source_identity(source_dir):
    try:
        commit = subprocess.check_output(
            ['git', '-C', str(source_dir), 'rev-parse', 'HEAD'],
            stderr=subprocess.DEVNULL, timeout=5).decode().strip()
        changed = subprocess.check_output(
            ['git', '-C', str(source_dir), 'diff', 'HEAD', '--name-only', '--', *FILES],
            stderr=subprocess.DEVNULL, timeout=5).strip()
        return {'commit': commit, 'reader_files_modified': bool(changed)}
    except (OSError, subprocess.SubprocessError):
        return {'commit': None, 'reader_files_modified': None}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--installed-dir', type=Path, required=True)
    args = parser.parse_args()
    source_dir = Path(__file__).resolve().parent
    try:
        result = compare(source_dir, args.installed_dir)
        result['expected_source'] = source_identity(source_dir)
    except (OSError, ValueError):
        result = {'schema_version': 1, 'ok': False, 'error': 'source_unavailable'}
    print(json.dumps(result, sort_keys=True))
    return 0 if result['ok'] else 1


if __name__ == '__main__':
    raise SystemExit(main())
