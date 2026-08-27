# m4-air dogfood, 2026-08-26

A live reclaim session on m4-air (container 926 GiB, 84.4 GiB free at start,
warn floor 120 GiB), run to exercise the whole pipeline and mine it for
defects. Every code change this session shipped was forced by something this
host actually did. Binary: 0.3.0-dev at `d924138..d295eea`; prescription:
hostctl-config `04337b8..f3c71ee`.

## What the host did to the tool

1. **The largest trees were unreclaimable by construction.** scratch-tmp
   discovered 5791 candidates and planned 3: any tree with more entries than
   `automatic.max_items` was skipped `candidate_exceeds_limit` forever. Fixed
   by collapsing item-overflow directory candidates to directory units
   (`d924138`); the same prescription then planned 40 candidates, 20.5 GB,
   untruncated.

2. **A real reclaim reported failure.** 93 removals, 7.8 GB observed freed,
   exit partial `ineffective_reclaim`: journaled bytes (15 GB apparent) can
   never equal a free-space delta on APFS within one allocation unit per
   action — clones share extents, purgeable release is lazy, and this host's
   own growth (~9 GB/h measured) moves the baseline mid-run. The disagreement
   is now the `reclaim_measurement_divergence` warning with both numbers
   (`d2a749c`); `ineffective_reclaim` keeps the two verdicts that mean what
   they say. This was the false alarm that would have paged on every honest
   unattended `auto` run, fleet-wide.

3. **True verdicts, useless words.** Doctor's drift error had empty details
   (the failing finding was `storage_warn_free_space`; the caller had to
   re-derive that). A 1.1 GB venv timed out the 5-second `lsof +D` deadline
   sized for point probes. A repo-root target was refused as "repository root
   did not contain the exact target" — it did, as its root. All three fixed
   in `e201434` (`details.findings`, `DirectoryProbeTimeout` 60 s,
   `git_repository_root_target`).

4. **v2 could destroy unpushed work.** Validation accepts destroy-scope
   `worktree_reclaim`, but eligibility gated on `vcs_clean` alone — and
   `Inspect` ignored untracked files. `vcs_synced` (design §5.3) landed in v2
   (`7b94b88`): live advertised-ref containment, no fetch, indeterminate when
   the remote is ahead; untracked files always block destroy scope. Proven
   immediately on this host: of 33 staged worktrees under `tmp/worktrees`,
   **14 had heads no remote serves** — clean-status worktrees the old gate
   would have destroyed. 8 passed every gate and wait on review eligibility.

5. **"Matched 33, eligible 0" was a riddle.** Doctor's evidence sample (8
   entries, shared across finding kinds) was fully occupied by
   `worktree_outside_scope`. `storage inventory --matched-set` now lists
   every retained candidate with its gate's reason (`6d3fcd8`).

6. **The secret scanner cried wolf on vendored SDKs.** Every node_modules
   reclaim was blocked by `ignored_secret_pattern`, tripped by example keys
   in an `@anthropic-ai` package's docs. node_modules joined the
   dependency-tree carve-out — name-based credential markers still apply
   (`d295eea`).

## What the tool did to the host

Three apply rounds, all journaled: 268 actions applied, ~50 GB of file bytes
removed (much of it APFS-cloned, hence divergence warnings). XCTestDevices
emptied (20 GB apparent, 6 orphaned simulator clones), scratch tmp 50→37 GB,
scratch worktrees 146→132 GB. Container free 84.4 → ~97 GiB and rising as
purgeable space releases. Prescription now also covers scratch caches and all
scratch worktree roots, with coverage floors raised to match.

## Open findings, in dependency order

- **Standalone disposable clones have no reclaim path.** 31 aged-in
  scratch-tmp candidates are throwaway git clones (temp test checkouts);
  bounded_tree correctly refuses repo roots, and linked-worktree discovery
  cannot see them (they are clones, not worktrees). The honest path is the
  recoverability gate set (`vcs_clean` + `vcs_synced`) applied to a
  destroy-capable class for standalone repositories — design work, not a
  carve-out.
- ~~**Review-eligibility worktree destruction has no apply path**~~ — closed
  below.
- **Rollout order matters.** m5-mbp's `worktrees` class must gain
  `vcs_synced.remote` in the same motion its binary updates past `7b94b88`;
  the new binary refuses its current prescription (by design), and the old
  binary refuses the new member (unknown field). Same for pve1 if it ever
  prescribes destroy scope.
- The `xctest-devices` class needed `allow_no_matches` — a reclaim class
  whose success state is an empty root fails its own matched floor the
  morning after it works. The expiring exception aligned to `valid_until` is
  the sanctioned mechanism; fleet prescriptions for self-emptying roots
  should start that way.
- `config_source_checkout_untrusted` reproduces the empty-details defect
  class (its details repeat its message); the config-source surfaces deserve
  the same treatment doctor got in `e201434`.

## Second session: closing the review and claims gap

Same host, later the same day, against the open finding above. Binary
`4d7bde7..783cfe1`. Prescription unchanged on the host; the claims variants
below were exercised from a throwaway clone under a scratch directory and were
never pushed.

### What was built

**A claims consumer that cannot degrade into "nothing is claimed".** The reader
existed but re-read the document per candidate (so one run could act on two
documents inside one candidate-atomic verdict set), never checked that the
document's `authority_id` was the authority the prescription named, accepted any
positive `ttl_seconds`, and collapsed every failure into one untyped string. It
is now a probe taken once per class, with five registered codes and populated
details, a 3600 s TTL ceiling, and 300 s of tolerated clock skew. Liveness is
asked after the operator's protect marker and before the version-control gates:
it is the answer an operator most needs, and it avoids running `git status`
inside a worktree an agent is writing to.

Doctor fails on both silent-inaction shapes — an authority that is not
answering, under its own code, and one that answers but whose every outcome was
indeterminate, under `gate_indeterminate_saturation`, which SPEC named and
nothing implemented.

**An acknowledgement path for review classes.** `storage review --class NAME`
issues a `review-acknowledgement-v1` sheet; a person signs it; `storage plan
--acknowledgement PATH` plans what it approves and records who approved what
inside the plan digest. Approval binds to the host, the prescription digest, the
class selector digest, each candidate's device and inode, and a 24-hour expiry.
`auto` has no such flag in any form.

### What the host did to the tool, again

7. **Whole worktrees were unplannable for the same reason the fat scratch trees
   used to be.** A worktree candidate's expansion does not end at the candidate
   root — it continues into the administrative directory — so the item-overflow
   collapse from `d924138` never fired. **7 of the 8** gate-passing worktrees
   were `candidate_exceeds_limit`, permanently. Fixed by collapsing the tree to
   a directory unit with deregistration still fully expanded after it, in the
   normative order. All 8 now plan: 168 actions, 7.09 GB, untruncated.

8. **A correct plan was reported as malformed.** Apply refused every
   deregistration action as "not inside its candidate root". They are outside it
   by design (§11.1), so that verdict was true about the shape and wrong about
   the cause — the same defect class as `e201434`. Actions now carry
   `scope: administrative` and apply refuses under
   `plan_worktree_destroy_unsupported`, which names the real gap.

### Numbers against live host state

| | matched | eligible / awaiting review | planned |
| --- | --- | --- | --- |
| no claims authority declared | 33 | 8, 7.09 GB | 8, 7.09 GB, untruncated |
| claims authority absent | 33 | 0 — all 33 indeterminate | doctor fails |
| authority covers the wrong roots | 33 | 0 — `gate_indeterminate_saturation` | doctor fails |
| authority fresh, 1 worktree held | 33 | 7, 4.60 GB | 7, 4.59 GB |

Every claims verdict was exercised on real host state: absent, stale,
over-TTL, wrong authority, coverage gap, claimed, passed. So was the
acknowledgement path: an agent starting work in an already-approved worktree
dropped it with `review_acknowledgement_candidate_changed` naming the path; an
expired sheet was refused with both timestamps in details; an unsigned sheet
planned nothing and was not an error. No mutating apply was run.

### Still open

- **Apply cannot execute whole-worktree destruction**, so the 7.09 GB is
  plannable and reviewable but not yet reclaimable. Two gaps, both gate design
  rather than wiring: the candidate-atomic safety probe runs against the
  candidate root and does not cover the administrative directory, and the
  tree-reclaim gate set refuses a worktree's tracked content by design — that
  refusal is what stops a repository being reclaimed as if it were a cache and
  must not be relaxed to make apply proceed. The worktree gate set is a
  different conjunction; SPEC §11.1 now records what it has to be.
- **No authority publishes claims.** `docs/claims-authority-contract.md` is the
  document an authority has to emit, written so it can be handed over without
  reading hostctl source. agentctl already persists each execution's `cwd` and
  deliberately redacts it from `status` and `recent`; what is missing is a
  declared coverage-roots config member and an atomic writer called on every
  transition into and out of a non-terminal state.
- **The `active_claim_probe` capability is not projected.** SPEC §11.3 asks for
  it with per-candidate assurance, but capabilities are adapter-level and
  prescription-independent, and threading the prescription into the capability
  call would move `capability_digest` and invalidate every recorded plan digest
  and comparison bundle. The probe is reported per class in
  `storage inventory --matched-set` and in doctor instead. Deliberate; recorded
  here rather than fixed.
- **`gate_indeterminate_saturation` is implemented for the active-claim gate
  only**, not generalised across every declared external gate. SPEC §14 already
  lists whether it generalises as an open question.
- Standalone disposable clones, the m5-mbp rollout ordering, and the
  `config_source_checkout_untrusted` empty-details defect are unchanged from
  the list above.

## Second pass: the workspace checkouts

The scratch classes never covered `~/workspace/omi`, where two long-lived
checkouts — `upstream-keep-clean` (the registered main repo for every linked
worktree) and `core-foundation` (its frozen `core/` worktree, still a
provisioned lane in the workspace manifest) — held ~24 GB of gitignored,
regenerable build output. A `workspace-artifacts` class covers them with the
same sentinel set as the scratch class and a seven-day recursive idle gate.
Prescription `767650c..bd6fce0`; binary `80c3068..a7f57b4`.

The class earned its keep on the first run by *not* reclaiming
`backend/.venv`: its own mtime dated it to May, and the recursive age found
bytecode written two days earlier. Everything below came out of the runs that
followed.

7. **The allowlist did not know two build systems.** Cargo's `target/` and a
   bare `venv/` were refused `ignored_content_not_allowlisted` while `.venv`
   and `node_modules` were fine. Same kind of thing, different name (`80c3068`).

8. **A partial apply named nothing.** Twelve actions, five skipped, and the
   error said "one or more". The five were two allowlist gaps and three false
   secret matches — none of it in the error. `apply_partial` now carries the
   counts, a histogram by gate code, and a bounded, truncation-disclosing
   sample (`5099d67`). The histogram is the part that matters: five skips
   sharing a code is one fault, not five. It paid for itself on the next run.

9. **The matched set could not account for its own retentions.** 29 matched,
   12 eligible, 4 retentions listed. `Retained` is a planning input — plan
   prunes sub-actions inside it — so it deliberately omits hard-gate refusals,
   and the report was reading it. Widening it would have let a sub-action run
   inside a target a gate had just refused. Two questions, two fields:
   `Withheld` is the report, `Retained` stays the planning input (`a921b13`).
   Live: 19 matched, 5 eligible, all 14 retentions named.

10. **Vendored Git metadata made build trees immortal.** Under `recursive`
    age, two 8 GB SwiftPM trees were permanently younger than a seven-day gate:
    the only recent timestamps in them were `.git/modules/...` inside
    dependency checkouts, which Git touches on its own schedule. An age
    exclusion naming a directory now excludes its subtree — matching per-entry
    read as working while doing nothing, because the timestamps sit on files
    named `index` and `HEAD` that no exclusion pattern would match. Size is
    unaffected; those bytes are still freed (`a921b13`).

11. **Git reports a directory where it will not descend.** A vendored checkout
    carrying its own `.git` came back as `.build/checkouts/AudioKit/`, the
    probe read "not a regular file", and refused the whole tree — permanently,
    for every build tree containing one. A directory is not a reason to stop
    looking (`b3b0a9c`). SwiftPM's `checkouts` and `repositories` join the
    dependency-tree exemption, recognised only directly under `.build`.

12. **The secret content scan was all false positives.** Six refusals on this
    fleet, no true finds: a Dart kernel, a Sparkle Mach-O, a compiler-generated
    `FirebaseAuth-Swift.h`, a minified JS bundle, a vendored SDK example key,
    and one of Git's own sample hooks. The single real credential met all
    session — a `.env` inside a built `.app` — was caught by its *name*. Inside
    an allowlisted tree the other gates have already established the thing is
    machine output, so a content match no longer refuses it; marker names and
    suffixes still apply to every ignored path and to everything beneath a
    reported directory (`a7f57b4`). Operator-approved, and declared rather than
    silent: `darwin-git-ignored-content@2` over `darwin-generated-artifacts@2`.

Reclaimed across the three runs: 5.9 GB journaled, container free 132 → 144
GiB with purgeable still releasing.

### Where this stopped, and why it is not a defect

The two 8 GB `.build` trees and `desktop/build` are still refused, now by the
credential marker gate: the builds copied `GoogleService-Info.plist` and a
`.env` into their output. That is the gate doing its job on the one file shape
that has ever been a true positive here, so it stands. Reclaiming those trees
is an operator decision about those two files, not a gate to loosen.

Also observed, not fixed: in a pnpm workspace only the root carries a lockfile,
so the `node_modules` manifest sentinel's `any_of` fails for every package
under `packages/*` — eleven candidates retained `sentinel_failed:manifest`.
Widening it would weaken a real sentinel; the honest fix is workspace-aware
lockfile lookup. `TestStorageApplyRejectsContentTrackedBetweenPlanAndAction` is
flaky: `lsof` intermittently reports an open handle on the fixture path and the
tracked-content assertion never runs.
