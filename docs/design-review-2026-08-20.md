# Design review — 2026-08-20

Scope: `VISION.md`, `SPEC.md`, `PLAN.md`, `AGENTS.md`, `README.md`, plus a
postscript on `docs/schema-gaps.md`. No Go code, nothing under `internal/`,
nothing under `docs/comparison/` was touched. Where a doc change implies a
code change, it is listed at the end rather than made.

## 1. The §13.1 decision (now SPEC §10)

**Decision: a closed, conjunction-only gate vocabulary shipped by the binary,
plus typed parameters to a closed set of compiled handlers, with no executable
escape hatch.** This is option (a) from the old §13.1, deliberately weakened —
composition is restricted to fail-closed conjunction — and fused with option
(b) for the algorithmic half. It is written as SPEC §10, a normative section,
and the old open question is moved to §14's resolved list.

### Why this and not the others

- **(b) closed handler set alone** was already tried and measured:
  `docs/schema-gaps.md` is its autopsy. Eight of nine real policy shapes fell
  through into handler code, leaving the prescription decorative. Storage
  schema v2 had in fact already abandoned pure (b) — `sentinels`,
  `age.source`, `retention`, `exact_pins`, marker polarity are all vocabulary
  entries in everything but name. The decision largely *ratifies what the v2
  schema already discovered empirically* and makes it a bounded contract
  instead of an accretion. That is a point in its favor: the model has one
  real instance, not zero.
- **(c) escape hatch** fails the stated review criterion by construction: the
  reviewer must read the named executable, which can change after review
  without moving the prescription digest. It is also a plugin runtime by
  another name (§3 forbids one), and it makes the capability-assurance model
  unenforceable — a script probes however it likes and reports whatever it
  likes.
- **(a) in full generality** — a predicate algebra with `or`/`not`/nesting —
  was the closest call. I rejected it for one property conjunction buys that
  an algebra cannot: **monotonicity**. Under conjunction, adding a gate can
  only shrink the destroyable set; the set widens only through Selection,
  which is enumerated and coverage-floored. Disjunction is exactly where a
  safety argument quietly widens during a "small" prescription edit, and an
  expression tree moves the audit burden from reading a list to evaluating
  logic in your head. Conjunction also gives the Turing-completeness answer
  for free: no iteration, no recursion, no references, no user-defined terms
  means single-pass, linear evaluation, and every path to more expressive
  power runs through adding a construct §10.2 explicitly forbids.

### How the decision answers the required questions

- **What the vocabulary is**: typed predicate types compiled into the binary,
  each with a closed parameter schema, declared candidate kinds, a probe
  budget, and defined indeterminate semantics (§10.2). Storage v2's sentinels,
  age sources, retention, pins, and markers are the first entries.
- **How it is bounded**: conjunction-only composition plus the named list of
  forbidden constructs, with "wanting one" classed as a §2-severity design
  event, not a schema patch.
- **How it stays auditable**: the audit rule (§10.3) turns the review
  criterion into a placement test for every field — what-may-be-destroyed
  lives in Scope/Selection/Gates, never in handler parameters. The one known
  v2 violation (`sub_actions.relative_globs`) is recorded in §11 instead of
  hidden.
- **How it versions**: vocabulary is part of the class schema version;
  unknown vocabulary is `malformed`, exit 4; add = minor, remove/change
  semantics = major; two binaries accepting a schema version must evaluate a
  prescription identically (§10.5).
- **How it fails closed**: indeterminate predicate = gate not passed;
  unknown vocabulary = malformed; unsatisfiable selection entries rejected at
  validation or `unselectable` at evaluation (§10.5, §7).
- **How it survives non-storage classes**: the five-part skeleton
  (scope/selection/gates/handler/coverage) and every rule above are
  class-generic; the vocabulary *entries* are per-candidate-kind and admitted
  per domain (§10.1), so `git_ignored` never pretends to be generic and a
  supervisor or packages class brings its own predicates under the same
  bounds. PLAN M6 now explicitly tests that the skeleton carries a
  non-storage class without special-casing.
- **The ninth gap** (pull-request state): admissible only as a compiled
  external-fact predicate under §10.4 — adapter capability with assurance,
  prescription-named remote authority, declared network read, indeterminate
  on any failure, no cached satisfaction. None exists yet; the rules precede
  the first instance deliberately.

### Honest weaknesses of the decision

- **Conjunction cannot express real disjunctive policy.** "Delete if ignored
  OR older than 90 days" must instead be written as two policy classes over
  the same scope. That is the intended pressure valve — each class is
  separately gated, floored, and budgeted — but it will feel like duplication,
  and someone will one day propose `or` to remove it. §10.2 pre-commits the
  answer; whether the commitment holds under a real need is a social
  question, not a technical one.
- **Vocabulary growth is the new schema-gap treadmill.** Every genuinely new
  host shape is still a Go change — a smaller, safer, reviewable one (a
  predicate, not a handler branch), but the "every new host needs a code
  change" half of the original question is mitigated, not eliminated. I judge
  that correct: the alternative that eliminates it is (c).
- **The negation ban has one soft edge.** Some predicates are inherently
  negative ("not tracked", "no open handle"). These are fine — negation
  *inside* a predicate's defined semantics is not negation *over* the
  composition — but the line must be policed at vocabulary admission, and I
  have written that into §10.2's admission rule rather than pretending the
  edge does not exist.
- **`min_age_hours: 0` style vacuous gates** remain expressible; conjunction
  bounds composition, not parameter foolishness. Coverage floors and review
  are the existing mitigations; I did not invent a new one.

## 2. Substantive changes by document

### SPEC.md

- **New §10 "Prescription expressiveness"** (the decision), inserted after §9
  so the generic contract reads: envelope, config, expressiveness, then
  classes. Former §10–§13 renumbered to §11–§14. Verified first: Go code and
  comments cite only §5–§9, and nothing under `docs/` cites any § number, so
  the renumbering breaks no code comment and no recorded bundle. All
  cross-references in the five documents updated.
- **§14 rewritten**: expressiveness moved to the resolved list with a pointer
  here; the "Language" question also moved to resolved (nothing about it was
  open); the two genuinely open questions (evidence publication, protection
  provenance) renumbered §14.1/§14.2.
- **§2 de-privatized**: the division-of-labour table and surrounding prose
  named two private tools. Replaced with roles ("a fleet observer"); the
  `machine-config-<host>` naming convention stays because it is the
  documented public convention, not a private name. Same fix in §9's opening
  ("the `agentctl`/`agentctl-config` split" → the §1 split applied to disk)
  and §13's "its m5 implementation" (a real host label) → "its incumbent
  implementation". README's two `fleetctl` mentions likewise became "a fleet
  observer".
- **§5 `auto`**: generalized `ineffective_reclaim` into a per-class
  effectiveness-finding requirement (storage's named instance kept, since the
  code registers it); added the missing rule for a scheduled unit whose
  class capabilities are unavailable at run time — refuse with evidence, do
  not touch the unit, let the recurring refusal surface in doctor. The
  schedule derives from the prescription, not from capability state, so a
  capability outage must not silently unschedule a class.
- **§6**: "each storage policy class" → "each policy class"; added the
  cross-class concurrency contract — locks are per class, class X may run
  while class Y applies, no correctness property may depend on cross-class
  exclusion, prescriptions claiming the same resource are a defect
  (validation where statable, doctor where observed), and the shared config
  source needs no cross-class lock because the bound-digest re-check already
  invalidates stale actions.
- **§7**: one sentence declaring the coverage contract and counts vocabulary
  class-generic, with storage names used for concreteness.
- **§3**: Class definition now points at the §10 skeleton.
- **§11 (storage)**: added the explicit mapping of schema v2 fields onto the
  §10 skeleton, and the recorded `sub_actions` audit-rule violation with the
  reason it is not fixed in v2 (frozen schema, recorded plan digests) and the
  obligation on the next schema major.
- **§12 (scheduling)**: added cutover-reversal semantics — same ordering run
  backward (disable/verify-inactive hostctl's unit, then re-enable the
  incumbent's), and the rule that reversal never deletes materialised
  protections or journals: a reversal changes the acting authority, not the
  evidence.

### VISION.md

- Principle 1's "under strain / not yet settled" paragraph replaced with the
  resolved position and a pointer to SPEC §10 (VISION must not disagree with
  SPEC by its own rule).
- Fixed the real contradiction with SPEC §12: VISION said hostctl "writes and
  repairs" its unit on every run; SPEC says every run *checks* and repair is
  a planned, journaled mutation. VISION now says what SPEC says.
- §13 → §14 reference updated.

### PLAN.md

- Cross-references updated (§13.2 → §14.1, §13.3 → §14.2, §11 → §12,
  §12 → §13).
- Fixed the M4/M6 contradiction: M6 called itself "the first class after
  storage" while M4 introduces `supervisor` two milestones earlier. M6 is now
  "the next class"; it acknowledges `supervisor` as the strict second class
  where the kernel-genericity proof starts, and keeps the full claim for M6
  because supervisor is a special tenant (its subject includes hostctl's own
  units). M6 also now requires the new class's gate vocabulary to arrive
  under §10's admission rules. Status table and risks table updated to
  match; the "prescriptions grow into programs" risk row now cites the §10
  enforcement rather than an open question.

### AGENTS.md

- The "you have hit SPEC §13.1" escape route now states the resolved rule:
  propose a typed predicate or handler parameter under §10's admission and
  audit rules — never a host branch, an executable hook, or a new
  composition construct. Section references updated.

### README.md

- Added the missing commands the contract already ships (`config lint`,
  `help`, `explain --code`) to the command listing.
- Added one bullet stating the prescription model, since it is now a
  headline property of the tool.
- De-privatized the fleet-observer sentences.

### docs/schema-gaps.md

- Appended a dated postscript recording that the question the document
  raises is resolved by SPEC §10 and how each gap landed. The body is
  untouched — it is evidence.

## 3. Deliberately not changed

- **§6/§7/§8/§9 structure and meaning.** Code comments cite these sections
  heavily; I generalized wording in place and added rules, but moved no
  content out of them, so no comment in `internal/` became wrong.
- **`storage_classes` and other storage-named plan-artifact members.**
  Renaming them to something generic would break every recorded plan digest
  (`TestPlanDigestGolden`) for a cosmetic gain. §6 keeps them; genericity is
  asserted at the contract level instead.
- **§14.1 (publishing evidence) and §14.2 (protection provenance)** remain
  open. Both are genuinely undecided, both are gated in PLAN (M5 cannot start
  before §14.2 resolves), and neither was delegated to this review.
- **PLAN's frozen "original M2" block and the codesign delivery
  constraint** — repo culture keeps reversals visible, and the codesign note
  is earned platform knowledge, not ceremony.
- **`REVIEW-NOTES.md`** still names two private tools on one line. It reads
  as an internal working document; whether it is published, redacted, or
  moved belongs to the §14.1 decision, so I left it and flag it here.
- **Ceremony audit**: I looked for ritual to cut and found less than
  expected; the honest cut I made was retiring the "Language" open question.
  The probe-TTL-versus-plan-TTL paragraph in §6 and the credit paragraph to
  the incumbent both stay — each is short and load-bearing.

## 4. Doc changes that imply code or schema work (not done here)

1. **`hostctl schema` reporting accepted schema versions** (§10.5). Today it
   lists bundled schemas and digests; the version-window claim needs a small
   result-schema addition when convenient.
2. **Cross-class resource-overlap detection** (§6): config validation
   rejecting statable overlaps and doctor reporting observed ones. No second
   class exists yet, so this is an obligation on M4/M6, not a latent bug.
3. **`auto` rules** (§5): per-class effectiveness finding and the
   unavailable-capability refusal are contract for the unimplemented `auto`
   verb (M4 criteria already cover most of this; the capability-refusal case
   should be added to M4's test list when it starts).
4. **`sub_actions` migration** out of `handler_parameters` at the next
   storage schema major (§11, §10.3) — a breaking schema change to be done
   with the migration machinery, not now.
5. **External-fact predicates** (§10.4): pure contract; nothing to build
   until one is proposed.

## 5. Risks knowingly accepted

- **Renumbering risk**: any uncommitted branch, private note, or memory file
  citing old §10–§13 is now stale. Checked: code, tests, and `docs/` are
  clean; the user's project memory references "§13.1", which this note
  supersedes.
- **The two-classes-instead-of-or pattern** may produce prescription
  duplication pressure before M6 provides evidence either way. If real
  prescriptions accumulate paired classes over the same scope, that is the
  signal to revisit — as a §10 amendment with the monotonicity argument
  confronted head-on, not as a quiet schema patch.
- **§10 is one instance deep.** The skeleton claims class-genericity with
  storage as its only full instance. M4 and M6 are the falsification points;
  if `supervisor` cannot state its safety argument as conjunctive gates over
  its candidate kind, §10 — not the class — is what has to move, and the
  section is written so that failure would be loud (unknown vocabulary fails
  closed) rather than absorbed.
- **`auto`-refusal loop**: a permanently unavailable capability now means a
  scheduled unit that fails on every tick forever, by design, on the theory
  that a visible recurring refusal beats a silent unschedule. If refusal
  fatigue turns out to be the greater danger on real hosts, §5 should gain a
  backoff rule; that is an operational-experience question M4 will answer.
