# Host B M1 findings

Bundle: `m5-mbp-m1-20260821T033751Z.bundle.json`, recorded 2026-08-21.
`complete: true` — the window held, every recipe observation was recorded, and
`check-bundle` accepts it. It is valid evidence, and what it evidences is that
**M1 does not pass on Host B**.

Free space agreed within the pre-fixed tolerance (77 824 B against a 2 096 356 B
allowance, readings 0 s apart), and structural quiescence held with identical
before/after inventory digests. Everything else below is a disagreement.

## 1. The harness compares action paths against candidate paths

**This is a defect in the harness, and it invalidates three of the four
per-class path assertions.**

`hostctlCandidateSet` in `internal/comparison/record.go` builds its path set
from `plan.Actions`. Actions are the deepest-first *expansion* of a candidate,
so a directory candidate contributes itself and every descendant. The incumbent
parsers yield *candidate* paths — the top-level targets the incumbent named.

The comparison therefore holds two different populations against each other.
Observed directly in this bundle: hostctl's action list contains
`…/omi-on-depcheck.app` and `…/omi-on-depcheck.app/Contents`, where only the
first is a candidate.

Consequence: `candidate_paths`, `incumbent_paths_covered`, and
`hostctl_only_paths` cannot be read as evidence for any class whose candidates
are directories, in this bundle or in any earlier one. The 302 reported
"hostctl-only" paths are contaminated by expansion and the real figure is
unknown until the harness is fixed.

Fix: compare candidate roots to candidate roots. The plan must expose which
action paths are candidate roots — which the candidate-identity field being
added for candidate-atomic gating will supply, so the two changes share a
dependency and should land in that order.

## 2. `os-temp-omi`: hostctl has no size-floor selection gate

hostctl matched 14 748 candidates against the incumbent's 2 955.

Part of the gap is a vocabulary gap. The incumbent's prescription carries a
minimum-size selector; `hostctl`'s Selection vocabulary has no equivalent, so
`hostctl` matches entries the incumbent never considers. Directly visible in the
action list: several sub-megabyte log and JSON files at the root of the temp
directory, matched by hostctl and absent from the incumbent's enumeration.

`retention.size_floor_mib` is **not** this. It modifies how long small items must
age before they are eligible; it does not remove them from Selection. A
`min_size_bytes` Selection member is required, and like `exclude_globs` it is
additive and therefore minor under §10.5.

The remainder of the 14 748 versus 2 955 gap is not yet explained and must not
be assumed to be the same cause. It is large enough to be a second, independent
finding and is the first thing to investigate after the harness fix, because
finding 1 makes the path evidence unusable for narrowing it.

## 3. `xcode-derived`: hostctl reports zero eligible where the incumbent reports 149

hostctl discovered 155 to the incumbent's 149 and found **none** eligible.

Cause: hostctl's prescription sets `age.source: recursive` where the incumbent
gates on the directory's own timestamp. A build-output directory that any recent
build wrote into has a recent newest-descendant mtime, so a 72-hour recursive
gate retains every entry, permanently, on any machine that still builds.

This is `hostctl` being *stricter*, which is the safe direction, but a class
that structurally can never fire is not a working class — it is
`ineffective_reclaim` waiting to be observed, and it is the 2-of-76 shape with
the arithmetic inverted. The prescription must either gate on the candidate's
own timestamp and rely on the open-handle and active-claim gates for liveness,
or the class must be acknowledged as inert and removed rather than left looking
configured.

Note this cuts against the instinct that recursive age is always the safer
choice. For a directory whose whole purpose is to be written into continuously,
recursive age is not a safety gate, it is an off switch.

## 4. The recipe was not under version control at record time

The bundle records: *"recipe … NOT TRACKED by git, so its tolerances cannot be
shown to have been fixed before the run."*

The recipe was committed to this repository before the run, but it was executed
from a staging directory on the host rather than from a checkout, so the
recorder could not observe that. The tolerance claim is true and is not
independently checkable from the bundle alone, which is exactly the property the
recipe mechanism exists to provide.

Any re-record MUST run from a git checkout on the host.

## Status

M1 is **not** accepted on Host B. Findings 1 and 2 require code changes, 3
requires a prescription decision, and 4 requires a procedural change to the run.
None of them are reasons to discard the bundle: it is the first recorded
Host B comparison, and every finding above is a thing that was invisible until
two implementations were made to state the same policy and were then held
against each other.
