# Design: the managed-files class — exact documents and links

## 1. Boundary

The managed-files class describes a reviewed set of ordinary source documents
and the exact symbolic links through which a user consumes them. It does not
own package installation, credential values or loaders, repository hooks,
workspace placement, supervisor units, application state, or arbitrary
directory synchronization.

The first graduated slice is typed read only:

- `capabilities managed-files` reports source and link inspection assurance;
- `managed-files status` reports each prescribed reference state;
- `managed-files inventory` adds bounded source metadata and capability
  assurance;
- `managed-files doctor` checks exact links, exact source digests, and an
  explicit current-reference coverage floor.

There is no plan, apply, auto, templating, copy, delete, recursive traversal,
or supervisor surface in this slice.

## 2. Independent implementations

`managed-files/darwin-posix` and `managed-files/linux-posix` use their
platforms' local filesystem authority. Both inspect with `lstat`, never follow
the target link, and read only a prescribed regular source document. The
platform adapters remain distinct because home-directory layout, identity
evidence, permission behavior, and later atomic replacement primitives are
host properties rather than a portable fiction.

A source authority is an explicitly prescribed absolute directory root. A
reference selects one safe relative path beneath that root and pins the source
document's SHA-256. Config never names an executable and hostctl never searches
for a repository it recognises.

## 3. Independent prescription

`managed-files/managed-files.json` uses schema version `1.0` and carries its
own host binding and validity window.

```json
{
  "schema_version": "1.0",
  "host_id": "linux:0123456789abcdef0123456789abcdef",
  "reviewed_at": "2026-08-24T00:00:00Z",
  "valid_until": "2027-08-24T00:00:00Z",
  "authorities": {
    "host-documents": {
      "kind": "directory",
      "root": "/srv/host-documents"
    }
  },
  "references": {
    "interactive-shell": {
      "source": {
        "authority": "host-documents",
        "path": "shell/interactive.rc",
        "kind": "regular_file",
        "sha256": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
        "max_bytes": 65536
      },
      "target": {
        "path": "/home/example/.interactive.rc",
        "kind": "symlink",
        "link_style": "absolute"
      },
      "expect": "current",
      "description": "Interactive shell configuration"
    }
  },
  "coverage": {"min_current": 1}
}
```

Logical reference names are stable desired-state identity. Authority and target
paths are host facts and therefore belong only in the per-host prescription.
Source content remains in its existing reviewed document authority; hostctl
does not copy that repository into its config source or onto another host. The
prescription owns the mapping and exact digest, so there is still one
desired-state store for this class.

V1 permits only regular-file sources, symbolic-link targets, absolute link
text, and `expect: current`. Directory links require a separately specified
tree identity and traversal contract and are not silently treated as files.

## 4. Safe path and source identity

The strict loader rejects:

- a non-absolute authority root or target;
- `.` or `..`, empty components, NUL, control characters, or an absolute source
  path;
- a source path whose lexical join escapes its authority root;
- duplicate target paths; one reviewed source may deliberately feed more than
  one independently named target;
- a malformed digest, zero or excessive `max_bytes`, an invalid coverage
  floor, host mismatch, expired prescription, or unknown field.

At observation time the adapter:

1. `lstat`s the authority root and requires a real directory, not a symlink;
2. walks each prescribed source path component with `lstat`, refusing any
   symlink or non-directory component it observes;
3. opens only the final prescribed regular file through a root-confined
   `os.Root`, bounded by `max_bytes`; root confinement prevents an adversarial
   rename from escaping the authority even though the filesystem can race an
   earlier observation;
4. compares its identity before and after the read and refuses a raced source;
5. computes SHA-256 in process and emits only the digest and byte count;
6. `lstat`s the target and, if it is a symlink, reads link text without
   resolving it.

No source or target content is emitted. A permission error, identity race,
oversized source, or ambiguous filesystem result is indeterminate, never
absence or current state.

## 5. States and output

Each reference has one state:

- `current` — source identity and digest match, and the target is a symlink
  whose text is the exact absolute source path;
- `absent` — source is valid but the target path does not exist;
- `wrong_link` — target is a symlink with different link text;
- `collision` — target exists and is not a symlink;
- `source_missing` — the prescribed source path does not exist;
- `source_drift` — the source is readable and stable but its digest differs;
- `indeterminate` — the adapter could not prove one of the above states.

Status and inventory sort by logical reference and always emit a non-null
source metadata object. Doctor emits typed findings for every state other than
`current` and when current count is below `coverage.min_current`.

## 6. Capabilities and assurance

The read slice has two capabilities.

`managed_file_list` baseline constraints:

- `enumeration_scope`: `prescribed_references`;
- `source_authority`: `local_directory`;
- `network_access`: false;
- `mutation`: false.

`managed_file_status` baseline constraints:

- `source_identity`: `regular_file_sha256`;
- `target_identity`: `lstat_and_readlink_text`;
- `source_confinement`: `os_root_no_escape`;
- `observed_symlinks`: `refused`;
- `race_detection`: `source_identity_before_after`;
- `network_access`: false;
- `mutation`: false.

The capability is unavailable when the platform has no adapter. Individual
authority or reference failures remain typed reference states and cannot be
used to claim healthy coverage.

## 7. Graduation and later mutation

Before mutation is designed:

1. Commit a headed-Darwin recipe comparing every migrated incumbent file-link
   name and state with direct source digest plus `lstat`/`readlink` evidence.
2. Commit a headless-Linux recipe comparing the same contract against a
   fixture document authority and filesystem links.
3. Prove the real binary read commands mutate no source, target, parent,
   config, runtime, process, or network state.
4. Explain every omitted incumbent mapping and every disagreement.

A later mutation milestone must add a pre-provisioned class lock, frozen plan,
non-symlink collision refusal, parent ownership and mode gates, atomic symlink
installation, per-target precondition revalidation, a durable receipt, exact
reversal to the prior absence or link text, and a real exercised reverse/forward
window. It may not acquire ownership of credential loaders, hooks, workspace
links, or supervisor units merely because those objects are also filesystem
entries.
