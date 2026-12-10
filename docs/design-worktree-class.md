# Design: the worktree candidate kind — whole-worktree and in-worktree reclaim

Status: design proposal for a normative addition to `SPEC.md` §11 (storage) and
§10 (vocabulary admission). Not yet normative. Normative words below (MUST,
MUST NOT, SHOULD, MAY) state what the addition would require if adopted.

Scope of the problem: `hostctl` must fully replace the incumbent authority on
Host B, and partial cutover has been rejected by the owner. The blocker is one
class Host B's incumbent expresses that `hostctl` cannot: reclaiming whole
linked worktrees. Host A's incumbent independently expresses the sibling shape:
reclaiming build artifacts *inside* linked worktrees while keeping the worktree.
Two independent implementations exist, which is exactly SPEC §3's graduation
condition, and they disagree about the destructive scope, which is exactly the
design tension this document resolves.

## 1. The two incumbents, and which one is the anti-pattern

**Host A** runs five separately written reaper scripts. Its worktree class
reclaims artifact directories inside linked worktrees and retains the worktree.
Its safety argument is visible in its output: a discovery root, a worktree
marker, a closed artifact-name list, an idle threshold, a skip tally. Its
observable defects are parochial ones — a print cap that is not echoed in
stdout, an artifact-name list that a recorded comparison has already shown
covers three of six real shapes (`PLAN.md`, M1 recorded findings).

**Host B** runs one config-driven reclaim tool. Its entire worktree
prescription is four fields: an eligibility, a handler name, and a description
reading "clean, remotely recoverable linked worktrees passing Git and PR
gates". Every safety property lives inside the compiled handler. A reviewer
reading that prescription cannot state what will be deleted or why it is safe,
which is precisely what SPEC §10.3's audit rule exists to forbid.

§10 was mostly written against the failure of a prescription growing into a
program. Host B's shape is the *inverse* failure: the program is the
prescription. Both fail the same review test from opposite directions. This
design treats Host B's shape as the anti-pattern to fix while requiring that
the replacement can express everything Host B's handler actually enforces —
that is the condition for full cutover, and "express" means as auditable
vocabulary, not as an equally opaque `hostctl` handler.

## 2. Decision summary

1. **One candidate kind, one handler, two destructive scopes.** `worktree` is
   a new candidate kind; `worktree_reclaim` is a new compiled handler. The
   difference between Host A's shape and Host B's shape is a top-level,
   auditable `destroy.scope` field — `worktree` or `artifacts` — never a
   handler branch. (§3 below.)
2. **Scope stays roots; the VCS confirms, it does not scope.** Discovery scans
   configured roots for worktree-shaped directories and then asks the VCS to
   confirm registration. Disagreement in either direction is a typed finding,
   never a merge. (§4.)
3. **"Clean, remotely recoverable, passing Git and PR gates" decomposes into
   five named gates**: `worktree_registered`, `vcs_clean`, `vcs_synced`,
   `vcs_merged_to` and/or `remote_change_request`, each with explicit
   indeterminate semantics, all retaining-only conjuncts under §10.2. (§5.)
4. **The PR gate is the first §10.4 external-fact predicate**, specified
   concretely: prescription-declared remote authority, identification via the
   checked-out line of work's upstream, no-PR-found is *not passed*, never
   satisfied from cache. It is an **optional narrowing gate**, not a mandatory
   one: the owner's accepted deletion rule is "nothing unrecoverable is
   destroyed", which {registered, clean, synced, unclaimed, aged} establishes
   without it. A prescription that also wants "the work was concluded"
   declares it and gets a strictly narrower class. Two conjunctive
   prescriptions of different width, never a disjunction. (§5.5, §5.7.)
5. **The active-claim gate is answered through a published claims document**,
   a small `hostctl`-owned file protocol any authority can implement. The
   first intended publisher is the agent supervisor; `hostctl` never learns
   its name at build or run time. (§6.)
6. **Coverage adds a structural reconciliation assertion**: every registered
   worktree under a configured root must be discovered by the scan, and the
   worktree-specific silent-failure shape — indeterminate saturation of the
   external gates — is a named doctor finding. (§8.)
7. **This is a storage schema major (v3)**, paid together with the
   `sub_actions.relative_globs` debt §11 already records. The new vocabulary
   itself would be admissible as a minor addition, but it supersedes
   `discovery.mode: "staged_worktrees"` whose artifact-name selection lives in
   handler parameters — the same audit-rule violation, and moving both at once
   is cheaper than two majors. (§9, §10.)

## 3. One class or two?

The destructive scopes genuinely differ. Removing artifacts inside a retained
worktree destroys regenerable build products; removing a whole worktree
destroys a working copy — a checkout, its untracked files, its registration —
and its blast radius includes everything the gates failed to notice. Blast
radius alone argues for two classes.

The decision is nevertheless **one candidate kind and one handler**, for three
reasons:

- **§3's graduation rule cuts the other way.** Split into two classes, each
  interface would be derived from a single implementation: an artifacts class
  shaped only by Host A, a whole-worktree class shaped only by Host B — two
  costumes instead of one interface. Held together, the two implementations
  do what §11 credits them with doing for storage generally: each corrects the
  other's parochialisms. Host A proves discovery must be two-staged and that
  artifact selection needs coverage flooring; Host B proves the gate set must
  include remote facts and that per-worktree safety reasoning is the real
  content of the class.
- **The two shapes agree on everything except what is destroyed.** Both
  discover the same candidate (a linked worktree under a root), and everything
  this design adds — registration, cleanliness, sync, remote conclusion,
  active claims — is meaningful for both scopes. A mid-build worktree should
  retain its artifacts for the same reason it should retain itself. Two
  classes would duplicate the whole gate vocabulary to vary one field.
- **§10.3 already names the mechanism for expressing the difference.** What
  may be destroyed is policy and belongs in the auditable parts of the
  prescription. `destroy.scope` is exactly such a field: a reviewer reading it
  knows whether the worktree survives. Encoding the same difference as two
  handler names would place the single most consequential fact of the class
  inside the one part of the prescription §10.3 tells reviewers not to trust
  for policy.

The blast-radius difference is honoured where it has teeth instead: the two
scopes MAY have different eligibility (a prescription can hold the
whole-worktree class at `review` while the artifacts class runs `auto`), the
per-class budgets of §6 apply separately when they are written as separate
policy classes, and §7 of this document requires the active-claim gate for
`auto` in both scopes.

A prescription that wants both behaviours writes two policy classes sharing
the handler, differing in `destroy` — which is the existing storage pattern
for "same algorithm, different policy", not a new mechanism.

## 4. Discovery: roots scan, VCS confirms

Worktrees are a version-control concept; roots are a filesystem one. There are
two discovery algorithms with different failure modes:

- **Root scan.** Walk each configured root to `worktree_max_depth` looking for
  directories the VCS adapter recognises as linked-worktree working copies
  (for Git, a directory whose `.git` entry is a *file* pointing at an admin
  directory, not a repository directory). Finds unregistered directories that
  merely look like worktrees; cannot find registered worktrees outside the
  roots.
- **Registry query.** Ask the VCS which worktrees each repository has
  registered. Finds registered worktrees anywhere on the host; cannot find
  orphaned directories whose registration was pruned.

**Normative decision: Scope remains the configured roots.** §10.1 requires
scope entries to be literal and enumerable, and a VCS registry is neither — it
is computed, it moves, and treating it as scope would let a `worktree add` on
an unrelated volume silently widen what a class may destroy. Discovery
therefore MUST run the root scan first, and MUST then confirm every candidate
against the VCS:

1. For each candidate directory, resolve the repository it claims to belong to
   (for Git, from the pointer in the `.git` file) and ask that repository's
   registry whether this exact path is a registered linked worktree.
2. For each repository encountered in step 1, enumerate its full registry and
   intersect it with the configured roots.

The two sources disagreeing is a **finding, never a merge**:

- A directory in a root that looks like a worktree but is not registered (or
  whose claimed repository is unreadable) is `worktree_unregistered`. It is
  not a candidate of this class — it can never pass the `worktree_registered`
  gate — and it is reported in doctor evidence. It counts toward
  `discovered_candidates` and never toward `matched_candidates`, mirroring §7's
  `unselectable` rule: shapes that can never pass a required gate must not
  satisfy a coverage floor.
- A registered worktree of an encountered repository lying outside every
  configured root is `worktree_outside_scope`: a doctor finding, never an
  action. This is the drift signal that the host's worktree layout has moved
  out from under the prescription — the direction-2 shape for this class.

The registry query is a read of local VCS state and requires no network.
Registry enumeration failing or timing out for a repository makes every
candidate of that repository indeterminate (retained, reported), and makes
doctor's reconciliation assertion (§8) indeterminate rather than passed.

## 5. Gates

All gates below are new vocabulary entries for the `worktree` candidate kind,
admitted under §10.2: compiled, closed parameter schemas, declared candidate
kind, probe budgets, defined indeterminate outcomes. All are retaining-only
conjuncts; adding any of them can only shrink the destroyable set. The
existing `age` gate applies unchanged (with `source: recursive` recommended)
and remains the cheap first line; nothing below replaces it.

Host B's prose — "clean, remotely recoverable linked worktrees passing Git and
PR gates" — decomposes as: *linked worktree* = candidate kind +
`worktree_registered`; *clean* = `vcs_clean`; *remotely recoverable* =
`vcs_clean` ∧ `vcs_synced` (decomposed below); *Git gates* = the same plus the
non-negotiable §11 gates; *PR gates* = `vcs_merged_to` and/or
`remote_change_request` — declared where a prescription wants "concluded" on
top of "recoverable", and optional by owner decision (§5.7).

### 5.1 `worktree_registered`

Passes when the VCS confirms the candidate path is currently a registered
linked worktree of an identified repository. Indeterminate when the VCS is
unavailable, times out, or answers ambiguously. This gate is **mandatory**
when `destroy.scope` is `worktree` — config validation MUST reject its
absence — because whole-worktree removal (§7) is defined only for a
registered worktree. It is implicit but SHOULD also be declared for
`artifacts` scope, where it converts "this looked like a worktree" from a
filesystem guess into a VCS fact.

### 5.2 `vcs_clean`

Passes when the worktree holds no work that exists only here. That is three
claims, and all three are this gate's business:

- **No uncommitted state**: no staged changes, no unstaged modifications to
  tracked files, and no untracked files that are not ignored. Parameters:
  `untracked: "block"` (the only v1 value; named so a future relaxation is a
  visible schema event, not a default drift).
- **No VCS operation in progress**: a paused merge, rebase, cherry-pick, or
  bisect is not clean, even when the working tree is spotless at the paused
  point. Whole-worktree removal destroys the operation's recorded state with
  the admin directory (§7), and a paused interactive rebase can present a
  clean tree while holding rewritten commits that exist nowhere else.
- **No worktree-private recorded state beyond the checked-out head**: refs
  that live in the worktree's private area rather than the shared repository
  (for Git: `refs/worktree/*`, `refs/rewritten/*`, bisect refs) are destroyed
  with the worktree; any such ref present means not clean. An adapter that
  cannot enumerate the VCS's worktree-private state answers indeterminate —
  "I cannot list what removal would destroy" is not clean.

Stashes are the sharp edge that motivated the third claim: in Git, stash refs
and their objects live in the *shared* repository and survive worktree
removal, so no stash check is needed — but that is a fact about one VCS's
layout, and the adapter MUST report it as an implementation-basis fact rather
than the schema assuming it. A VCS whose stashes are workspace-local MUST
treat them as worktree-private state, which blocks.

Ignored content is deliberately *not* this gate's business: the non-negotiable
ignored-content rule of §11 (closed adapter-versioned allowlist, credential
markers, secret patterns) already governs it at apply safety, for both scopes.
Indeterminate on any probe failure, ambiguous output, or timeout.

### 5.3 `vcs_synced`

The first half of "remotely recoverable", decomposed. "Remotely recoverable"
carries two distinct claims: *nothing uncommitted would be lost* (that is
`vcs_clean`) and *everything committed here exists somewhere that survives the
deletion*. `vcs_synced` is the second claim: the candidate's checked-out line
of work — its current head, and the local ref it has checked out — is
contained in a ref that a **prescription-named remote** serves *now*.

Verification MUST be live: the adapter queries the named remote's advertised
refs and passes only when an advertised ref, resolved in the local object
store, is equal to or a descendant of the local head. A local remote-tracking
ref is a cached prior answer and MUST NOT satisfy this gate: it asserts what
the remote served at the last fetch, and a remote whose branch has since been
deleted or rewound is exactly the case where "recoverable" has silently become
false. If the advertised remote ref cannot be resolved locally (the remote is
ahead and its objects are absent), the containment question is unanswerable
without fetching, and the gate is indeterminate — the gate MUST NOT fetch,
because a gate that mutates the repository it is judging is not a read.

A detached head, an unborn branch, or a head with no corresponding remote ref
does not pass. Unreachable, unauthenticated, timed-out: indeterminate.

This gate performs a network read and therefore obeys §10.4's declaration
rules even though the fact it checks is "about" the local repository: the
authority answering is remote. The prescription names the remote; the command
contract declares the read.

### 5.4 `vcs_merged_to`

Passes when the candidate's head is an ancestor of a named remote branch's
currently advertised tip — typically the integration branch. This is the
cheap, VCS-native approximation of "the work was concluded": a merged change
is reachable from the branch it merged into. It needs no code-hosting API and
no credential beyond what the VCS's own remote access already has. Its
semantic limits are stated rather than papered over: it cannot see a change
request closed without merging, cannot distinguish squash-merges whose
original commits are unreachable (a squash-merged branch head is *not* an
ancestor of the integration branch — the gate fails and the candidate is
retained, which is the safe direction and also a real coverage cost), and says
nothing about review state. Indeterminate on the same conditions as
`vcs_synced`, including an unresolvable advertised tip.

### 5.5 `remote_change_request` — the first §10.4 external-fact predicate

The gate Host B's handler actually implements, landed as vocabulary. It obeys
every §10.4 rule, and this section is its concrete specification.

It is an **optional narrowing gate**. An earlier draft of this design made it
mandatory for whole-worktree scope; the owner's accepted rule — no-CR
worktrees may be reclaimed when they carry no local-only work — supersedes
that, and §5.7 records why the change is a choice between two conjunctive
prescriptions rather than a relaxation of any gate's semantics. Everything in
this section, including the no-change-request rule below, applies exactly as
written to any prescription that declares the gate.

**Capability.** `change_request_probe`, on the storage class's adapter surface,
carrying §4 assurance: which service was asked, at which endpoint, with what
authentication basis, and probe freshness. Named generically — "pull request"
is one service's vocabulary for a concept every code-hosting service has.

**Prescription declaration.** The gate's parameters name the remote authority
explicitly:

- `authority.service` — a closed enum of services the binary ships probes for
  (v1: one entry; adding an entry is a minor schema change);
- `authority.endpoint` — the API host, literal;
- `identify_by` — v1 fixed to `"upstream_branch"`: the change request is
  identified as any change request on the repository that the candidate's
  prescription-named remote serves, whose *head* is the candidate's
  checked-out branch on that remote.
- `satisfied_states` — the closed set of states that pass, e.g. `["merged"]`
  or `["merged", "closed"]`.

**Evaluation.**

- The command evaluating it MUST declare the network read in its contract
  (this adds a `network_reads` declaration to the command contract; see open
  questions).
- Exactly one change request found, in a satisfied state: **passed**.
- **No change request found: not passed.** A branch nobody ever opened a
  change request for gives no evidence anyone concluded the work; "the service
  answered and knows nothing" is a definite answer whose content fails the
  gate. This is a fail, not an indeterminate — the distinction matters for §8's
  saturation finding.
- Multiple change requests found: passed only if *every* one is in a
  satisfied state; any other mixture is ambiguous and therefore indeterminate.
- Unreachable, unauthenticated, rate-limited, timed-out, unparseable:
  indeterminate.
- A cached prior answer MUST NOT satisfy the gate, per §10.4, in any form —
  including a previous run's journal, a previous plan, or a local mirror of
  service state.
- Detached head or no upstream: no change request can be identified — not
  passed.

**Authentication** is the honest gap: the probe generally needs a service
credential, `hostctl` has no secrets class yet (§13 is deferred), and this
design MUST NOT smuggle one in. V1 admits exactly two bases: an anonymous read
where the service permits it, or a credential owned and supplied by native
tooling outside `hostctl` (the same posture §9 takes for Git authentication).
The capability's assurance reports which basis is in effect. Where neither is
available the capability is `degraded` or `unavailable`, the gate is
permanently indeterminate, and §8's saturation finding makes that state loud
instead of quiet. A prescription that cannot fund this gate SHOULD use
`vcs_merged_to` instead; the two may also be declared together, since
conjunction only narrows.

### 5.6 Relation to the non-negotiable gates

The §11 non-negotiables apply to both scopes unchanged and are restated here
only where this class sharpens them: never remove tracked files (whole-worktree
scope satisfies this because `vcs_clean` + `vcs_synced` prove every tracked
byte exists in the remote-served history, and the plan's literal actions are
still individually re-checked); **never force-remove a registered worktree**
(§7 defines removal so that no force path exists); ignored-content and
open-handle rules as shipped.

### 5.7 Concluded versus recoverable: why the change-request gate is optional

The owner's accepted rule for Host B is: no-change-request worktrees may be
reclaimed when they carry no local-only work. On its face that contradicts
§5.5's no-CR rule. It does not, because the two rules name two different
safety properties:

- `remote_change_request` establishes that the work was **concluded** —
  somebody finished with it.
- {`worktree_registered`, `vcs_clean`, `vcs_synced`, `active_claim_absent`,
  age} establish that nothing **unrecoverable** would be destroyed — every
  byte the deletion removes either exists in remote-served history, is
  regenerable, or was never recorded work at all (§5.2's broadened clean).

The second property is the one deletion safety actually turns on, and the
owner is choosing it. The temptation is to express the choice as "CR merged
OR fully synced", which is a disjunction across gates and forbidden outright
by §10.2. No disjunction is needed: a class declaring the recoverability set
alone, and a class declaring that set *plus* the change-request gate, are two
conjunctive prescriptions, the second strictly narrower than the first. Every
candidate in either class passes every gate that class declares; nothing is
ever admitted because one of two alternatives held. Monotonicity survives
untouched — adding the CR gate to a written class still only shrinks it.

What the change does move is the schema's mandatory set: `worktree_registered`
remains mandatory for whole-worktree scope and `active_claim_absent` remains
mandatory for `auto` (§6), but `remote_change_request` and `vcs_merged_to`
are narrowing options. A mandatory set is itself policy, and widening what a
prescription MAY express is the direction that deserves scrutiny, so the
consequences are recorded rather than absorbed: the reclaim-under-open-review
case below, the parity inversion in §13, and the recorded-comparison
obligation in §14.

**The case examined hardest**: a clean, fully synced, unclaimed, aged worktree
whose branch has an open, actively reviewed change request. Under the
recoverability set alone, `hostctl` reclaims it. Deletion destroys: no
committed content (live containment, re-checked at apply), no uncommitted or
worktree-private content (§5.2), and nothing the review depends on — the
branch ref, the review discussion, and CI state all live on the remote or in
the shared repository. Re-checkout restores the working copy. The judgement
recorded here is that this is an **inconvenience, not a safety failure**: its
cost is a rebuild and a person's lost bearings, and it scales with rebuild
cost, not with data loss. The designed mitigations are the ones that already
exist — the age gate, a protect marker dropped by whoever wants the worktree
pinned, and a claims document published by whatever drives the review. A
prescription owner who weighs the inconvenience differently declares the
change-request gate; that is what it is for.

## 6. The active-claim gate: `active_claim_absent`

The failure shape is recorded twice already (SPEC §10.4, PLAN M0L and the
revised M2 decisions): a worktree an agent is working in right now — mid-build,
mid-computation, waiting on review — looks to age and to the VCS exactly like
one abandoned last week. Its newest write is old and its contents are
committed. Age asks what happened to it; this gate asks whether anything still
depends on it.

**Vocabulary entry.** `active_claim_absent`, candidate kinds `worktree` (and
admissible later for bounded-tree kinds; the question is not worktree-shaped).
Passes when the named authority affirmatively answers "no current claim" for
the candidate path. Retaining-only: an authority reporting no claim never
makes a candidate eligible; it only fails to block one (§10.4).

**Capability.** `active_claim_probe`, with assurance constraints: the
authority id asked, the protocol version, the document's freshness (age
against its declared TTL, basis `probe`), and coverage (whether the authority
declares it speaks for the candidate's location).

**Mechanism: a published claims document.** The prescription names the
authority as data — an id and a literal filesystem path to a claims document
the authority maintains — never an executable (§10's ban). `hostctl` ships the
document schema and its reader; that is the entire integration surface:

- `claims-v1`: a JSON document containing `authority_id`, `generated_at`
  (UTC RFC 3339), `ttl_seconds`, `coverage_roots` (the absolute paths the
  authority claims to speak for), and `claims`: a list of
  `{path, holder, state}` entries for every location the authority currently
  considers held by non-terminal work.
- The authority MUST write it atomically (write-then-rename) and MUST rewrite
  it *synchronously when work starts or stops*, with the TTL refresh tick as
  backstop rather than primary mechanism — the race window is then a document
  write, not a polling interval.

**Adapter verdicts, fail-closed:**

- Document missing, unreadable, malformed, or older than `generated_at +
  ttl_seconds`: the authority is not answering — **indeterminate**, gate not
  passed. This is the moment a cleanup tool is most likely to delete live
  work (§10.4), and it is exactly the case a claim-marker-file design cannot
  distinguish from "no claim", which is why that design is rejected (§12).
- Candidate outside every `coverage_roots` entry: the authority does not speak
  for it — **indeterminate**.
- Candidate at or below a claimed path, or a claimed path at or below the
  candidate: **claimed**, gate not passed, with the holder in evidence.
- Document fresh, candidate covered, no claim overlaps: **passed**.

**How the agent supervisor answers it, and why the dependency stays thin.**
`agentctl` already knows which executions are non-terminal and where they
work; publishing that as a claims-v1 document is a small addition on *its*
side, prompted by its own configuration. `hostctl` builds, tests, and runs
with no knowledge that `agentctl` exists: it knows only that the prescription
names an authority publishing claims-v1 at a path. A host with no such
authority reports `active_claim_probe` unavailable with evidence and carries
on; the gate is then permanently indeterminate there, which correctly blocks
`auto` for classes that declare it. The dependency runs one way — an authority
opts in to a `hostctl`-published file schema — and its whole width is one JSON
schema.

**Mandatory for `auto`, in both scopes.** Config validation MUST reject
`eligibility: auto` on any policy class using the `worktree_reclaim` handler
that does not declare `active_claim_absent`. This encodes PLAN's revised M2
decision ("a cold class still needs a liveness gate") as a schema rule rather
than a review convention. Attended `apply` MAY proceed on a class without it;
unattended `auto` MUST NOT. The requirement covers `artifacts` scope too:
deleting a mid-review agent's build artifacts forces a rebuild that may be
expensive or, for a stateful build, unrecoverable, and the quiet-but-alive
shape is identical.

## 7. Whole-worktree removal mechanics

Whole-worktree removal MUST remain within the §6 plan model: literal actions,
frozen at plan time, no unbounded external delete primitive. It therefore does
not shell out to the VCS's own removal command — that command is exactly an
unbounded recursive-delete primitive handed a parent path, which §6 forbids —
but it MUST reproduce the safety semantics that command's non-force mode
provides, which the gate set does: `vcs_clean` blocks what the VCS's removal
would refuse, and more.

A candidate's expansion, in order:

1. The worktree tree in safe post-order (deepest first), every entry a literal
   planned action, ending with the worktree directory itself — the existing
   recursive-reclaim rule of §6, unchanged, including candidate-atomic
   admission (whole expansion or none) and candidate-atomic gating (the M2
   dogfood finding: the gate verdict MUST be computed once per candidate and
   MUST NOT be invalidated by the same run's own removals).
2. Last, deregistration: removal of the worktree's admin directory inside its
   repository's metadata area, itself expanded as literal post-order actions.
   The admin path is resolved at plan time from the registration probe and
   carried in the plan like any other target.

The ordering is deliberate. If the run stops between steps 1 and 2, the
repository holds a stale registration for an absent directory — a benign,
visible state the VCS itself can prune, reported by the next doctor as a
finding. The reverse order would manufacture an *unregistered* worktree-shaped
directory, which by §4 this class can then never touch again: a crash would
strand exactly the thing the class exists to remove. The admin directory is
never tracked content, so the tracked-files non-negotiable is not in tension;
the per-action re-check of §6 applies to admin-path actions as to any other.

There is no force path. A worktree that the VCS reports locked, or whose
registration state is in any way ambiguous at the pre-action re-check, is
`skipped_gate`.

## 8. Coverage, and this class's silent-failure shape

The motivating incident was a reaper matching 2 of 76 directories because a
layout change invalidated a hardcoded path list. The worktree equivalent is
sharper, because this class has two extra ways to go quiet:

1. **The layout moves.** Worktrees migrate to a parent directory outside the
   configured roots. The root scan finds nothing; every count is zero.
2. **The marker shape changes.** A VCS version changes how linked worktrees
   are materialised on disk; the scan's recognition fails while the registry
   still knows every worktree.
3. **The external gates saturate.** The change-request authority is
   unreachable, unauthenticated, or rate-limited for weeks; or no claims
   document is ever published. Every matched candidate is retained by
   indeterminacy. Discovery and matching floors are all satisfied, zero
   eligible is healthy by default (§7), and the class reports green while
   doing nothing — the 2-of-76 incident wearing this class's clothes.

The assertions, in order:

- **Floors.** `coverage.min_discovered_items` and `min_matched_items` as in
  §7, where discovered counts worktree candidates found by the scan (and, for
  `artifacts` scope, artifact directories found inside confirmed worktrees,
  matching §7's existing counts vocabulary), and matched counts candidates
  that are VCS-confirmed registered worktrees. Shape 1 fails these floors.
- **Structural reconciliation** (not a config knob): doctor MUST assert that
  every worktree the encountered repositories' registries place under a
  configured root was also found by the scan. A registry entry the scan
  missed is direction-2 drift and fails doctor; shape 2 fails here even when
  absolute counts look plausible. `worktree_outside_scope` findings (§4) are
  reported alongside, as the early-warning form of shape 1. A registry that
  cannot be enumerated makes the assertion indeterminate, which fails closed.
- **Indeterminate saturation**, the new named finding: doctor MUST report,
  per gate, how many matched candidates were retained with that gate
  indeterminate, and a class in which every matched candidate is retained
  *solely* by indeterminate external gates (`vcs_synced`, `vcs_merged_to`,
  `remote_change_request`, `active_claim_absent`) is the finding
  `gate_indeterminate_saturation` and fails doctor. The finding is computed
  over the gates the class **declares**: an optional gate the prescription
  omits has no outcomes and contributes to neither side of the ratio, so a
  class written without `remote_change_request` (§5.7) cannot saturate on it
  and does not look degraded for lacking it. A definite no-CR answer on a
  class that does declare the gate is a *fail*, not an indeterminate (§5.5),
  and likewise never contributes to saturation. This is consistent with
  §7's existing rule that a probe error is indeterminate rather than healthy;
  it extends that rule from "the probe errored this run" to "the authority has
  been effectively absent across the whole candidate set". A candidate
  retained by a *definite* gate answer (young, dirty, unmerged, claimed) never
  contributes to saturation: definite retention is the class working.

`ineffective_reclaim` applies to this class's `auto` runs as to any other.

## 9. Schema fragments

Proposed as part of storage schema **v3** (§10 below explains why a major).
Shape matches §11's existing class policy block; new members are `destroy`
and the gate entries. Illustrative values, public-first paths elided:

```json
{"classes": {
  "worktrees": {
    "eligibility": "review",
    "handler": "worktree_reclaim",
    "handler_parameters": {
      "discovery": {"worktree_max_depth": 2}
    },
    "destroy": {"scope": "worktree"},
    "roots": [{"path": "<worktree parent directory>", "max_depth": 1}],
    "name_globs": ["*"],
    "protect_markers": [".hostctl-keep"],
    "age": {"source": "recursive", "min_age_hours": 168},
    "worktree_registered": {},
    "vcs_clean": {"untracked": "block"},
    "vcs_synced": {"remote": "origin"},
    "active_claim_absent": {
      "authority": {"id": "agent-supervisor",
                    "protocol": "claims-v1",
                    "document": "<absolute path to claims document>"}
    },
    "coverage": {"min_discovered_items": 1, "min_matched_items": 1},
    "description": "Remove concluded, remotely contained, unclaimed linked worktrees"
  },

  "worktree-artifacts": {
    "eligibility": "auto",
    "handler": "worktree_reclaim",
    "handler_parameters": {
      "discovery": {"worktree_max_depth": 2, "artifact_max_depth": 4,
                    "prune_at_artifact_match": true}
    },
    "destroy": {"scope": "artifacts",
                "artifact_names": ["node_modules", ".build", "DerivedData",
                                   "Pods", ".dart_tool", "build"]},
    "roots": [{"path": "<worktree parent directory>", "max_depth": 1}],
    "age": {"source": "recursive", "min_age_hours": 72},
    "worktree_registered": {},
    "active_claim_absent": {
      "authority": {"id": "agent-supervisor",
                    "protocol": "claims-v1",
                    "document": "<absolute path to claims document>"}
    },
    "coverage": {"min_discovered_items": 5, "min_matched_items": 5},
    "description": "Reclaim build artifacts inside retained linked worktrees"
  }
}}
```

Placement notes, against §10.3:

- `destroy` is top-level policy, next to Selection. `destroy.scope` decides
  whether the worktree itself is destroyable; `destroy.artifact_names` (only
  valid, and required, when scope is `artifacts`) names the destroyable
  descendants. Both are exactly the kind of field the audit rule requires a
  reviewer to find without reading handler parameters.
- `handler_parameters.discovery` retains only staging mechanics: depths and
  pruning. The current v2 `staged_worktrees` mode carries `artifact_names`
  and `worktree_marker` inside discovery; the first is what-may-be-destroyed
  in handler parameters (the same defect class as `sub_actions.relative_globs`)
  and the second becomes adapter knowledge (§4) rather than prescription data.
  Both are superseded.
- The gate entries are top-level named members, matching how `age`,
  `retention`, and `sentinels` already sit in v2, so a v3 reviewer audits one
  flat region.
- The `worktrees` example above is the owner's chosen prescription: the
  recoverability set of §5.7, without a change-request gate. A prescription
  that also wants "concluded" adds the narrowing gate as another top-level
  member:

  ```json
  "remote_change_request": {
    "authority": {"service": "<service enum>", "endpoint": "<api host>"},
    "identify_by": "upstream_branch",
    "satisfied_states": ["merged"]
  }
  ```

  Declaring it can only shrink the class (§10.2); omitting it is not a
  degraded configuration and MUST NOT warn.
- Coverage floors on the artifacts class are set high enough to catch the
  recorded three-of-six artifact-name blindness pattern only if the names are
  right; the reconciliation assertion of §8, which is structural rather than
  configured, is what catches marker and layout drift regardless.

Capabilities added or refined on the storage adapter surface:

- `worktree_reclaim` (exists in §11's list): refined to mean "this adapter can
  execute the `worktree_reclaim` handler for the declared scopes", with
  constraints naming the VCS adapter in use, its registration-probe evidence,
  and which `destroy.scope` values are supported.
- `change_request_probe` (new): §5.5.
- `active_claim_probe` (new): §6.
- `clone_backed_copy` (exists): unused by this design; retained untouched. It
  belongs to a future relocate-rather-than-delete action and nothing here
  supersedes it.

## 10. Versioning: why a major, and what it pays down

Adding the handler, the candidate kind, the gates, and the capabilities is,
by §10.5, a minor change. The major is forced by two supersessions this design
should not ship without:

1. `discovery.mode: "staged_worktrees"` is replaced by the `worktree_reclaim`
   handler, and its `artifact_names` selection moves out of handler
   parameters into `destroy`. Removing or changing the semantics of existing
   vocabulary is a major change (§10.5).
2. §11 already records the `sub_actions.relative_globs` audit-rule debt with
   the obligation that "the next storage schema major MUST move
   what-may-be-destroyed fields out of handler parameters". This is that
   major; shipping it without paying that debt would knowingly schedule a
   third major for a second instance of the same defect. `sub_actions`
   destroyable-descendant globs move into the same `destroy` member
   (`destroy.relative_globs` for bounded-tree kinds), which unifies the "what
   dies inside a retained candidate" concept across candidate kinds.

Migration is the existing §10.5 machinery: v2 prescriptions remain readable by
binaries that accept v2; a v3 binary rejects unknown-vocabulary v3 documents
as `malformed`; recorded plan digests are unaffected because plans bind their
own schema versions.

## 11. Evolvability

**The next VCS.** Everything prescription-visible is VCS-neutral by
construction: the candidate-kind facts are *registered to an identified
repository*, *checked-out line of work*, *clean*, *head contained in a named
remote's advertised ref*, *ancestor of a named remote branch*. A second VCS
(one whose working copies are workspace-shaped rather than git-shaped) adds a
compiled VCS adapter implementing the registration probe, the cleanliness
probe, and the two remote-containment probes, plus capability evidence — no
schema change. The one place git leaks into this document is illustrative
(the `.git`-file marker in §4, the admin-directory location in §7); both are
adapter behaviour, not schema. What a genuinely different VCS would strain is
the *line of work* concept behind `identify_by: "upstream_branch"`; a VCS with
no branch-shaped upstream would need a new `identify_by` enum value, which is
minor.

**The next code-hosting authority.** A new `authority.service` enum value and
its compiled probe: minor. The gate's states vocabulary (`merged`, `closed`,
`open`, `draft`) is deliberately the small intersection every such service
has.

**The next claim authority.** Zero `hostctl` changes: implement claims-v1,
be named in a prescription.

**Darwin-shaped residue.** None found in the schema: open-handle probing via
`lsof` is already per-adapter, and nothing above depends on APFS, launchd, or
path conventions. The claims-document and registry probes are plain files and
subprocess reads that the Linux adapter implements identically. The design
does not require a schema break for the second platform; M2L remains the
place that claim is tested rather than asserted.

## 12. Rejected alternatives

- **Two classes, one per incumbent shape.** Each interface would be derived
  from one implementation — the §3 costume failure — and the entire gate
  vocabulary would be duplicated to vary a single field. Rejected in §3.
- **Adopting Host B's shape: an opaque `worktrees` handler holding the gates.**
  Fails §10.3 by construction and is the anti-pattern this design exists to
  fix. It would also make the cutover comparison unfalsifiable: two opaque
  handlers can only be compared by their outputs, never by their stated
  policies.
- **VCS registry as Scope.** Makes scope computed and non-enumerable,
  violating §10.1, and lets a `worktree add` anywhere on the host silently
  widen the destroyable set. The registry instead confirms candidates and
  feeds the reconciliation assertion; registered-outside-roots is a finding.
- **Satisfying `vcs_synced` from local remote-tracking refs.** A cached prior
  answer: it asserts what the remote served at the last fetch. The failure it
  hides — a remote branch deleted or rewound since — is precisely the case
  where "remotely recoverable" has become false. §10.4's no-cache rule is
  applied even though this gate predates the vocabulary entry that named it.
- **Shelling out to the VCS's own worktree-removal command.** It is an
  unbounded recursive-delete primitive handed a parent path, which §6
  forbids; its deletions would be invisible to the plan, the journal, and the
  per-action re-check. Its non-force safety semantics are instead reproduced
  by the gate set, and its bookkeeping by the planned admin-directory removal.
- **Claim marker files (protect-marker style) for active claims.** A marker's
  absence cannot distinguish "no claim" from "the authority is down or was
  never installed", so the design would fail open at exactly the moment §10.4
  says failing open is most dangerous; crashed authorities also strand stale
  claims indefinitely. The published document distinguishes all three states
  (fresh-and-silent, stale, absent) and carries its own coverage declaration.
  Protect markers remain correct for what they are: durable human intent, not
  liveness.
- **A resident claim-query socket or RPC into the agent supervisor.** Requires
  the authority to run a daemon, makes `hostctl` hold a connection to a named
  tool, and widens the dependency from one file schema to a protocol
  lifecycle. Rejected for the same reasons §12 (SPEC) rejects resident
  processes generally.
- **Service-named vocabulary (`pr_merged`, `github_*`).** A predicate named
  after one service is that service's shape wearing a costume; §10.4 already
  rejects tool-named predicates for the claim family and the same rule is
  applied to the change-request family.
- **Expressing the owner's no-CR rule as "change request concluded OR fully
  synced".** A disjunction across gates, forbidden outright by §10.2, and the
  clearest illustration of why the ban exists: the `or` reads like a safety
  argument while quietly widening one. The rule needs no disjunction — §5.7
  resolves it as two conjunctive prescriptions of different width, with the
  owner choosing the broader one — so the forbidden construct was never the
  only way to say it.
- **Keeping `remote_change_request` mandatory against the owner's rule.** The
  first draft's position. Rejected because the property it enforces
  ("concluded") is not the property whole-worktree deletion safety turns on
  ("recoverable", §5.7), and a mandatory gate that outruns its safety
  argument teaches prescription authors that mandatory sets are negotiable —
  worse for the schema's authority than an honest optional gate with recorded
  consequences.
- **Making the active-claim gate optional for `auto` on `artifacts` scope.**
  Tempting because the blast radius is regenerable, but the quiet-but-alive
  shape is identical, the recorded M2 decision demands the gate for the
  worktree-artifact class explicitly, and a schema rule is cheaper than a
  review convention that must be re-argued per prescription.

## 13. Honest weaknesses and accepted risks

- **Plan latency is the price of live external gates.** The incumbent's
  whole-plan run on Host B is dominated by per-branch remote lookups and was
  measured in tens of minutes. `hostctl` inherits that cost for exactly the
  candidates that reach the external gates. Mitigations are real but partial:
  gates are conjunctive, so cheap definite gates (age, clean) SHOULD be
  evaluated first and spare most candidates the network; probe budgets bound
  each predicate; and the §6 plan TTL is the hard ceiling — a plan that takes
  longer to build than it lives is unusable, and this class could plausibly
  approach that on a host with many concluded worktrees. If dogfood shows it,
  the answer is a budget/eligibility trade recorded then, not designed now.
- **Indeterminate saturation is detected, not solved.** An unfunded or
  rate-limited change-request probe makes the class permanently inert, loudly.
  Loud inertness is the designed behaviour and still a worse outcome than
  working; the real fix is the authentication story, which is out of scope
  until the secrets class exists.
- **The parity risk has inverted, into the more dangerous direction.** The
  first draft worried `hostctl` would be *stricter* than the incumbent (no-CR
  worktrees never reclaimed). Under the owner's chosen prescription (§5.7,
  §9) `hostctl` may now be *broader*: it will produce candidates the
  incumbent's "PR gates" retain — no-CR worktrees that are clean and synced.
  M1's comparison rule says any hostctl-only target blocks acceptance, and
  that rule is kept, not waived: every hostctl-only target in the recorded
  comparison must be individually attributable to the owner's stated rule,
  and the attribution belongs in a recorded decision document (the
  artifact-names decision kept with the host's comparison evidence is the
  precedent — a
  deliberate divergence is recorded as one, never discovered at apply time).
  Until that bundle and decision exist, the whole-worktree class MUST remain
  `eligibility: review`. (§14.1.)
- **Reclaim under open review is an accepted risk, by owner decision.** A
  clean, synced, unclaimed, aged worktree with an open change request is
  eligible under the chosen prescription. §5.7 records why this is judged an
  inconvenience rather than a safety failure and what mitigates it; it is
  still a behaviour the incumbent does not have, someone will trip over it,
  and the answer at that moment is a protect marker, a published claim, or
  declaring the narrowing gate — not an emergency schema change.
- **§5.2's worktree-private-state enumeration is one VCS deep.** The
  broadened clean gate (in-progress operations, private refs, stash
  locality) is specified from Git's layout. The categories are believed
  VCS-neutral; the enumeration behind them is not proven so, and a second
  VCS adapter is what tests whether "list what removal would destroy" is
  answerable elsewhere. Fail-closed keeps the gap safe — an adapter that
  cannot enumerate answers indeterminate — at the usual cost: safe means
  inert, not correct.
- **Squash-merge blindness in `vcs_merged_to`.** Squash-merged branches fail
  the ancestry check and are retained forever by that gate. Safe direction,
  real coverage cost; prescriptions on squash-merge repositories need the
  change-request gate to conclude anything.
- **The claims document is freshness-windowed, not transactional.** A claim
  created between the authority's document write and `hostctl`'s pre-action
  re-check is invisible for one write-latency window. The §6 immediate
  re-check re-reads the document per candidate, and the synchronous-write
  requirement makes the window milliseconds rather than a polling interval,
  but the window is not zero and no file protocol closes it. Accepted; a
  protocol that closes it is the rejected resident socket.
- **The synchronous-write requirement on claim authorities is a convention
  `hostctl` cannot enforce.** A lazy authority that only refresh-ticks widens
  the race to its tick interval and `hostctl` cannot tell. The capability
  reports document freshness, not authority diligence.
- **Unregistered worktree-shaped directories become unreclaimable by this
  class.** By §4 they can never pass `worktree_registered`; a host that
  accumulates orphans needs a human or a deliberately-scoped bounded-tree
  class. The safe direction, and a real gap someone will eventually feel.
- **One instance deep, again.** The VCS-neutral fact set is derived from one
  VCS, the claims protocol from one intended authority, the service enum from
  one service. §3's own logic says these abstractions are unproven until a
  second implementation arrives; the design keeps them small so the second
  implementation can bend them cheaply.
- **Two-scope validation coupling.** `destroy.scope` changes which gates are
  mandatory (`worktree_registered`, and `active_claim_absent` under `auto`),
  which is a new kind of cross-field schema rule. It is stated in the schema
  and tested, but it is more coupled than any v2 validation, and each future
  scope value multiplies the table.

## 14. What cannot be verified without a real host

Scheduled as dogfood, not assumed:

1. **Host B's actual gate semantics, now compared against the owner's chosen
   prescription.** The incumbent's handler is opaque; its description says
   "Git and PR gates" and nothing says whether that means merged-only,
   merged-or-closed, or how a no-change-request branch is treated. A recorded
   comparison bundle of the incumbent's worktree-class dry-run against
   `hostctl`'s candidate set — the same discipline as M1 — MUST be recorded
   before the class leaves `review`, and it is now expected to show
   hostctl-only targets (§13's inverted parity risk): the bundle's job is to
   prove every one of them is a no-CR-but-recoverable worktree the owner's
   rule covers, and to catch any that is not. `satisfied_states` defaults
   for prescriptions that do declare the CR gate remain inferred until the
   same bundle observes the incumbent's actual behaviour.
2. **Change-request probe latency and rate-limit behaviour** against the real
   service at Host B's real worktree count, and whether a full plan fits
   inside its own TTL.
3. **The claims protocol under a real agent supervisor**: synchronous-write
   latency, the observed race window, and behaviour across supervisor restarts
   and crashes (does a crashed supervisor leave a fresh-looking document?).
4. **Registration and admin-directory resolution on real repositories**:
   detached-head worktrees, locked worktrees, worktrees on a different volume
   from their repository, repositories with submodules, and pruned-but-present
   directories. Unit fixtures exist for the happy shapes; the strange ones are
   found on hosts.
5. **Host A comparison under tier1's print cap.** The artifact reaper's
   `--limit` is not echoed in stdout, so a comparison window where eligible
   exceeds the cap yields an incomplete incumbent path set by construction;
   the recorded bundle must either bound eligible below the cap or record the
   truncation explicitly, per the existing incumbent-parser rules.
6. **Reconciliation assertion behaviour on a live host**, where worktrees are
   created and removed during the observation window — the same quiescence
   problem M1 recorded for the temp class, expected milder here because the
   class is cold, but expected is not recorded.

## 15. Open questions handed back

1. **Command-contract `network_reads` declaration.** §10.4 requires
   external-fact gates to be evaluated only by commands whose contract
   declares the network read; the command contract has no such field today.
   Its shape (per-command? per-class-per-command?) and its CI enforcement
   belong to the contract table, not this class design.
2. **Authentication for the change-request probe** beyond "native tooling owns
   it". The secrets class is no longer deferred and is now the intended
   funder; the requirements this design imposes on it are stated to the
   secrets-class brief separately, and the capability's assurance meanwhile
   reports the anonymous-or-native basis of §5.5.
3. **Timing of storage schema v3**, given that it also carries the
   `sub_actions` migration and therefore the migration machinery.
4. **The claims-v1 publishing side** is a request to the agent supervisor's
   project, made through its own review process; this design fixes only the
   document schema `hostctl` reads.
5. **Whether `gate_indeterminate_saturation` generalises** to non-worktree
   classes with external gates (it should, as a §7 rule rather than a class
   rule) — proposed here narrowly to avoid amending §7 from a class design.

## 16. Stale-worktree rules (2026-10)

Four additive, host-agnostic rules unclog classes whose candidates are kept
forever by shapes that are not unique work. All are vocabulary members under
§10: no host branch, no executable hook, and every destructive path still
verifies preservation or fails closed.

1. **Ignorable untracked artifacts** (`destroy.ignorable_untracked`). A
   destroy-scoped candidate whose untracked set consists entirely of paths
   matching the configured patterns — an agent brief directory, a marker
   file — is not kept by them. Any other untracked or dirty content still
   blocks or salvages exactly as before, and a probe failure keeps the tree.
   The judge's host pass honours the same list, so an artifact-only tree with
   concluded work is decided mechanically, without a model slot.
2. **Delivered work counts as pushed** (`vcs_synced.merged_work`). A squash
   or rebase merge delivers a branch's changes to the default branch without
   preserving its commits, so containment alone keeps such trees forever.
   When prescribed, a candidate whose head fails containment may still pass
   the sync gate on live delivered-work proof: exact HEAD-tree
   equality with the prescribed remote's live default tip, and
   optionally a merged GitHub pull request whose recorded and advertised head
   equal local HEAD exactly. The PR-head preservation proof remains valid
   after later mainline changes or reverts and requires no tip-tree equality. Admission never
   fetches; proofs needing absent local objects answer "not delivered" and
   the tree stays kept. A detached head is no longer an automatic sync
   failure: containment decides it, because a detached review tree at a
   commit a live ref contains is provably preserved.
3. **Old unique work is salvaged, then reclaimed**
   (`destroy.unique_work_salvage_after_hours`, judged classes with patch
   salvage only). A clean tree whose completion is unresolved, that no
   advertised remote ref preserves, and that has been idle past the
   prescribed age, is decided `reclaim` by the host pass: removal first
   writes a verified bundle containing the unique commits (an aggregate
   binary patch against the prescribed remote's default-branch merge base,
   listed in the manifest) plus uncommitted content, and a removal that
   cannot produce that bundle fails closed and keeps the tree. The salvage
   bundle schema grows `remote`, `unique_commits`, `commits_base`,
   `commits_patch_sha256`, and `commits_patch_size`; the complete registered tree is then retained under the bundle as
   `worktree/`, so late writes survive. This reclaims the active path, not disk
   space; recovery worktrees have no automatic deletion policy.
Delivered clean trees now use native non-force removal after final host gates
and a permanent `refs/hostctl/reclaimed/` HEAD pin. Holding native `HEAD.lock`
protects detached HEAD publication during pinning and removal. Ignored build
output is removed with the tree. Literal artifact-only trees first publish a
verified bundle and archive the actual artifact inodes, then repeat local
ignored-content/credential and open-handle/cwd probes immediately before the
same non-force removal. No archive or remote IO follows those final probes.
Merged PR identities and proven heads are recorded in verified pin reflogs. Unknown content causes native refusal. Unique or dirty trees
retain the full registered recovery behavior and report zero reclaimed bytes;
artifact deletion reports measured bytes less retained archive bytes. Pins are
never automatically pruned; retention needs a later reviewed change.

4. **Throughput scales with backlog.** One `git worktree list` enumeration
   per repository is shared across a class's discovery and candidate gates
   (an invocation-scoped cache; apply-time rechecks keep probing live), so a
   class with hundreds of linked worktrees stops spending its deadline on
   duplicate subprocesses. The judge's evidence pass scales from its 150
   floor to the whole backlog up to a 600 ceiling, collects with a small
   worker pool, and host-decided verdicts still never consume `max_items`
   slots; the `max_items` protocol bound rose to 200 for the model batch.

`storage preview` is the read-only companion: one row per candidate with the
decision the current prescription would take, the reason, and — for judged
classes — the mechanical verdicts the next judge run would publish, predicted
from live evidence without fetching or writing.
