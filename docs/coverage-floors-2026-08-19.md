# Coverage floors measured on three hosts, 2026-08-19

The second review's F2 was that live floors were placeholders of `1`, which
detect only zero. The motivating incident was 2 of 76, so a floor of 1 would
not have caught it. The delegated agent correctly refused to invent floors
without being able to run `doctor`. These are measured.

## Observed

| host | class | discovered | matched | eligible |
|---|---|---|---|---|
| m4-air | dev-bundles | 23 | 23 | 0 (all `below_floor_age` / `retained_by_rank`) |
| m4-air | scratch-tmp | 7397 | 7397 | 58 |
| m4-air | worktree-artifacts | 4 | 4 | 0 (all `age_below_minimum`) |
| m5-mbp | labelled-trash | 8858 | 0 | 0 |
| m5-mbp | os-temp-omi | 176591 | 14976 | 14766 |
| m5-mbp | xcode-derived | 150 | 150 | 0 (`review` class) |
| pve1 | var-tmp-aged | 5 | 5 | 0 |

## Floors written, and why

Floors encode a structural argument about the population, not a percentile of
one sample. One observation is not a steady state, so a floor is only written
where the population cannot legitimately be near zero.

- `dev-bundles` 5/5 — retention keeps the 5 most recent, so the population is
  bounded below by policy.
- `scratch-tmp` 10/10 — `TMPDIR` on a machine that builds software.
- `worktree-artifacts` 1/1 — **no honest floor exists.** See below.
- `os-temp-omi` discovered 1000, `allow_no_matches` retained — `/tmp` is always
  populated, but Omi output is legitimately absent when no run is active. A
  discovery floor is real here; a matched floor is not.
- `xcode-derived` 0 + `allow_no_matches` — the whole root is empty after a
  clean. A floor would be a false-alarm generator.
- `var-tmp-aged` 0 + `allow_no_matches` — often empty on an idle hypervisor.
- `labelled-trash` unchanged — matches by marker; zero matched is its normal
  resting state.

An earlier pass set hard floors on the last three and had to be reverted: the
`allow_no_matches` exceptions they replaced encoded genuine healthy-empty
states. Config validation caught this by refusing a class that carried both a
matched floor and an exception, which is the rule working as intended.

## The gap this does not close

`worktree-artifacts` is the class the 2-of-76 incident happened in, and it is
the one class that still has a decorative floor.

Its population is genuinely volatile: 76 artifact directories before the
reaping work, 4 today, because the artifacts were deleted and the remaining
builds are fresh. Any floor above 4 false-alarms now; any floor at or below 4
would not have caught the incident. `TestDirection2CatchesTwoOfSeventySixLayoutChange`
makes this explicit — detection there comes from `min_discovered_items: 60`
failing while `min_matched_items: 1` passes.

A static absolute floor is the wrong instrument for this class. The invariant
that actually held during the incident is a *ratio*: 76 discovered and 2
matched is a 97% drop-out between discovery and selection, where a healthy
run is at or near 100%. That is not expressible in the current schema.

Recommendation: add `min_matched_ratio` to the coverage contract before any
mutating dogfood of `worktree-artifacts`. Until then, that class's coverage
assertion should be read as decorative, and this document is the record that
it is known to be so rather than assumed to be working.
