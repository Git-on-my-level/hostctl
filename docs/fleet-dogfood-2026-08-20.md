# Fleet dogfood — all three hosts, 2026-08-20

One binary lineage, three hosts, read-only plus `storage apply --dry-run`.
Nothing was mutated on any host and nothing remains installed on any of them.

| | m4-air | m5-mbp | pve1 |
|---|---|---|---|
| platform | macOS, APFS | macOS, APFS | Debian 13, ext4 on LVM |
| adapter | `storage/darwin-apfs` | `storage/darwin-apfs` | `storage/linux-fs` |
| host id basis | `ioreg-IOPlatformUUID-v1` | `ioreg-IOPlatformUUID-v1` | `etc-machine-id-v1` |
| config state | ready | ready | ready |
| read-only surface | 8/8 exit 0 | 8/8 exit 0 | 8/8 exit 0 |
| doctor | unhealthy (below warn) | healthy | healthy |
| apply dry run | ran | ran | ran |
| incumbent | five reapers | `macctl` | none |

`m4-air` reports `storage_warn_free_space` because free space is 100.3 GiB
against a 120 GiB warn threshold. That is the prescription working, not a
defect.

## What the dry run says on each host

Every host answers `would_proceed: false`, and for the same two reasons:

```
blockers: ["class_apply_unavailable", "class_lock_not_provisioned"]
```

Mutating apply is not implemented, and the class lock inode is not provisioned
because hostctl is not installed anywhere — it was run from a temporary path.
Both are correct refusals, and both are now visible in one field instead of
having to be inferred by joining three.

m5's full-prescription plan adds a third blocker, `plan_truncated`: its
`os-temp-omi` class has 14 844 eligible candidates against a 500-item budget, so
the plan is a bounded sample. SPEC is explicit that a truncated plan is useful
for review and is not authorisation to mutate, and the dry run refuses it on a
real host rather than in a test.

## Verified refusals, on live filesystems

Against a 12-action plan on m4-air with real files:

| provocation | decision |
|---|---|
| planned file removed beforehand | `already_absent` — idempotent, not an error |
| file replaced by a new inode at the same path | `skip_gate`, both inodes named |
| directory replaced by a symlink to `/etc/passwd` | `skip_gate` — refused on identity, not followed |
| child unreadable because its parent became a symlink | `indeterminate`, not `already_absent` |
| action path rewritten to `/etc/passwd` | `plan_digest_mismatch` |
| plan from another host | `plan_host_mismatch` + digest mismatch |
| expired plan | `plan_expired` + digest mismatch |
| plan file absent | exit 4, `apply_plan_unreadable` |

The symlink case is the one worth keeping: a cleanup tool that resolves paths
rather than identities is how `/etc/passwd` gets deleted. hostctl compares the
device and inode it planned against and declines.

The last three show refusals arriving as a set. An operator repairing a stale
environment sees every reason at once rather than one per run.

## Zero mutation

Three consecutive dry runs over the 12-action plan left the target tree
byte-identical by inode, size, mtime and mode; the prescription unchanged; and
hostctl's own runtime directory still non-existent — it never created the lock
or journal it reported on.

On m5 and pve1 afterwards: no `/etc/hostctl`, no `~/.hostctl`, no
`~/Library/Application Support/hostctl`, no `/root/.local/share/hostctl`, no
`/var/lib/hostctl`. pve1's `/var/tmp` still holds exactly its five
`systemd-private-*` directories. Everything shipped to both hosts was removed.

## What is now gated rather than asserted

`make ci` runs the whole suite inside a Linux container as well as on Darwin.
That is M0L criterion 1, and running it the first time found a fixture that
committed using the developer's ambient git identity — green on this Mac,
impossible anywhere else.

## Read this before enabling apply anywhere

Two prescription-level findings, neither of which is a hostctl defect and both
of which would become one the moment apply exists:

- **pve1**: every candidate `var-tmp-aged` matches is a `systemd-private-*`
  directory belonging to a running service, `corosync` among them. They pass the
  168-hour age gate because those services have been up for 47 days. The only
  gate retaining them is `eligibility: review`. See `docs/m0l-pve1.md`.
- **m4-air**: `artifact_names` declares three of the six names the incumbent
  tier-1 reaper matches, so hostctl is blind to `desktop/macos/build` — the exact
  path shape behind the original 2-of-76 incident, and invisible to a coverage
  floor of 1. See `m4-air-m1-findings.md`, kept with this host's comparison
  evidence in its private config repository.
