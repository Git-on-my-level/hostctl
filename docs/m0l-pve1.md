# M0L — headless Linux contract check on pve1, 2026-08-20

First run of `storage/linux-fs` on a real headless Linux host. pve1 is a
Proxmox hypervisor: Debian 13 (trixie), kernel 7.0.2-6-pve, 12 cores, root is
ext4 on a linear LVM logical volume in volume group `pve`. No GUI session, no
incumbent reclaim tool, and — per M0L — no parity claim against either Mac
incumbent. This records what the contract did on a second platform.

Binary built on m4-air (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`), shipped to
`/tmp/hostctl-m0l` with the host's prescription, run read-only, removed after.

## The host resolved itself correctly

`/etc/machine-id` is `bf65ac2adfbd4da6bd2aba031388a41f` and the prescription
declares `linux:bf65ac2adfbd4da6bd2aba031388a41f`, so `config.state` was
`ready` on the first run — the identity basis is `etc-machine-id-v1`, not a
hostname or an inferred name.

## Command surface

`version`, `context`, `capabilities storage`, `config lint`, `storage status`,
`storage inventory`, `storage doctor`, and `storage plan` all returned exit 0
with an empty stderr and a well-formed envelope. Envelope shape and command
grammar are identical to Darwin's; every platform-specific fact appears in
typed capability constraints or class results, which is M0L criterion 1's
requirement.

## What the adapter measured

| field | value |
|---|---|
| capacity kind / reference | `filesystem` / `252:1` |
| total / free | 100 861 726 720 / 78 766 141 440 |
| evidence | `proc-self-mountinfo-v1:252:1`, `statfs-root-v1` |
| backing pool | `lvm_volume_group` `pve`, 999 125 155 840 total, 8 480 882 688 free |
| pool evidence | `lvm-lvs-v1:pve`, `lvm-vgs-v1:pve` |

The two free-space numbers differ by an order of magnitude and both are
correct. The filesystem has 73 GiB free; the volume group behind it has 7.9
GiB free. For this host that gap is not a hazard — `pve-root` is a *linear* LV,
so its extents are already allocated and VG headroom does not gate writes to
it. It would be a hazard on a thin LV, and that case is handled: see below.

## Two defects this run found

**The LVM read-only control string was stale.** The adapter passes
`--config 'devices/hints="none" log/journal=0'` to `lvs` and `vgs` to stop them
writing hints or journals during a read-only probe. LVM 2.03.31 validates that
setting and rejects the integer form, wanting an array of strings. It says so on
stderr and then exits 0 with correct JSON on stdout — and the adapter reads
stdout only, so the setting had gone stale invisibly. Corrected to
`log/journal=[]`; stderr on pve1 is now silent, and a test pins the literal so
the next drift fails instead of whispering.

**Doctor rendered a headroom verdict without saying what it did not cover.**
The adapter is careful here: for an LVM *thin* pool it sets `shared_free_pool`
unknown with `probe_state: partial` rather than guessing an allocation it did
not measure. But `doctor` consumed only `free_bytes`, so on a thin-provisioned
host it could report `healthy` from the filesystem reading while the pool that
actually gates a write went unmentioned. Doctor now emits
`storage_backing_pool_unmeasured` in exactly that case. pve1 does not trigger
it, because its VG free space *is* known — the case is real and this host is
not it, which is the right way round.

## The finding that matters most for the fleet

`var-tmp-aged` matched five candidates under `/var/tmp`, all of them
`systemd-private-*` directories, all older than the class's 168-hour age gate:

```
/var/tmp/systemd-private-…-caddy.service-KClnde
/var/tmp/systemd-private-…-chrony.service-JbYQZM
/var/tmp/systemd-private-…-corosync.service-1UwdJf
/var/tmp/systemd-private-…-lm-sensors.service-UxdqGf
/var/tmp/systemd-private-…-systemd-logind.service-Z2X9j9
```

`caddy`, `chrony`, and `corosync` are all `active`. These are the private `/tmp`
trees systemd creates for `PrivateTmp=` units and removes when the unit stops.
They are old *because* the services have been up for 47 days.

Every one was retained, and `doctor`'s evidence records the reason as exactly
one thing: `eligibility_review`. No other gate rejected them. The age gate
passed them — age is the wrong question for a directory whose lifetime is the
service's lifetime. So the only thing standing between this prescription and a
plan to delete the private `/tmp` of a running cluster-communication daemon is
that the class is `eligibility: review`.

**Do not set `var-tmp-aged` to `auto` on pve1.** Not before either the
prescription excludes `systemd-private-*`, or hostctl can tell that a candidate
is in use. Today it cannot, and it says so rather than pretending: the Linux
capability projection reports `open_handle_probe` with `value: null` and
`basis: "unknown"`, and `class_plan` is `degraded` with the reason
`open_handles_are_apply_time_only_and_apply_is_unavailable`. `class_apply` is
`unavailable` / `executable: false` / `not_implemented`.

That is the fail-closed design working exactly as intended — the tool declines
to claim an assurance it does not have. It is also precisely why apply must
refuse a class whose safety depends on an assurance the projection reports as
unknown, and why that refusal needs to be proven by a dry run before any
mutation is enabled on this host.

## Zero mutation

After the full read-only surface, `/etc/hostctl`, `/root/.hostctl`,
`/root/.local/share/hostctl`, and `/var/lib/hostctl` were all still absent, and
`/var/tmp` was unchanged. Everything shipped was removed afterwards. pve1 has no
hostctl installed.

## What this settles and what it does not

Settles M0L criteria 1 and 2 for a mount with independent free space and a
shared allocation pool: the same suite now runs on Linux in CI (`make
test-linux`, folded into `make ci`), and unknown allocation, reflink, and
open-handle properties are reported degraded or unavailable with evidence
rather than inferred from the OS name.

Does not settle criterion 3's full fixture list — permission failure, symlink
traversal, disappearing mounts, and probe timeout have unit fixtures but were
not provoked against pve1 itself. It makes no parity claim, by design.
