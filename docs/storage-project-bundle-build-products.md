# Ignored build products beside a project bundle

Example only. This is not a live host prescription. Desired state stays in
the per-host config repo; this repository holds behaviour.

Some IDE build trees sit inside a worktree with no regular-file manifest beside
them. The usual shape is an ignored, untracked `build/` directory whose parent
holds a project *bundle* such as `App.xcodeproj` — a directory, not a file — so
no `parent_has_file` rule can name it. The `parent_has_dir` sentinel (storage
schema 2.5, SPEC §11) states that proof: the candidate's immediate parent must
hold a real directory, not a symlink and not a file, whose name matches one of
the listed `*.<suffix>` patterns.

```json
{
  "schema_version": "2.5",
  "classes": {
    "project-build-products": {
      "eligibility": "review",
      "handler": "worktree_artifacts",
      "handler_parameters": {
        "discovery": {
          "mode": "staged_worktrees",
          "worktree_marker": ".git",
          "worktree_max_depth": 2,
          "artifact_names": ["build"],
          "artifact_max_depth": 8,
          "prune_at_artifact_match": true
        },
        "sub_actions": []
      },
      "roots": [{
        "path": "/var/tmp/worktrees",
        "max_depth": 2,
        "all_children": false,
        "exclude_names": []
      }],
      "name_globs": [],
      "protect_markers": ["DISK_SPACE_KEEP"],
      "disposable_markers": [],
      "sentinels": {
        "ignored": {"type": "git_ignored"},
        "untracked": {"type": "git_tracked_empty"},
        "project": {
          "type": "parent_has_dir",
          "parent_dirs_by_candidate": {
            "build": {"all_of": [], "any_of": ["*.xcodeproj", "*.xcworkspace"]}
          }
        }
      },
      "require_sentinels": ["ignored", "untracked", "project"],
      "age": {"source": "self", "min_age_hours": 72, "exclude_globs": []},
      "exact_pins": [],
      "coverage": {"min_discovered_items": 1, "min_matched_items": 1},
      "description": "ignored build directories beside a project bundle"
    }
  }
}
```

What the sentinel does not change: `git_ignored` and `git_tracked_empty` still
have to hold, as do age, protect markers, active claims, open handles, and the
apply-time recheck on the frozen path. Discovery stays inside staged worktrees.
A `build` directory with no matching bundle beside it, or with only a file or a
symlink of that name, is kept.

One sentinel carries either `parent_files_by_candidate` or
`parent_dirs_by_candidate`. To require a manifest file *and* a bundle, name two
sentinels and list both in `require_sentinels`; there is no either-or.

The same class shape covers other ignored products inside a worktree. Name the
directory and the proof beside it:

| Product | `artifact_names` | Proof beside it |
| --- | --- | --- |
| Xcode SYMROOT | `build` | `parent_has_dir`: `*.xcodeproj` or `*.xcworkspace` |
| Project-local DerivedData | `DerivedData` | `parent_has_dir`: `*.xcodeproj` or `*.xcworkspace` |
| SwiftPM | `.build` | `parent_has_file`: `Package.swift` |
| Project-local Go build cache | `.gocache` | `parent_has_file`: `go.mod` |

Keep `eligibility: "review"` to observe: `storage preview` shows a row for each
candidate, and neither `storage plan` nor `storage auto` acts on a review class
unless a person acknowledges the exact candidate. Only an explicit change to `auto`
in the reviewed prescription opts in to unattended removal. Add `active_claim`
where agents share the worktrees, so a claimed worktree keeps its products.

Known limit: this class cannot yet share a root with another staged
`worktree_artifacts` class, even with mutual literal `exclude_names`. Config
validation rejects the pair as `config_cross_class_root_overlap`, because the
only provable subtree partition between two staged artifact classes today is
the required `enclosing_container_has_file` shape in
[storage-compiler-output-enclosing-container.md](storage-compiler-output-enclosing-container.md).
Do not widen roots or move `build` into a manifest class to work around it.

Retune coverage floors against a real inventory of `build` matches before
promoting `eligibility` from `review` to `auto` on a host.
