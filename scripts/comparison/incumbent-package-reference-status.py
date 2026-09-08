#!/usr/bin/env python3
"""Compare exact reviewed formula references using named Homebrew queries.

This intentionally does not reproduce the adapter's global identity join.
Homebrew resolves each reviewed reference itself. No refresh or mutation runs.
"""
import json
from pathlib import Path
import re
import subprocess
import sys


def main():
    config_path, brew = sys.argv[1:]
    document = json.loads(Path(config_path).read_text())
    environment = {
        "HOME": str(Path.home()),
        "PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
        "HOMEBREW_NO_AUTO_UPDATE": "1",
        "HOMEBREW_NO_ANALYTICS": "1",
        "HOMEBREW_NO_ENV_HINTS": "1",
    }

    def read(arguments, named_catalog=False):
        result = subprocess.run([brew, *arguments], env=environment,
                                stdin=subprocess.DEVNULL, capture_output=True,
                                timeout=15)
        # Native outdated uses exit 1 for a named, outdated package (cmd/outdated.rb).
        # Other failures and diagnostics remain disqualifying comparison evidence.
        if result.stderr or result.returncode not in ((0, 1) if named_catalog else (0,)):
            raise ValueError("native package query failed")
        if len(result.stdout) > 1024 * 1024:
            raise ValueError("authority output exceeded comparison bound")
        return result.stdout, result.returncode

    references = []
    for name, reference in sorted(document["references"].items()):
        authority = reference["authority"]
        package = authority["name"]
        if authority["kind"] != "formula" or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._+@/-]*", package):
            raise ValueError("comparison accepts exact formula references only")
        installed, _ = read(["list", "--formula", "--versions", package])
        lines = installed.decode().splitlines()
        if len(lines) != 1 or len(lines[0].split()) < 2:
            raise ValueError("named installed formula observation was not exact")
        versions = sorted(lines[0].split()[1:])
        catalog = "not_requested"
        if reference["expect"] == "catalog_current":
            output, exit_code = read(["outdated", "--formula", "--json=v2", package], named_catalog=True)
            result = json.loads(output)
            if not isinstance(result.get("formulae"), list) or result.get("casks") != [] or len(result["formulae"]) > 1:
                raise ValueError("named local catalog observation was not exact")
            catalog = "outdated" if result["formulae"] else "current"
            if (exit_code == 1) != bool(result["formulae"]):
                raise ValueError("named catalog exit and result disagree")
        elif reference["expect"] != "present":
            raise ValueError("unknown comparison expectation")
        references.append({
            "name": name, "authority_name": package, "authority_kind": "formula",
            "expect": reference["expect"], "state": "present",
            "catalog_state": catalog, "observed_versions": versions,
        })
    counts = {"total": len(references), "present": len(references), "absent": 0,
              "current": 0, "outdated": 0, "not_requested": 0}
    for reference in references:
        counts[reference["catalog_state"]] += 1
    print(json.dumps({"references": references, "counts": counts}, sort_keys=True))


if __name__ == "__main__":
    main()
