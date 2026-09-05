#!/usr/bin/env python3
"""Validate the exact installed release's compiled feature report."""
import json
import sys
report = json.load(sys.stdin)
if report.get("result", {}).get("native_keychain") is not True:
    sys.exit("Darwin release is missing native Keychain support")
