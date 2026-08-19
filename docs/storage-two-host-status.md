# Storage on two hosts — status, 2026-08-19

The v1 storage class is now expressed and evaluated on both reference hosts from
one implementation and two separate prescriptions.

## What each host proves

| | m4-air | m5-mbp |
|---|---|---|
| incumbent | five-tier reaper set | `macctl cleanup` |
| marker polarity | `DISK_SPACE_KEEP` (protect) | `.macctl-disposable` (disposable) |
| discovery | staged worktree + artifact-by-name | bounded roots |
| sentinels | `git_ignored`, `git_tracked_empty`, `parent_has_file` | none |
| age source | `self`, `recursive`, `recursive_excluding` | `self`, `recursive` |
| retention | keep-5 above a 100 MiB floor | none |
| coverage | positive matched floors | `allow_no_matches` with reason + expiry |

Both polarities, all three age sources, both discovery modes, rank retention,
exact pins, and the expiring no-match exception are exercised by a real
prescription rather than a fixture. That was the point of doing the second host
before freezing the schema.

## Live results

m4-air, three consecutive runs, stable:

```
healthy=True  worktree-artifacts discovered_candidates=3 matched_candidates=3
scratch-tmp discovered_candidates=8690 vanished_candidates=0
```

m5-mbp:

```
healthy=True
labelled-trash   discovered_candidates=8858    matched_candidates=0      allow_no_matches honoured
os-temp-omi      discovered_candidates=178259  matched_candidates=15520  eligible_candidates=15329  plan truncated at 500 actions
xcode-derived    discovered_candidates=150     matched_candidates=150    eligible_candidates=41     review, not auto-planned
```

Planning reports truncation explicitly — `limits: {limited: true, reason:
max_action_items}` and `truncated: true, reasons: [max_action_items]` — rather
than presenting 500 actions as a complete plan.

## Zero mutation, both hosts

| Probe | m4-air | m5-mbp |
|---|---|---|
| config repo HEAD / status | unchanged | unchanged |
| volume listing digest | unchanged | `c4f3135…` → `c4f3135…` |
| hostctl paths created | none | none |
| incumbent still authoritative | reapers untouched | `macctl` untouched |

m5's launchd count moved 548 → 546 during the window. `hostctl` creates no
launchd units and no hostctl path exists afterwards, so this is ordinary
per-session agent churn on a laptop in use, not an effect of this run. Recorded
rather than omitted.

## What dogfooding found that fixtures did not

1. Root APFS container selection used plist `MountPoint`, which macOS 26.6 never
   populates, and `/` is a sealed snapshot device. Failed on every real Mac.
2. `config.state = malformed` discarded its reason entirely. Diagnosing one bad
   prescription needed source reading, a throwaway test, and bisection. Configs
   now carry structured diagnostics with code, pointer, and value.
3. `discovered_candidates` once counted every traversed path — 855,279 on
   m4-air — making the coverage floor decorative. It now counts discovery
   candidates, and reads 3.
4. A vanished entry marked a whole class `indeterminate`, so doctor flipped
   between healthy and critical over `TMPDIR`. Races are counted as
   `vanished_candidates`; genuine probe failures still fail closed.
5. A 58 GiB/hour threshold crossing from a 1.15-second sample was raised at
   warning severity. Short windows now report informationally.

## Known gaps

- **No `apply`.** Nothing has mutated a host. M2 remains unstarted, and the
  first mutating dogfood is m4-air by plan, not m5.
- **Doctor/plan action-count disagreement (since fixed).** The old doctor row
  represented 80 candidate roots while plan produced 500 truncated actions.
  Current output reports both `planned_candidates` and `planned_actions`, and
  both verbs share the plan artifact projection.
- **Gap 8 unimplemented**: consecutive ineffective-reclaim streaks need durable
  state this design deliberately does not have; reported `unavailable`.
- **No Linux adapter.** The contract is still Darwin-proven only.
- **Coverage floors are placeholders** on m4-air (`min_matched_items: 1`). Real
  floors need a period of observation to set honestly.

---

# Update — three hosts, 2026-08-19

## Linux pilot: pve1 (Debian 13, x86_64, ext4 on LVM)

`storage/linux-fs` runs the same read-only slice as Darwin. Platform difference
appears only as adapter id and capability constraints; grammar, envelope, exit
codes, config states, doctor, coverage, and plan machinery are shared.

The pilot justified itself immediately. On pve1 the **filesystem** has 73.4 GiB
free while its **LVM volume group** has 8.5 GB. A tool reading only `statfs`
would report a comfortable host; the root logical volume cannot actually grow
past the VG. `backing_pool` now carries `{kind: lvm_volume_group, reference:
pve, ...}` beside the APFS container case, so the distinction is in the contract
rather than in a Mac-shaped assumption.

Capability honesty held under a real filesystem: `clone_backed_copy` is
`unavailable` with reason `filesystem_does_not_support_reflink` on ext4, and
every constraint carries `basis` (probe or implementation) and `evidence_kind`
(direct or guarantee). Finding `/usr/sbin/zfs` on the box is explicitly not
treated as evidence that an ext4 root is ZFS.

Building the Linux adapter before freezing v1 replaced the Darwin-only container
result with a typed `capacity` plus optional `backing_pool`. That generalisation
would have been a breaking change a month later.

## doctor and plan now agree by construction

Root cause was a unit mismatch, not duplicated logic: both already called
`storageplan.Build`, but the per-class counter incremented once per candidate
root while the artifact counted literal filesystem actions. Verified on m4-air
with the configured action-item limit forced to 25 — doctor's per-class
`planned_actions`, their sum, plan's action count, and
`limits.planned_action_items` all read 25 with truncation reported.

## Zero mutation, three hosts

| Probe | m4-air | m5-mbp | pve1 |
|---|---|---|---|
| config repo / `/etc` digest | unchanged | unchanged | identical |
| service units | — | 548→546 (session churn) | 239→239 |
| hostctl paths created | none | none | none |
| incumbent authority | reapers untouched | `macctl` untouched | n/a |

## Known gaps

- **Count units are now explicit.** On pve1,
  `eligible_candidates=5`, `planned_candidates=5`, and `planned_actions=10`
  shows directly that five `systemd-private-*` directories expand to ten
  post-order actions. The plan artifact uses the same per-class names, while
  its limits use `max_action_items`, `max_action_bytes`,
  `planned_action_items`, and `planned_action_bytes`.
- The pve1 prescription written for this pilot targets live
  `systemd-private-*` service directories under `/var/tmp`. It was `review`
  eligibility and there is no `apply`, so nothing was at risk — but it is a
  reminder that a plausible TTL prescription can be wrong, and that `review`
  and the absent `apply` are load-bearing.
- Still no `apply` anywhere. Gap 8 still `unavailable`. Coverage floors on
  m4-air are still placeholders.
