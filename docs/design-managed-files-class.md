# Design: the managed-files class — exact documents and links

## 1. Boundary

The managed-files class describes a reviewed set of ordinary source documents
and the exact symbolic links through which a user consumes them. It does not
own package installation, credential values or loaders, repository hooks,
workspace placement, supervisor units, application state, or arbitrary
directory synchronization.

The first graduated slice was typed read only:

- `capabilities managed-files` reports source and link inspection assurance;
- `managed-files status` reports each prescribed reference state;
- `managed-files inventory` adds bounded source metadata and capability
  assurance;
- `managed-files doctor` checks exact links, exact source digests, and an
  explicit current-reference coverage floor.

The mutation graduation adds `plan`, `apply --plan`, and `reverse --plan`.
There remains no auto, templating, copy, recursive traversal, or supervisor
surface.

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

## 7. Read graduation

Before mutation is designed:

1. Commit a headed-Darwin recipe comparing every migrated incumbent file-link
   name and state with direct source digest plus `lstat`/`readlink` evidence.
2. Commit a headless-Linux recipe comparing the same contract against a
   fixture document authority and filesystem links.
3. Prove the real binary read commands mutate no source, target, parent,
   config, runtime, process, or network state.
4. Explain every omitted incumbent mapping and every disagreement.

## 8. Mutation and exact reversal

`managed-files plan` takes the pre-provisioned shared class lock and freezes the
host, config digest and commit, adapter, capability digest, source digest,
target state, target identity where present, and immediate parent identity.
Planning refuses every non-symlink collision, unsafe parent, source drift,
missing source, and indeterminate observation. A plan expires after 15 minutes.

`managed-files apply --plan PATH` accepts only the complete canonical artifact.
Immediately before acting it takes the pre-provisioned exclusive class lock,
revalidates the config and exact source SHA-256, opens the planned parent as an
`os.Root`, rechecks its frozen identity, and rechecks exact prior absence or
symlink identity and text. It creates a new symlink under a random unused name
inside that already-open parent and renames it atomically over the target.

Before each target syscall, apply durably records an owner-only `applying`
receipt state. It records `applied` only after the atomic mutation. An
interrupted intent is explicitly uncertain and blocks retries. Receipts are
bound to the canonical plan digest and are never inferred from a target that
merely looks current.

`managed-files reverse --plan PATH` requires that receipt, processes actions in
reverse order, rechecks that each target is still the exact desired link, and
restores exact prior link text or prior absence. It durably transitions through
`reversing` to `reversed`. The same frozen plan may then move from `reversed`
back to `applied`, which is the exercised reverse/forward contract.

Dry runs perform all available receipt, parent, and target checks without
creating a lock, receipt, temp link, or directory. The mutation surface does not
acquire ownership of credential loaders, hooks, workspace routing, or
supervisor units merely because those objects are filesystem entries.

## 9. Root-owned copies (verify only)

Some reviewed sources are consumed by root: a system daemon's program, its
configuration, its launchd plist. These are installed as root-owned copies
rather than symlinks, on purpose. A symlink into the user-writable config
checkout would let any process running as that user change code that runs as
root. A privileged installer from the config repository is the incumbent
authority that writes these copies. Hostctl runs unprivileged, does not
acquire root, and does not replace that installer. It can still assert that
the installed copy matches the reviewed source, which closes the gap where a
config change lands and the root copy goes stale without anyone noticing.

A reference prescribes this with:

```json
"target": {"path": "<prefix>/libexec/<name>/<file>", "kind": "root_owned_copy", "owner": "root", "mode": "0755"}
```

`link_style` is not allowed on a copy, and `owner` and `mode` are not allowed
on a symlink. `owner` must be `root`. `mode` is four octal digits with no
setuid, setgid or sticky bit and no group or world write. A world-writable
root-run file defeats the purpose, so lint refuses it.

Observation starts with the same source checks as a symlink reference. A
drifted or missing source is reported as `source_drift` or `source_missing`,
and the copy is not judged against a prescription that no longer matches its
source. Then the adapter:

1. `lstat`s every ancestor from `/` to the target's parent. Each must be a real
   directory (not a symlink), owned by uid 0 or the expected owner, and
   writable by neither group nor world. A missing ancestor is recorded as
   `missing`, not unsafe.
2. `lstat`s the target and records type, owner uid and mode bits.
3. For a regular file within `max_bytes`, opens it with `O_NOFOLLOW|O_NONBLOCK`,
   requires the opened inode to be the one `lstat` saw, hashes it, and
   rechecks identity and size after the read. A larger file differs without
   being read. A permission denial is `content_state: "unreadable"`.

The single state is chosen by severity: `absent`, `collision` (exists but is
not a regular file, including a symlink), `wrong_owner`, `unsafe_parent`,
`wrong_mode`, `stale_copy`, else `current`. `copy.mismatches` lists every
attribute that differed (`type`, `owner`, `parent`, `mode`, `content`), so one
state never hides a second drift. Unreadable bytes with no other drift are
`indeterminate` (`target_unreadable`). They are never `current`.

`doctor` raises `managed_file_copy_absent`, `managed_file_copy_wrong_type`,
`managed_file_copy_wrong_owner`, `managed_file_copy_unsafe_parent`,
`managed_file_copy_wrong_mode` or `managed_file_copy_stale`. Each finding
carries the target path, the mismatches and `install_authority:
"privileged_external"`. Every one has the same remediation: rerun the reviewed
privileged installer from the current source. Current copies count toward
`coverage.min_current`.

`plan` and `apply` treat these targets as verify-only. §12A forbids the class
from copying content, and hostctl must not acquire privilege. So a drifted copy
is counted in `deferred_count` and listed in the plan's
`privileged_install_required` array (omitted when empty, so plans without
copies keep their canonical bytes). The envelope then carries the warning
`managed_file_privileged_install_required`. An indeterminate copy refuses
the plan, as an indeterminate symlink reference does. Apply refuses any plan
action that names a verify-only reference before it takes the exclusive lock.

Capability assurance is additive. `managed_file_status` gains
`copy_target_identity` (`lstat_owner_mode_parent_chain_and_nofollow_sha256`) and
`copy_privilege` (`unprivileged_read_only`). `managed_file_plan` gains
`copy_target_policy` (`verify_only_deferred_to_privileged_install_authority`).
`managed_file_apply` gains `copy_target_writes` (`never`).

What this does not prove: the check is a point-in-time observation by an
unprivileged reader. It cannot see a root process that rewrites the file and
restores it between observations. It also does not establish that the running
daemon loaded these bytes; the services class reports only supervisor state.
