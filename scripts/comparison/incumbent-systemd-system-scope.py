#!/usr/bin/env python3
"""Read the exact owner system timer/service, without changing either unit."""
import json
import os
import subprocess


def main():
    units = {}
    for suffix in ('timer', 'service'):
        name = f'hostctl-storage-auto-{os.getuid()}.{suffix}'
        result = subprocess.run(
            ['/usr/bin/systemctl', 'show', name, '--property=LoadState,ActiveState,UnitFileState', '--no-pager'],
            stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=15,
            check=True,
        )
        fields = {}
        for line in result.stdout.splitlines():
            key, separator, value = line.partition('=')
            if not separator or key in fields:
                raise RuntimeError('Malformed native observation')
            fields[key] = value
        if set(fields) != {'LoadState', 'ActiveState', 'UnitFileState'}:
            raise RuntimeError('Incomplete native observation')
        units[suffix] = {'name': name, 'fields': fields, 'stdout': result.stdout, 'stderr': result.stderr, 'exit': result.returncode}
    timer, service = units['timer']['fields'], units['service']['fields']
    if timer['LoadState'] == service['LoadState'] == 'not-found':
        available, loaded = True, False
    elif timer['LoadState'] == service['LoadState'] == 'loaded':
        available = True
        loaded = timer['ActiveState'] == 'active' and timer['UnitFileState'] == 'enabled'
    else:
        raise RuntimeError('Native timer/service state is inconsistent or unsupported')
    print(json.dumps({'available': available, 'loaded': loaded, 'units': units}, sort_keys=True))


if __name__ == '__main__':
    main()
