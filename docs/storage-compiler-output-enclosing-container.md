# Compiler-output reclaim inside a named build container

Example only. This is not a live host prescription. Desired state stays in
the per-host config repo; this repository holds behaviour.

The `enclosing_container_has_file` sentinel makes inner compiler-output
directories eligible without selecting the enclosing build container, dependency
checkouts, or credential files. Credential-marker, tracked/untracked, age,
open-handle, active-work, device/inode, and config-change gates are unchanged.
The planned deletion target is the inspected inner directory.

```json
{
  "schema_version": "2.4",
  "classes": {
    "compiler-output": {
      "eligibility": "auto",
      "handler": "worktree_artifacts",
      "handler_parameters": {
        "discovery": {
          "mode": "staged_worktrees",
          "worktree_marker": ".git",
          "worktree_max_depth": 2,
          "artifact_names": ["debug", "release", "index", "artifacts"],
          "artifact_max_depth": 8,
          "prune_at_artifact_match": true
        },
        "sub_actions": []
      },
      "roots": [{
        "path": "/var/tmp/worktrees",
        "max_depth": 2,
        "all_children": false,
        "exclude_names": ["checkouts", "repositories"]
      }],
      "sentinels": {
        "ignored": {"type": "git_ignored"},
        "untracked": {"type": "git_tracked_empty"},
        "enclosing": {
          "type": "enclosing_container_has_file",
          "container_names": [".build"],
          "parent_files_by_candidate": {
            "debug": {"all_of": ["Package.swift"], "any_of": []},
            "release": {"all_of": ["Package.swift"], "any_of": []},
            "index": {"all_of": ["Package.swift"], "any_of": []},
            "artifacts": {"all_of": ["Package.swift"], "any_of": []}
          }
        }
      },
      "require_sentinels": ["ignored", "untracked", "enclosing"],
      "age": {"source": "recursive", "min_age_hours": 72, "exclude_globs": []},
      "exact_pins": [],
      "coverage": {"min_discovered_items": 1, "min_matched_items": 1},
      "description": "compiler output directories inside a named build container"
    }
  }
}
```

Do not add `.build`, `checkouts`, or `repositories` to `artifact_names`. Do
not encode inner deletes as `sub_actions.relative_globs`. Coverage floors
must be retuned against a real inventory of inner matches; do not copy counts
from a whole-container class.
