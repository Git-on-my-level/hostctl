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

## 3. `xcode-derived`: a second harness normalization defect

**Corrected 2026-08-21 after a re-record. The first diagnosis below was wrong.**

hostctl discovers 155 to the incumbent's 149 and reports **zero** eligible.

The cause is not a prescription defect. It is the same class of harness fault as
finding 1. `doctor`'s evidence sample shows candidates retained with
`eligibility_review` — which is SPEC §11 working exactly as written: a `review`
class is evaluated for coverage and appears in doctor and plan counts, but is
never auto-eligible, so candidates that pass every other gate are retained with
that reason and the class contributes no plan actions.

`eligible_candidates` for a review class is therefore **always zero, by
construction**. The incumbent parser maps that incumbent's review-listed
candidates into `EligibleCount`, so the comparison holds "passed every gate
including auto-eligibility" against "would be listed for a human to review".
Those are different questions and the assertion can never pass for a review
class.

Fix: the comparison must either compare `matched_candidates` for review classes,
or the incumbent parsers must map review-listed entries to a matched count
rather than an eligible one. Until then no review class can be compared, on
either host.

The discovered-count gap of 6 is a separate, unexplained difference and is not
addressed by the above.

### The superseded first diagnosis, kept because acting on it was a mistake

The original reading was that `age.source: recursive` made the class inert: a
build-output directory that any recent build wrote into has a recent
newest-descendant mtime, so a 72-hour recursive gate would retain everything
permanently. That reasoning is sound in general and is worth remembering for
classes whose contents are written continuously — but it was not what was
happening here.

The prescription was changed to `age.source: self` on that basis and re-recorded.
The result was **identical**: 155 discovered, 0 eligible. The change was
therefore reverted, because a behaviour change to a live host's prescription
justified by an analysis that turned out to be false should not be left standing
just because it is harmless. Some candidates are genuinely retained by
`age_below_minimum`, so the age source is not irrelevant; it is simply not the
reason this class reports nothing.

## 4. The recipe was not under version control at record time — FIXED

The bundle records: *"recipe … NOT TRACKED by git, so its tolerances cannot be
shown to have been fixed before the run."*

The recipe was committed to this repository before the run, but it was executed
from a staging directory on the host rather than from a checkout, so the
recorder could not observe that. The tolerance claim is true and is not
independently checkable from the bundle alone, which is exactly the property the
recipe mechanism exists to provide.

Any re-record MUST run from a git checkout on the host.

**Resolved.** The repository was cloned onto the host and the second recording
ran from that checkout. Its bundle records: *"recipe git state: tracked and clean
at record time, so its tolerances were fixed before the run."*

## Status (updated after re-record)

M1 is **not** accepted on Host B, after two recordings.

The second recording is `m5-mbp-m1-20260821T042938Z`. It fixed finding 4 and
recorded `complete: false` for a new reason: hostctl's candidate set for the
temp class **moved between plan A and plan B** (14 588 to 14 593), so the
stability gate correctly declined to give a verdict in either direction. That is
the quiescence machinery working — a busy machine's hot class cannot be compared
in a window where it changes underneath the comparison — and it means the temp
class needs a quieter window, not a different assertion.

Free space agreed within tolerance in both runs (77 824 B, then 8 192 B).

Remaining before M1 can pass:

1. Fix the harness path comparison (finding 1). Needs candidate identity in the
   plan, which the candidate-atomic gating change supplies.
2. Fix the review-class count comparison (finding 3).
3. Add `min_size_bytes` to Selection (finding 2), then re-measure the temp
   class's remaining discrepancy, which is still unexplained.
4. Re-record the temp class in a quiet window.

Findings 1 and 3 are both defects in how the harness normalizes, and both were
invisible until a comparison was actually run against a second implementation on
a real host. Neither is a reason to discard either bundle: they are the first
recorded Host B comparisons and everything above was found by them.

## Run 3, 2026-08-21: the fixes worked, and two more vocabulary gaps remain

Bundle `m5-mbp-m1-20260821T050000Z`, `complete: true`, recorded with the harness
fixes, `min_size_bytes`, and the fourth class prescribed.

| class | before | after |
|---|---|---|
| `os-temp-omi` discovered | 14 748 vs 2 955 | **2 957 vs 2 943** |
| `os-temp-omi` hostctl-only paths | 302 (contaminated) | **6** |
| `xcode-derived` eligible | 0 vs 149 | **0 vs 0, equal** |
| `scratch-unlabelled` | not prescribed | **equal on every assertion** |
| `labelled-trash` | equal | equal |

Findings 1, 2 and 3 are discharged. The newly prescribed class agreed with the
incumbent on every assertion on its first recording.

Six paths remain, and they are two more things hostctl's vocabulary cannot say.

**1. The incumbent selects directories only.** Three of the six are large plain
files — a 22 MiB log, a 2.4 MiB image, a 1 MiB log — that pass the size floor
and the name glob and are still not candidates for the incumbent. hostctl's
Selection has no way to say "directories only". An `entry_types` Selection
member states it. Additive, minor under §10.5.

**2. The incumbent prunes at a match; hostctl descends through one.** The
remaining paths are nested inside directories the incumbent already named.
Having matched a candidate, the incumbent does not keep looking inside it;
hostctl does, and so nominates a child of something it has already nominated.

Pruning is very likely the better default independently of parity: nesting
candidates within one class is what makes candidate grouping ambiguous, and it
is the reason `candidate_root` could not be recovered from path prefixes at
apply time. Fable's worktree design already proposed `prune_at_artifact_match`
as a discovery parameter; this generalises it to every bounded-tree class.

## Free space fell outside tolerance in run 3

`free_bytes` differed by 159 678 464 B against a 2 096 356 B allowance. The
tolerance is not wrong — the window was. This host was being actively worked
during the run: binaries were shipped to it, a repository was cloned onto it,
and several plans walked its temp directory. Runs 1 and 2 agreed within
77 824 B and 8 192 B under lighter load.

This is the quiescence problem the recipe already documents, and the answer is a
quieter window, not a larger tolerance. A tolerance widened to fit a recording
is not a tolerance.

## Host A re-recorded with the fixed harness, 2026-08-21

`m4-air-m1-20260821T045615Z`. Recorded because finding 1 contaminated Host A's
earlier bundle too: its path assertions compared action expansions against
incumbent candidates, exactly as Host B's did.

With the fix:

- `dev-bundles` — equal on every assertion.
- `worktree-artifacts` — equal on everything except `discovered_count`, 22
  against 23. This is the off-by-one `PLAN.md` already records for this class,
  now confirmed rather than obscured by a contaminated comparison.
- `free_bytes` — 65 536 B apart, inside an 88 780 816 B tolerance.
- `scratch-tmp` — indeterminate. Its candidate set moved between plan A and
  plan B (9 538 to 9 532) because that class is this host's own `TMPDIR` and the
  host was building software throughout. The stability gate correctly declined a
  verdict rather than inventing one.

`complete: false`, so it is not acceptance evidence. Both hosts now fail M1 for
the same remaining reason — a hot temp class cannot be compared in a window
where it changes underneath the comparison — plus one off-by-one here and two
vocabulary gaps there.

## The remaining blocker on both hosts, and a proposal that needs a decision

After every fix above, M1 fails on both hosts for one shared reason: the hot
temp class's candidate set moves between plan A and plan B, so the stability
gate declines a verdict. Host A moved 9 538 → 9 532; Host B moved
14 588 → 14 593 in run 2 and was stable only in run 3's quieter moment.

This is not a bug and the gate is not wrong. It is a real property of the
subject: that class *is* the machine's temporary directory, and any machine
doing work rewrites it continuously. `docs/comparison/README.md` already
recognises the general form of this — it is why quiescence is structural rather
than byte-for-byte — but the per-class stability gate still demands an
unchanging candidate set, which for this one class is a gate nobody can pass
while the host is in use.

The project's own rule says a gate nobody can pass is a gate someone will
eventually explain away. So this needs a decision rather than repeated attempts
at a quieter window.

**Proposal, for the owner: compare the stable core and report the churn.**

Plan A and plan B bracket the incumbent run. Their intersection is the set of
candidates that were present throughout the window, and it is the only part of
the observation that is meaningfully comparable at all. The symmetric
difference is churn — entries created or removed while the comparison was
running — and its membership is genuinely unknowable, not merely unmeasured.

So: compare `A ∩ B` against the incumbent for set equality and coverage, and
record `A \ B` and `B \ A` explicitly, with counts and a sample, as part of the
evidence. Acceptance would additionally require the churn to be a stated
fraction of the class — a class where most of the set turned over during the
window has not been observed, and should still fail.

That keeps the property the gate is protecting (no unexplained disagreement is
waved through) while letting a working machine be measured at all. The
alternative is to require every M1 recording to happen on an idle host, which is
honest but means the class most worth watching is the one never compared.

**Not implemented.** It changes what M1 acceptance means, which is the owner's
call, not a harness detail to be adjusted while nobody is looking.

## Run 4, 2026-08-21: the six paths are gone, and the last blocker is structural

Bundle `m5-mbp-m1-20260821T050619Z`, `complete: true`, recorded with
`entry_types: ["directory"]` and `prune_at_match: true` on the temp class.

- **`os-temp-omi.hostctl_only_paths` is now `equal`.** Zero hostctl-only
  targets. PLAN's blocking condition for that class is cleared: every target
  hostctl would act on is one the incumbent also names.
- `free_bytes` agreed within 8 192 B of a 2 096 356 B tolerance.
- `labelled-trash` and `scratch-unlabelled` are equal on every assertion.
- `xcode-derived` differs only in `discovered_count`, 155 against 149.
- `os-temp-omi` differs by 7 discovered and 1 eligible against roughly 2 950.

What remains is one structural fault and two small unexplained counts.

### Finding 7: the plan is the wrong source for a candidate-set comparison

`os-temp-omi.incumbent_paths_covered` reports that hostctl "did not enumerate
2 892 of the 2 943 paths the incumbent named". hostctl did not fail to *find*
them. It found them and then **did not plan them**, because the plan stops at
`max_action_items`.

A plan is a budgeted artifact by design: §6 makes budget truncation
candidate-atomic precisely so a plan expresses "these targets, wholly, within
the ceiling". It is the right answer to "what would apply do" and the wrong
answer to "what does this class match", and the coverage assertion asks the
second question.

The consequence is structural rather than incidental: **for any class whose
matched candidates exceed the action budget, the coverage assertion can never
pass**, no matter how exactly the two implementations agree. It is not
measuring parity, it is measuring the budget. The two hosts' hottest classes are
exactly the ones that exceed it.

The fix is to take the compared candidate set from the pre-budget matched set —
`doctor` already reports `MatchedPaths` — and keep the plan for what it is good
at: what apply would do, budget included. Both belong in the bundle, and
conflating them is what produced this.

**Corrected framing.** My first statement of this finding said the coverage
assertion blocks M1. Re-reading PLAN's criterion 1, it does not: M1 asks that
"the normalized hostctl target identity/path set is a **subset** of the
incumbent's plan", and that "any hostctl-only target blocks acceptance". It never
asks hostctl to cover everything the incumbent names. So
`incumbent_paths_covered` is informational, not a gate, and being unequal is not
by itself a refusal.

The real consequence is worse and sharper. **The budget limits what the subset
assertion can examine at all.** `hostctl_only_paths` compares only the
candidates that survived into the plan — roughly fifty of them — so "hostctl
named no path outside the incumbent's set" is a statement about fifty
candidates, not about the 2 950 the class matched. It is true, and it is far
narrower than it reads.

That is what needs fixing before criterion 1 can honestly be called met on this
host: not because coverage is required, but because the subset check must be
taken over the whole matched set to mean what the criterion intends. Comparing
the pre-budget matched set, which `doctor` already reports, is the same fix
either way.

Not implemented. It changes what the bundle compares, and doing it at the end of
a long night is exactly how an evidence chain acquires a defect nobody notices.

### Why finding 7 is not a small change

The obvious fix — take the compared set from `doctor`'s matched paths — is
blocked by a deliberate earlier decision. `eval.Report.MatchedPaths` carries
`json:"-"` with the comment *"compared by doctor; serialising would be
unbounded"*. The field exists and doctor uses it in process, but it is
intentionally kept out of the output contract, and on the class in question it
would be roughly 2 950 absolute paths in every doctor envelope.

So the fix needs a decision about the output contract, not just a harness edit.
Three shapes, none obviously right:

- an explicit opt-in on `doctor` or `inventory` that emits the full matched set,
  used only by the recorder — keeps the default envelope bounded, and adds a
  flag whose only consumer is the evidence harness;
- emit the matched set from `inventory`, which is already the verb for
  reproducibility facts rather than for human-readable health;
- keep envelopes bounded and compare a canonical digest of the matched set plus
  a bounded sample — cheap, but it can only ever answer "identical or not", and
  M1 needs to name the differing targets.

Whoever picks one should note that the original decision was made before there
was a comparison harness that needed the set. It was right then; the requirement
changed.
