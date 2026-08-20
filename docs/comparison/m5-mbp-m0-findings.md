# m5-mbp M0 comparison — findings, 2026-08-20T05:28Z

Bundle: `m5-mbp-m0-20260820T052808Z.bundle.json` (conforms to
`hostctl/comparison-bundle/1.0`, `complete: true`; raw output in the sibling
`.raw/` directory). Recipe: `m5-mbp-m0.recipe.json`. Incumbent: `macctl cleanup
status --json`.

This replaces `docs/M0-dogfood-m5.md` as evidence. That record was a careful
prose account of a real run, which is exactly what PLAN.md's preamble says a
bundle must not be: it read values off a terminal, compared them by eye at GiB
precision, and could not be re-checked by anyone who was not there.

## Where the two agree

| field | hostctl | macctl | finding |
|---|---|---|---|
| container reference | `disk3` | `disk3` | equal |
| total bytes | 1 995 165 736 960 | 1 995 165 736 960 | equal |
| free bytes | 1 007 096 066 048 | 1 007 096 049 664 | within tolerance |
| used bytes | 988 069 670 912 | 988 069 687 296 | within tolerance |
| volume count | 7 | 7 | equal |

Free and used differ by 16 384 bytes — four APFS allocation units — against a
tolerance of 2 096 356 fixed before the run from a ten-sample calibration
(`m5-mbp-free-space-calibration.tsv`). Total capacity is byte-identical, and was
byte-identical in all ten calibration samples too. The prose record could only
say "Δ 0.04 GiB"; this says 16 384.

Volume membership is compared as a **count**, not a set, and the bundle records
both collections so that limit is visible: hostctl names them `disk3s1`…`disk3s7`
and macctl names them `Data`, `Ephemeral`, `Macintosh HD`, `Preboot`, `Recovery`,
`Update`, `VM`. Comparing those as sets would manufacture a disagreement out of
naming. Seven and seven is the whole claim being made.

## Where they disagree, on purpose

`growth_bytes_per_hour` is `unequal`, and should be.

hostctl reported 5 684 777 746 B/h from a **1.28-second** window, labelled
`short_noisy`. macctl reported 0.08 GiB/h, which the recipe converts to
85 899 346 B/h under a stated basis. Neither number is a real growth rate for
this container; both are two close free-space samples differenced. The
difference between them is what happens when noise is divided by a small window.

This reproduces the finding of the earlier prose record, which watched macctl
report 193.7, 300.5, 315.2, 343.4 and 356.5 GiB/hour on a 1.8 TiB container
within one session. hostctl's disagreement here is not a defect to fix toward
parity: it carries the window and the quality label so a consumer can refuse to
act on a measurement this thin, and `doctor` may not present a threshold
crossing from such a window as measured fact. The tolerance is deliberately 0,
so the disagreement is recorded rather than dissolved into an agreeing band that
would have to be billions of bytes wide to hide it.

## What macctl does not publish

`warn_free_bytes` and `critical_free_bytes` are `unavailable_incumbent`:
`macctl cleanup status --json` has no such members. The fields are declared in
the recipe anyway, precisely so the gap appears as a recorded omission with
hostctl's own reading beside it rather than as a field nobody thought to compare.

They do agree, by hand: macctl's human-readable output says "warning: below 300
GiB" and "critical: below 150 GiB", and hostctl reports 322 122 547 200 and
161 061 273 600, which are 300 and 150 GiB exactly. That human output is captured
as an evidence item so its digest is in the bundle — but it was read by a person,
which is the standard this exercise exists to stop relying on. Machine-comparing
thresholds needs macctl to publish them in `--json`.

This is also the first M0 run where hostctl had a prescription on m5 at all. The
earlier record could not test thresholds because `config.state` was `absent` and
hostctl correctly refused to invent defaults; here the state is `ready`.

## Zero-mutation evidence

Before and after digests are equal for the Ephemeral volume root, for
`~/machine-config` (macctl's own desired-state repo), and for the user launchd
domain. They differ for the process table, `df`, and macctl's own status text —
all three are live readings of a machine in use, and equality there would be the
surprising result.

## Provenance caveats, stated rather than glossed

- **The recipe reads as untracked.** The bundle note says "recipe git state: NOT
  TRACKED", because the recorder ran from `/tmp/hostctl-m0` on m5, which is not a
  git checkout. The recipe's recorded sha256 is
  `237fa7b3488d01a47b75f857ae642fb2ab1e899ee58abd47ad62ab295a2112a3`, and the
  copy committed here has that same digest, so "fixed before the run" is still
  checkable — via the digest rather than via the note.
- **`config.commit` is null.** m5 has no checkout of the config repo, so the
  prescription was copied to a temp directory for the run. `content_digest`
  (`sha256:82e2d681…`) still pins exactly which prescription was in force, and it
  is the digest of `hosts/m5-mbp/storage` in the config repo.
- **The binary digest is m5's copy.** Shipping follows PLAN.md's M0 delivery
  constraint — copy to a temp path, move into place, `codesign --force -s -`,
  never overwrite in place — and code signing changes the file, so the bundle
  records the digest of the binary that actually ran on m5 rather than the one
  built on m4. Everything shipped was removed afterwards; m5 has no hostctl
  installed and macctl remains its acting authority.

## What this bundle does and does not settle

It settles M0 criterion 1's identity, capacity, and volume-membership clauses on
m5 with checkable numbers. It does not settle the threshold clause by machine
comparison, and it records growth as a deliberate, explained disagreement rather
than parity. `complete: true` means every observation the recipe called for was
made — including the observation that macctl publishes no thresholds — not that
everything agreed.
