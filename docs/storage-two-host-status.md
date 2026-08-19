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
healthy=True  worktree-artifacts disc=3 match=3  scratch-tmp disc=8690 vanished=0
```

m5-mbp:

```
healthy=True
labelled-trash   disc=8858    match=0      allow_no_matches honoured
os-temp-omi      disc=178259  match=15520  elig=15329  plan truncated at 500
xcode-derived    disc=150     match=150    elig=41     review, not auto-planned
```

Planning reports truncation explicitly — `limits: {limited: true, reason:
max_items}` and `truncated: true, reasons: [max_items]` — rather than presenting
500 of 15,329 as a complete plan.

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
3. `discovered` counted every traversed path — 855,279 on m4-air — making the
   coverage floor decorative. It now counts discovery candidates, and reads 3.
4. A vanished entry marked a whole class `indeterminate`, so doctor flipped
   between healthy and critical over `TMPDIR`. Races are counted as `vanished`;
   genuine probe failures still fail closed.
5. A 58 GiB/hour threshold crossing from a 1.15-second sample was raised at
   warning severity. Short windows now report informationally.

## Known gaps

- **No `apply`.** Nothing has mutated a host. M2 remains unstarted, and the
  first mutating dogfood is m4-air by plan, not m5.
- **`doctor` and `plan` disagree on planned counts** — doctor reported
  `planned=80` for `os-temp-omi` where `plan` produced 500 truncated actions.
  Both are internally consistent but the two paths should agree or explain the
  difference. Not yet diagnosed.
- **Gap 8 unimplemented**: consecutive ineffective-reclaim streaks need durable
  state this design deliberately does not have; reported `unavailable`.
- **No Linux adapter.** The contract is still Darwin-proven only.
- **Coverage floors are placeholders** on m4-air (`min_matched_items: 1`). Real
  floors need a period of observation to set honestly.
