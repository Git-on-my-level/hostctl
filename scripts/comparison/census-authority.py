#!/usr/bin/env python3
"""Independent native filesystem count for a committed disposable census recipe.
The fixture has one root, maximum depth 5 and one excluded name, 'excluded'.
Does not invoke hostctl or read its output.
"""
import json
import os
import sys
from pathlib import Path
root = Path(sys.argv[1])
count = excluded = 0
for path, dirs, files in os.walk(root, followlinks=False):
    depth = len(Path(path).relative_to(root).parts)
    if depth >= 5:
        dirs[:] = []
        continue
    count += len(dirs) + len(files)
    if 'excluded' in dirs:
        excluded += 1
        dirs.remove('excluded')
    excluded += sum(name == 'excluded' for name in files)
print(json.dumps({'complete': True, 'visited_entries': count, 'excluded_entries': excluded}))
