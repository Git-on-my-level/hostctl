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
6. `lstat`s the symlink target path and, if it finds a symlink, reads the link
   text without resolving it;
7. for an absent symlink target, `lstat`s the immediate parent. If that returns
   `ENOENT`, it checks ancestor directories to identify the first unresolvable
   component.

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
Planning defers source drift and missing sources per reference. Non-symlink
collisions and indeterminate observations refuse only the affected reference,
subject to the parent safety check. If a target `lstat` failed, an immediate
parent that is a symlink, is another non-directory, is owned by a different
uid than the effective uid, or permits group or world writes refuses the whole
plan. An `ENOTDIR` lookup error also refuses the whole plan because it
identifies a non-directory ancestor in the parent path. A parent inspection
failure such as `EACCES`, `ELOOP` or `EIO` leaves that target indeterminate
and refuses only that reference.

For an absent symlink target, `ENOENT` from the immediate parent's `lstat`
records a per-reference `parent_missing` refusal. Its `parent_path` carries
the first unresolvable ancestor from the observation and falls back to the
immediate parent if planning first detects the missing parent. Any other
parent failure for an absent target refuses the whole plan. An unsafe or
uninspectable parent also refuses the whole plan for a
`wrong_link` target. Other states that prevent a trustworthy artifact still
refuse the whole plan. The plan digests each refusal's name, target path,
state and any `parent_path`. Refusals count as deferred, safe siblings still
plan, and the plan exits partial (`3`). A plan expires after 15 minutes.

Status and inventory report the first unresolvable ancestor in
`observation.parent_path` when an absent symlink's immediate parent returns
`ENOENT`. Doctor uses that same path in its critical
`managed_file_parent_missing` finding. The host provisioning authority must
resolve the named ancestor and provision the immediate parent before the link
can be applied.

`managed-files apply --plan PATH` accepts only the complete canonical artifact.
Immediately before acting it takes the pre-provisioned exclusive class lock,
revalidates the config and exact source SHA-256, opens the planned parent as an
`os.Root`, rechecks its frozen identity, and rechecks exact prior absence or
symlink identity and text. It creates a new symlink under a random unused name
inside that already-open parent and renames it atomically over the target.
Recorded refusals remain untouched and make forward apply, including its dry
run, partial rather than successful.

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

1. Opens `/`, then each ancestor with `openat(O_DIRECTORY|O_NOFOLLOW)`
   relative to the previous directory it checked. It runs `fstat` and the ACL
   check on each open descriptor. Each ancestor must be a real directory owned
   by uid 0 or the expected owner, writable by neither group nor world, and
   with no ACL grant (below). The first failure is recorded as `unsafe_parent`
   with `unsafe_reason`: `symlink`, `not_directory`, `owner`,
   `group_or_world_write` or `acl`. A missing ancestor is `missing`, not
   unsafe. A symlinked or non-directory ancestor stops the walk, and the
   target is then not inspected at all.
2. Runs `fstatat(AT_SYMLINK_NOFOLLOW)` on the target, relative to its pinned
   parent, and records type, owner uid and mode bits.
3. Reads the target's ACL relative to the pinned parent without following it
   or opening it, so an unreadable file's ACL is still known.
4. For a regular file within `max_bytes`, runs `openat(O_NOFOLLOW|O_NONBLOCK)`
   relative to the pinned parent. The opened inode must be the one `fstatat`
   saw. The adapter hashes it and rechecks identity and size after the read. A
   larger file differs without being read. A permission denial is
   `content_state: "unreadable"`.
5. Runs `lstat` again on every ancestor path and on the target path. Each must
   still name the inode that was checked, or the observation is
   `indeterminate` (`target_parent_raced` or
   `target_identity_raced_after_read`).

ACLs: on Darwin, mode bits do not bound ACLs. The adapter reads
`ATTR_CMN_EXTENDED_SECURITY` (the kernel's `kauth_filesec`) with
`getattrlist`/`fgetattrlist` and `FSOPT_NOFOLLOW`, with no cgo and no
privilege. Any allow entry granting a principal other than the root user any of
these rights is unsafe:

- write/add_file, append/add_subdirectory, delete or delete_child;
- writeattr, writeextattr or writesecurity;
- chown;
- generic all or generic write.

Deny entries only restrict access and are ignored. Inherit-only entries are
counted, deliberately strictly. Groups, including wheel and admin, are not
exempt: hostctl does not resolve group membership, so a write grant to a
group is unsafe. A reply that does not decode exactly makes the observation
`indeterminate` (`target_acl_unreadable` or `target_parent_acl_unreadable`).
It is never read as "no ACL". On Linux, a POSIX access ACL's mask is the group
permission bits, which the gate already requires to carry no write, so every
named entry is bounded. `acl_state` reports `bounded_by_mode_mask` there.

The single state is chosen by severity: `absent`, `collision` (exists but is
not a regular file, including a symlink), `wrong_owner`, `unsafe_acl`,
`unsafe_parent`, `wrong_mode`, `stale_copy`, else `current`. `copy.mismatches`
lists every attribute that differed (`type`, `owner`, `acl`, `parent`, `mode`,
`content`), so one state never hides a second drift. In particular, an absent
target behind an unsafe ancestor stays `absent` but carries the `parent`
mismatch and `unsafe_parent`, which doctor evidence and the plan's
`privileged_install_required` entry both report. Unreadable bytes with no
other drift are `indeterminate` (`target_unreadable`). They are never
`current`.

`doctor` raises `managed_file_copy_absent`, `managed_file_copy_wrong_type`,
`managed_file_copy_wrong_owner`, `managed_file_copy_unsafe_acl`,
`managed_file_copy_unsafe_parent`,
`managed_file_copy_wrong_mode` or `managed_file_copy_stale`. Each finding
carries the target path, the mismatches, `unsafe_parent`, `unsafe_reason`,
`acl_state` and `install_authority: "privileged_external"`. Every one has the same remediation: rerun the reviewed
privileged installer from the current source. Current copies count toward
`coverage.min_current`.

`plan` and `apply` treat these targets as verify-only. §12A forbids the class
from copying content, and hostctl must not acquire privilege. So a drifted copy
is counted in `deferred_count` and listed in the plan's
`privileged_install_required` array (omitted when empty, so plans without
copies keep their canonical bytes). The envelope then carries the warning
`managed_file_privileged_install_required`. An indeterminate copy is recorded
in `refusals` and counted deferred, as an indeterminate symlink reference is,
so a safe sibling still plans. Apply refuses any plan action that names a
verify-only reference before it takes the exclusive lock.

Capability assurance is additive. `managed_file_status` gains:

- `copy_target_identity` (`pinned_openat_chain_owner_mode_acl_and_nofollow_sha256`);
- `copy_acl_inspection` (`darwin_getattrlist_extended_security_nofollow` or
  `posix_acl_bounded_by_group_mode_mask`);
- `copy_observation_window` (`point_in_time_pinned_chain_rechecked_after_read`);
- `copy_privilege` (`unprivileged_read_only`). `managed_file_plan` gains
`copy_target_policy` (`verify_only_deferred_to_privileged_install_authority`).
`managed_file_apply` gains `copy_target_writes` (`never`).

What this does not prove: the check is a point-in-time observation by an
unprivileged reader. A swap during the observation is caught by the pinned walk
and the final re-check, but a change after it returns is not seen. It cannot
see a root process that rewrites the file and restores it between
observations. On Linux it does not read the ACL xattr itself, and it does not
consider mechanisms outside owner, mode bits and ACLs, such as Linux
capabilities or security modules. It also does not establish that the running
daemon loaded these bytes; the services class reports only supervisor state.
