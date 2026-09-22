#!/usr/bin/env python3
"""Read the predeclared whole-host receipt using the platform filesystem.
Never invokes hostctl or substitutes healthy for missing evidence.
"""
import json
import sys
from pathlib import Path
p = Path(sys.argv[1])
try:
    d = json.loads(p.read_text())
except FileNotFoundError:
    print(json.dumps({'receipt_verified': False}))
else:
    print(json.dumps({'receipt_verified': True, 'id': d['last']['id'],
                      'outcome': d['last']['outcome'],
                      'started_at': d['last']['started_at']}))
