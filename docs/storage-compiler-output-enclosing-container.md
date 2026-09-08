# Compiler-output reclaim inside a named build container

Example only. This is not a live host prescription. Desired state stays in
the per-host config repo; this repository holds behaviour.

The `enclosing_container_has_file` sentinel makes inner compiler-output
directories eligible without selecting the enclosing build container, dependency
checkouts, or credential files. Credential-marker, tracked/untracked, age,
open-handle, active-work, device/inode, and config-change gates are unchanged.
The planned deletion target is the inspected inner directory.

A second staged `worktree_artifacts` class at the same root path is allowed
only when the pair states a mutual literal-name prune. Put every required
`container_names` entry on the ordinary class root `exclude_names`, and put
every ordinary `discovery.artifact_names` entry on the compiler class root
`exclude_names`. `exclude_globs` do not prove this partition. Keep
`enclosing_container_has_file` in `require_sentinels`. Do not put `.build` in
ordinary `artifact_names`.

```json
{
  "schema_version": "2.4",
  "classes": {
    "worktree-artifacts": {
      "eligibility": "auto",
      "handler": "worktree_artifacts",
      "handler_parameters": {
        "discovery": {
          "mode": "staged_worktrees",
          "worktree_marker": ".git",
          "worktree_max_depth": 2,
          "artifact_names": ["node_modules", "target"],
          "artifact_max_depth": 6,
          "prune_at_artifact_match": true
        },
        "sub_actions": []
      },
      "roots": [{
        "path": "/var/tmp/worktrees",
        "max_depth": 2,
        "all_children": false,
        "exclude_names": [".build"]
      }],
      "sentinels": {
        "ignored": {"type": "git_ignored"},
        "manifest": {
          "type": "parent_has_file",
          "parent_files_by_candidate": {
            "node_modules": {"all_of": ["package.json"], "any_of": []},
            "target": {"all_of": ["Cargo.toml"], "any_of": []}
          }
        }
      },
      "require_sentinels": ["ignored", "manifest"],
      "age": {"source": "self", "min_age_hours": 72, "exclude_globs": []},
      "exact_pins": [],
      "coverage": {"min_discovered_items": 1, "min_matched_items": 1},
      "description": "ordinary staged artifacts outside the named build container"
    },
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
        "exclude_names": ["node_modules", "target", "checkouts", "repositories"]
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
from a whole-container class. Adding an ordinary artifact name requires adding
that same literal to the compiler root `exclude_names`. Adding a container
name requires adding that same literal to the ordinary root `exclude_names`.
