# m4-air M1 comparison — findings, 2026-08-20T05:08Z

Bundle: `m4-air-m1-20260820T050806Z.bundle.json` (conforms to
`hostctl/comparison-bundle/1.0`; raw output in the sibling `.raw/` directory,
one file per digest). Recipe: `m4-air-m1.recipe.json`, tracked and clean in git
at record time. `complete: false` — see the last section.

This is the first comparison of hostctl against the m4-air incumbent that was
recorded rather than narrated.

## The finding that matters: the prescription's selector is narrower than the incumbent's

| | hostctl | incumbent (tier 1) |
|---|---|---|
| discovered | 9 | 10 |
| eligible | 0 | 0 |

One artifact directory the incumbent evaluates, hostctl never sees:

```
/Volumes/scratch/worktrees/omi/proactivity-mechanics/desktop/macos/build
```

The cause is in the prescription, not in hostctl's code. `reap_worktree_artifacts.py`
matches six artifact directory names — `.build`, `build`, `.dart_tool`,
`node_modules`, `DerivedData`, `Pods` — while
`hosts/m4-air/storage/ephemeral.json` declares three: `.build`, `node_modules`,
`.dart_tool`. Replaying both selectors over the same 94 worktrees reproduces
the difference exactly, and it is the whole of it: no path is hostctl-only.

The omitted name is the one with history. The incumbent's own source says why it
stopped matching on exact paths:

> the old exact-path allowlist silently went stale when the macOS build output
> moved from `desktop/macos/Desktop/.build` to `desktop/macos/build`: on
> 2026-08-18 it matched 2 of the 76 artifact directories actually present

`desktop/macos/build` is precisely the path shape hostctl is currently blind to.
The prescription reproduces a narrower form of the 2-of-76 incident that this
repository was built in response to — and reproduces it in the direction the
coverage floors cannot see, because `min_discovered_items: 1` and
`min_matched_items: 1` are both satisfied by the nine it does find.

Nothing was at risk from it today: hostctl has no `apply`, and both
implementations found zero *eligible* artifacts in this window. It is a
selector-honesty defect, which is the defect class this milestone exists to
catch before mutation is earned.

Suggested fix, for the config repo rather than this one: add `build`,
`DerivedData`, and `Pods` to `artifact_names`, and re-record. `build` needs
thought about its sentinel — the incumbent requires no extra parent sentinel for
it, resting on git-ignored plus tracked-empty, whereas the prescription's
`manifest` sentinel maps parent files per candidate name and has no entry for
`build`.

## dev-bundles agrees exactly

23 discovered on both sides, 0 eligible on both, and both enumerations complete
and empty. The incumbent's skip tally (`live-process=1`, `recent=4`,
`stub-not-old-enough=18`) accounts for all 23, and hostctl retains the same 23
for its own reasons. This is the class where the two implementations are, on
this evidence, saying the same thing.

## scratch-tmp is indeterminate, and that is the useful answer

Every scratch-tmp field is `indeterminate`. The class moved underneath the
harness while it was being measured: between the plan taken before the incumbent
ran and the plan taken after, `discovered_count` went 7011 → 7004 and
`eligible_count` went 79 → 82, with named paths appearing and disappearing.

That is not a harness failure. It is a measurement of the class, and it is
direct evidence for the decision already recorded in PLAN.md's revised M2
section: `scratch-tmp` is this machine's `TMPDIR`, it is hot, and it is the
wrong first mutating class. Any bundle that reported a stable verdict for it
would have been reporting the first of two disagreeing observations.

It also means the incumbent's own numbers for this class cannot be compared
today, independently of stability: tier 3 names at most 40 of its eligible
entries at any flag setting, and hostctl's plan truncates at
`max_action_items: 500`. Both caps are recorded in the bundle rather than
papered over.

## free_bytes

Within tolerance: the two readings differed by 516 096 bytes against an
88 780 816-byte tolerance fixed before the run, taken 0 s apart. The tolerance
was derived from a calibration run recorded beforehand in
`m4-air-free-space-calibration.tsv`; the bundle records the actual separation so
the arithmetic behind the tolerance can be checked rather than trusted.

## Why `complete: false`

`complete` says every required observation was recorded, not that everything
agreed. It is false here for exactly one reason, listed six times — once per
scratch-tmp field — because that class was indeterminate. The
`worktree-artifacts` disagreement does *not* make the bundle incomplete: it was
observed cleanly, and it is a finding, not a gap.

So this bundle is not M1 acceptance evidence. What it is: a recorded, checkable
statement of where hostctl and the incumbent agree, where they do not, and which
question could not be answered in this window.

## One mapping caveat

The harness compares hostctl's `matched_candidates` against the incumbent's
total evaluated set (eligible plus its skip tally), because the plan artifact
does not carry `discovered_candidates` — only `doctor` does. For
`worktree-artifacts` in this window hostctl's discovered and matched counts are
both 9, so the comparison is unambiguous here. On a class where the two differ,
this field would need reading with that in mind.
