# hostctl — build plan

`VISION.md` states where this is going. `SPEC.md` is the contract. This document
is the order in which the contract gets earned.

Sequenced so that every stage is dogfoodable and no stage can damage a host
before the stage that proves it reads the host correctly.

The ordering principle is **earn the right to mutate**. `hostctl` does not write
to a host until a recorded comparison on that host shows that its observations
and candidate set agree with the incumbent authority. Passing unit tests is
necessary but is not parity.

**The parity bar applies to every class, without exception.** It is not reserved
for classes that delete things. A read-only class still has to prove it reads
correctly on a real host before anything is permitted to depend on it, because
a wrong reading that nobody checked is how the motivating incident happened in
the first place. Where a class has no incumbent to compare against, the bar is
met by comparing against the platform's own authoritative tooling; where even
that does not exist, the class is not ready to be specified (SPEC §3).

Every milestone leaves a comparison bundle containing host id, UTC interval,
hostctl binary digest and version, adapter id/version, config path/commit/content
digest and state, command lines, exit codes, raw JSON outputs, normalized
comparison, and before/after evidence. A bundle with redacted or missing fields
states that explicitly. "Agrees", "unchanged", and "without incident" below
mean a checked assertion in that bundle, not reviewer judgment from a terminal
transcript.

That bundle is a produced artifact, not a description: `make bundle RECIPE=...
OUT=...` records one from a recipe committed beforehand. Real-host recipes,
bundles, and the raw output their digests are taken over live in the host
owner's private config repository and are re-checked there with `make
check-bundles BUNDLES=<dir>`; `docs/comparison/` holds the tooling's
documentation and one synthetic worked example.
`docs/comparison/README.md` explains the run procedure and why quiescence is
gated structurally and per class rather than by demanding a byte-for-byte
unchanged inventory, which no window on a working machine could satisfy.

## Host roles

This document names roles, not machines. Real host identifiers, absolute paths,
and incumbent tool names appear only in recorded evidence, and the mapping from
role to machine lives in the private prescription repository.
The constraint is deliberate: a plan that reaches for one specific machine every
time it needs an example tends to be describing that machine rather than a
contract.

| Role | Platform | Incumbent authority |
|---|---|---|
| **Host A** | macOS, APFS | a set of five independently written, scheduled single-purpose reapers |
| **Host B** | macOS, APFS | one config-driven reclaim tool with its own prescription file |
| **Host L** | headless Linux, ext4 on LVM | none |

Real-host comparison evidence keeps its real host labels, because renaming
recorded evidence would break the traceability that makes it evidence. It is
therefore kept in the host owner's private config repository rather than
published here (SPEC §14.1).

The two Mac incumbents are structurally different on purpose. Deriving the
interface from both is what stops it from being either one's shape wearing a
costume, and Host L exists to stop the contract from being Darwin-shaped.

## Status at a glance

| Milestone | State |
|---|---|
| M0 — contract kernel, read-only Darwin parity | criterion 1 recorded with two clauses explicitly unmet; 2–5 unrecorded |
| M0L — headless Linux contract check | criteria 1 and 2 met and CI-gated; 3 not met |
| M1 — planning and direction-2 drift | Host A half recorded; Host B parser and recipe landed, binaries shipped, first Host B recording in progress |
| M2 — bounded Darwin mutation | mutating apply, safety gates, candidate-atomic gating and journal rotation implemented; both dogfood defects fixed and re-dogfooded |
| M2L — bounded headless Linux mutation | tree removal, in-worktree build-output removal and whole-worktree removal run the shared apply gates over a fail-closed `/proc` open-handle probe; container scenarios exercised; real-host comparison bundle not yet recorded |
| M3 — typed fleet collection | not started |
| M4 — supervisor class and self-scheduling | accepted on Host B; the hostctl unit is live, a real tick and live reverse/forward exercise are recorded, and the exact incumbent remains parked and re-enableable |
| M5 — first cutover | accepted on Host B for the five prescribed classes; storage, secrets, packages, managed-files, and services each have recorded evidence and an explicit retained-authority split |
| M6 — secrets class | accepted on headed Darwin and headless Linux; promptless disposable-authority write evidence qualifies the implementation, while login-Keychain Background delivery truthfully remains outside v1 |
| M7 — packages read contract | accepted on headed Darwin and headless Linux; Host B ownership reversal through the retained Homebrew declaration is recorded |
| M8/M9 — managed-files read, mutation, and reversal | accepted on headed Darwin and headless Linux; Host B forward/reverse/forward evidence is recorded |
| M10 — retained native services read contract | accepted on launchd and systemd-user; Host B aggregate-incumbent reversal is recorded and the five native units remain launchd-owned |
| M11 — toolchains read-only projection | candidate only; public-first boundary and admission criteria are recorded in `docs/design-toolchains-class.md`; no implementation or graduation is claimed |

## M0 — contract kernel and read-only Darwin parity

Scope: the normative schemas and exit table; `context`, `capabilities`,
`storage status`, `storage inventory`, direction-1 `storage doctor`, `schema`,
and `version`; shared locking; config-source state handling. No M0 command may
create a cache, receipt, lock file, plan file, or observation record. The
Darwin adapter is `storage/darwin-apfs`.

M0 is accepted when all of the following are recorded on Host B:

1. Against one captured observation window, normalized `hostctl storage status`
   and the incumbent's status command have equal container identity, free and
   used bytes within a tolerance fixed before the run and no larger than the
   measured intervening allocation delta plus one filesystem allocation unit,
   volume membership, warn/critical thresholds, and growth-rate window and
   value. Every unequal or unavailable field has a stable finding code and
   evidence; omission is not agreement.
2. Capability-schema tests reject an adapter that omits a baseline assurance,
   labels an inferred/configured value as probed, uses expired evidence, or
   reports `supported` after a probe timeout. On the host, `shared_free_pool` is
   directly evidenced for APFS siblings and `clonefile` states the same-device
   constraint and its basis.
3. A checked translation table maps each overlapping incumbent doctor finding to
   a hostctl code. On the same fixture and then on the host, the sets are equal
   after translation. Added hostctl findings are enumerated and justified; an
   empty hostctl result cannot pass merely because comparison was skipped.
4. For each config state `ready`, `absent`, `malformed`, `host_mismatch`,
   `dirty`, and `stale`, table tests assert the allowed fields, exit code, and
   absence of mutation. Factual status/inventory remain available without
   prescription defaults; plan/apply/doctor prescription agreement fail as
   specified.
5. A filesystem and process snapshot taken before and after proves no created,
   removed, or content/metadata-changed path in the config repo, configured
   storage roots, hostctl state/runtime paths, or supervisor domains. The
   allowlist contains only artifacts created by the external test harness.

### Recorded

Criterion 1 is recorded as a bundle, kept with its findings in Host B's private
config repository. Container identity, total capacity, and volume count agree; free
and used bytes differ by four allocation units against a tolerance fixed
beforehand from a ten-sample calibration.

Two clauses of criterion 1 are **not** satisfied, and the bundle says so rather
than omitting them. Growth rate is a recorded, explained disagreement: hostctl
labels a 1.28-second window `short_noisy` where the incumbent differences two
close samples and reports the result as fact. The warn/critical thresholds
cannot be machine-compared because the incumbent's JSON does not publish them;
they agree by hand against its human-readable output, which the bundle captures
as digested evidence.

Criteria 2 through 5 remain unrecorded in bundle form.

### Delivery constraint on a host with no toolchain

Host B has no Go toolchain, and both Macs are `darwin/arm64`, so its binary is
built on Host A and shipped. Shipping MUST follow the sequence: copy to a
temporary path, remove the old file, move the new one into place, then
`codesign --force -s -`. macOS caches code signatures per inode and sends
`SIGKILL`/`OS_REASON_CODESIGNING` to processes spawned from a binary that was
overwritten in place — this has already cost one debugging cycle on an unrelated
service. Overwriting in place is not a valid deploy step.

M0 does not modify the incumbent; it remains Host B's acting authority.

## M0L — headless Linux contract check

This milestone prevents a Darwin-shaped contract from becoming v1 by accident.
It implements the same read-only slice with `storage/linux-fs` on a real
headless Linux host with no GUI session. It does not claim parity with either
Mac incumbent.

Accepted when:

1. The same golden command/envelope/exit/config-state tests pass unchanged on
   Darwin and Linux. Platform-specific facts appear only in typed capability
   constraints or class results, not in envelope shape or command grammar.
2. Tests cover a mount with independent free space and, where available, a
   shared/thin-provisioned or containerized filesystem. Unknown allocation,
   reflink, open-handle, privilege, or durability properties are degraded or
   unavailable with evidence; none are inferred from OS name or command
   presence.
3. Paths, device identity, advisory locking, permission failure, symlink
   traversal, disappearing mounts, and probe timeout have Linux fixtures. Every
   ambiguous probe fails closed, and the full read-only snapshot check from M0
   passes.

M0 and M0L establish the portable contract kernel. V1 schemas are not frozen
until M1 also records both Mac reference implementations.

### Recorded

See `docs/m0l-pve1.md`.

Criterion 1 is met and now **gated rather than asserted**: `make test-linux`
runs the whole suite inside a Linux container and `make ci` includes it. Running
it the first time is what found a fixture that committed using whatever git
identity the developer's ambient global config supplied — green on one machine,
impossible anywhere else. Envelope shape and command grammar are identical
across platforms, and the whole read-only surface returned exit 0 with empty
stderr.

Criterion 2 is met for a mount with independent free space and a shared
allocation pool. The adapter reports the filesystem and the volume group behind
it as separate measured facts, and reports `open_handle_probe` and thin-pool
allocation as unknown with evidence rather than inferring them. Two defects were
fixed off the back of it: a stale LVM `--config` control that current LVM
rejects on stderr while still exiting 0, and a `doctor` verdict that did not
state when a pool behind the measured capacity went unmeasured.

Criterion 3 is **not** met. Permission failure, symlink traversal, disappearing
mounts, and probe timeout have unit fixtures but were not provoked against a
real host.

**Open, and blocking any move of a Linux class to `auto`.** On Host L, every
candidate its aged-temp class matches is a per-service private temporary
directory belonging to a *running* service, including one whose loss would be
serious. They pass the age gate because those services have been up for weeks,
and the only gate retaining them is `eligibility: review`. The Linux adapter now
scans process `cwd`, `root`, and file-descriptor links and refuses apply when any
still-existing process cannot be inspected; a process proven to have vanished
during the scan is the only skipped process. Capability admission runs the same
visibility scan, so merely listing `/proc` cannot advertise `class_apply` as
supported. This closes the false-safe implementation gap but does not qualify a
Linux class for `auto`: the complete-visibility case and target races remain to
be exercised and recorded on a real headless host. Age is the wrong question to
ask about a directory whose lifetime is a service's lifetime.

## M1 — planning and direction-2 drift, still read-only

Scope: `storage plan`, complete plan schema/digest validation, and `storage
doctor` coverage assertions from SPEC §7. `plan` emits its artifact on stdout;
only the external harness writes comparison bundles or plan files.

Accepted when:

1. In a verified quiescent window on Host B, with equal pre/post inventory
   digests, the normalized hostctl target identity/path set is a subset of the
   incumbent's plan. In an equivalent window on Host A, each of the incumbent
   reapers' discovery, selector, eligibility, and safety-gate behavior maps to a
   hostctl field or an explicit unsupported constraint. Differences are
   machine-readable by target and reason. Any hostctl-only target blocks
   acceptance; a window whose inventory digest changed is discarded rather than
   explained after the fact.
2. Schema tests prove canonical JSON produces a stable digest and any mutation
   of a bound field changes it. Apply validation rejects wrong host, class,
   config content, adapter major version, capability digest, future timestamp,
   expiry, malformed target identity, and every truncated plan before an action
   callback can run.
3. A table-driven test recreates the motivating layout failure: a fixture with
   76 discovered and matched entries passes its configured floors, while layouts
   exposing 2 and 0 matches fail direction 2 even though the root exists.
   Separate fixtures prove that zero *eligible* items can be healthy, expired
   `allow_no_matches` fails, and a permission/probe error is `indeterminate` and
   nonzero rather than healthy.
4. Two simultaneous planners obtain shared locks and deterministic snapshots; an
   exclusive-lock fixture causes a reported refusal with no partial plan and no
   silent wait. Process death releases the lock on both supported platforms.
5. A reference matrix names the evidence from both incumbents for every v1
   storage field, capability, gate, and outcome. A shape present in only one
   implementation is either generalized with evidence from the other or marked
   adapter-specific; it cannot silently become the common interface.

The v1 storage schemas freeze only after all five criteria pass.

### Recorded

The Host A half of criterion 1 has been recorded once; the bundle is kept in
Host A's private config repository.
**It does not accept M1**, and two of the three reasons are about the criteria
rather than the run.

- One class agrees exactly: 23 discovered and 0 eligible on both sides.
- The worktree-artifact class disagrees by one discovered artifact, and the
  cause is a **prescription defect rather than a hostctl defect**: its declared
  artifact-name list covers three of the incumbent's six, so hostctl is blind to
  exactly the path shape behind the motivating 2-of-76 incident. The coverage
  floors do not catch it, because the floor is satisfied by the names it does
  find. Acceptance is blocked until the prescription is corrected and the
  comparison re-recorded. An artifact-names decision record, kept with Host A's
  comparison evidence, says why the obvious widening is refused by hostctl and
  what has to be decided instead.
- The temp-directory class is indeterminate: it moved between the plan taken
  before the incumbent ran and the plan taken after. That is a measurement of
  the class, and it corroborates the revised M2 decision below.

Criterion 1's Host B half is not recorded as a *class* comparison, but the
reason previously given here was wrong and is worth correcting rather than
quietly fixing. This document said the incumbent's plan command takes around
twenty-five minutes and therefore could not be bracketed twice per class. That
is true only of the incumbent's *whole* plan, which includes a worktree-reclaim
class `hostctl` does not prescribe and whose cost is dominated by per-branch
lookups against a remote code-hosting service.

Scoped to the three classes the two implementations actually share, the same
command completes in **41.5 seconds** and yields 3096 candidates (measured on
Host B, 2026-08-20). That is comfortably bracketable. Scoping is also the
*correct* comparison: a class present in only one implementation is a coverage
gap, recorded as such, not a per-class disagreement to be discovered by
diffing candidate sets.

So Host B's half of criterion 1 is unblocked and is now a recording task rather
than a harness problem. The coverage gap — that `hostctl` has no whole-worktree
class, and no handler shape for one — remains open and is tracked separately.

## Decisions of 2026-08-21 — one fleet operator surface

The owner has ruled that `hostctl` is the single operator surface for every
fleet host, not only the storage class. The destination is functional coverage
of everything the Host B incumbent does for that machine — reclaim, desired
state, secrets, local runtimes, containers, machines, network bootstrap, and
doctor/inventory — expressed as portable classes, not as a copy of that
incumbent's command names or Mac-only mechanisms.

Two consequences follow and do not relax any earlier rule:

- **Mac and Linux are the v1 platforms.** A headless Linux host is a first-class
  caller of the same binary, envelope, and verbs. A capability that cannot be
  provided there is `unavailable` with evidence, never a missing subcommand and
  never a Darwin-shaped fallback.
- **SPEC §3 still admits the class.** An interface is specified only once two
  independent implementations exist to derive it from. Pins, paths, model names,
  and which control plane a host runs belong in the private prescription
  repository. A verb named after one product on one laptop is a design failure.

This does not change the earn-the-right sequence. Storage remains the first
acting-authority class. Later classes still graduate typed-read → recorded
comparison → plan → dry-run → mutation, each against the authority that manages
that domain today.

## Decisions of 2026-08-21 — full cutover, and the worktree class

The owner has ruled out a partial cutover. `hostctl` replaces the incumbent on
Host B for **every** class it prescribes, or the cutover does not happen. Two
consequences reorder this plan.

**The worktree class moved from the tail to the critical path.** It is designed
in `docs/design-worktree-class.md` and specified in SPEC §11.1–§11.4. It is a
storage schema v3 major, which also pays down the recorded `sub_actions`
audit-rule debt.

**Two classes were missing, not one.** Host B's incumbent prescribes five
classes; `hostctl`'s prescription covers three. The gap is `worktrees` *and* an
unlabelled-scratch review class. The second is an ordinary bounded-tree class
that the shipped handler already implements — a prescription gap, not a code
gap — and it must not be forgotten because the first is more interesting.

**The owner's reclaim rule.** No-change-request worktrees may be reclaimed when
they carry no local-only work. SPEC §11.1 records why this needs no disjunction
and does not weaken §10.2: it selects the *recoverability* property rather than
the *concluded* property, and both are conjunctive prescriptions.

**The parity risk inverts, and the guardrail stays.** Under that rule `hostctl`
is expected to reclaim targets the incumbent would not. Broader is the more
dangerous direction. A `worktree` scope class therefore stays
`eligibility: review` until a recorded bundle exists and every hostctl-only
target is individually attributed to a stated rule in a recorded decision
document. §7's rule that unexplained disagreement blocks acceptance is not
waived by the disagreement being intended.

**A verified hazard inside that rule.** A linked worktree paused mid-rebase
presents a completely empty status output while holding rewritten commits that
exist nowhere else, in the administrative directory that deregistration
destroys. Verified empirically on 2026-08-21, not inferred. `vcs_clean` was
broadened accordingly (SPEC §11.1); a "clean working tree" test alone would
have been silent data loss.

**Designs landed, implementation pending.** The worktree class is specified in
SPEC §11.1–§11.4 and the secrets class is designed in
`docs/design-secrets-class.md`. Neither is implemented. A design in `docs/` and
a contract in `SPEC.md` are not the same thing as a class that runs, and the
status table above must not be read as if they were.

**Secrets is no longer deferred.** The owner has asked for it, and §11.2's
change-request probe has an unfunded credential that only a secrets class can
supply. SPEC §13's rule stands and is the work: headed and headless adapters
are designed together, because the incumbent's store is interactive-session
bound and an unattended run has no session.

## M2 — bounded Darwin mutation, Host A first

### Already in place: `storage apply --plan <path> --dry-run`

The read half of apply exists and is dogfooded on all three hosts
(`docs/fleet-dogfood-2026-08-20.md`). It refuses without `--dry-run` rather than
degrading into one, reads the plan file once, runs the whole-plan validator and
the per-action re-check, and observes the lock and journal without provisioning
either. `would_proceed` plus `blockers` answer whether a mutating apply would
get as far as its first syscall, which is not the same question as whether the
targets still match the plan.

That covers criterion 1's refusal table from the read side on live filesystems:
removed targets, an inode substituted at a planned path, a directory replaced by
a symlink to a sensitive system file, a rewritten action path, a foreign host,
an expired plan, and a truncated plan were all refused or skipped correctly, and
every refusal arrives as a set rather than one per run. The action callback now
exists, so the remaining question for criterion 1 is no longer whether the
refusals are reachable but whether each of them performs zero action callbacks;
that is asserted by tests and has not yet been recorded in a bundle.

Scope: `storage apply` using an explicit plan file. First mutating dogfood is
Host A, not Host B: its reapers are the second reference implementation and have
measured rollback procedures. The incumbent and hostctl MUST NOT act
concurrently. The comparison bundle first records the incumbent candidate set,
then the incumbent schedule is disabled and verified inactive for a bounded
hostctl ownership window; restoration or continued cutover is an explicit
operator decision after the run (M5).

Candidate comparison keeps two populations separate. The matched population
is the pre-eligibility discovery surface; the eligible population is the exact
set an implementation would mutate. Coverage is assessed from matched counts
and, where completely enumerated, matched paths. Exact target parity and every
hostctl-only acceptance check compare incumbent eligible paths with hostctl
eligible paths. A matched-only difference must never be mislabeled as a
mutation target.

Accepted when:

1. Tests prove absent, malformed, wrong-host, dirty, stale, digest-mismatched,
   expired, future-dated, capability-invalid, and truncated plans perform zero
   action callbacks and exit with the specified code.
2. For every action, fault-injection tests replace the path, device, inode/file
   identity, parent with a symlink, worktree registration, Git tracked/ignored
   state, credential marker, or open-handle result after planning. The immediate
   re-check skips that exact action. Timeout, permission denial, and ambiguous
   output also skip it. The result and exit code account for every planned
   action. A new child added below a planned directory is preserved, the parent
   removal fails partial, and no recursive primitive touches an unplanned entry.
3. Exclusive-lock tests run two applies and one apply versus a planner. At most
   one mutator enters an action callback; contention is a refusal, and killing
   the lock holder permits a later run. The Host A comparison additionally proves
   all incumbent scheduled jobs are inactive throughout the ownership window.
4. In a disposable fixture on Host A, exact successful target identities equal
   the recorded incumbent candidate identities and no path outside the frozen
   plan changes. Reclaimed bytes are reconciled against per-action measurements
   and filesystem free-space delta with a stated tolerance; a free-space
   improvement alone is not proof of correct deletion.
5. With headroom healthy, replaying the same fresh plan reports prior targets
   `already_absent`, changes no unrelated path, and exits successfully. Mixed
   applied, already-absent, gate-rejected, and injected-failure cases produce
   the specified partial result without rolling back successes.
6. Item, byte, time, and probe budgets are each forced in tests. Before-action
   limits refuse; after-action limits are partial; every envelope names the
   binding limit. Truncated plans cannot be applied.
7. With free space below the protected reserve, a run with no effective reclaim
   emits `ineffective_reclaim` and exits partial. A successful-action journal
   whose byte result disagrees with observed reclaim also fails.

Host B does not gain `apply` in this milestone. Its incumbent remains
authoritative.

### Two defects found by the first real mutating dogfood

Both were found by running mutating apply against adversarial fixtures on a real
filesystem, and neither is visible to the unit suite. Both block `auto` (M4) and
therefore block any cutover (M5).

**The operational journal is single-plan.** It is append-only and bound to one
plan digest, so the second apply on a host refuses with `apply_journal_failed`
until someone deletes the journal by hand. Verified: removing it restores
service immediately. An unattended schedule would therefore succeed once and
then fail on every subsequent tick. The journal needs a rotation or
per-plan-scoping rule, and it needs one before anything runs unattended.

**Safety gates are evaluated per action, not per candidate.** A candidate
expands into many actions, and the gate runs on each one, so removing one entry
can change the verdict for a later entry in the same run. The concrete case: a
plan containing both a `.gitignore` and an ignored credential file beneath it
can, in principle, remove the `.gitignore` first — after which the credential is
no longer ignored, no longer inspected by the ignored-content gate, and becomes
an ordinary untracked file. In the observed run the credential survived, but
only because its name sorted earlier; that is luck, not a safety property.

The fix is to make gating candidate-atomic, matching what the planner already
does for budgets: evaluate the safety gate once for the whole target and either
execute its entire expansion or skip all of it. A gate whose verdict can be
invalidated by the same run that consulted it is not a gate.

### Both defects fixed and re-dogfooded, 2026-08-21

Candidate-atomic gating and journal rotation are implemented, and both
regression tests were verified to fail against the previous implementations
before being accepted.

The gates were then re-dogfooded against the real Darwin prober on a live
filesystem, with a git repository containing tracked content, a tracked
`.gitignore`, an ignored credential beneath it, a directory held open by a live
process, purely generated content, and a plain disposable directory.

| candidate | outcome |
|---|---|
| plain disposable | applied |
| ignored generated content only | applied — the allowlist still works |
| held open by a live process | skipped, `open_handle_present` |
| tracked content | skipped, `tracked_content_present` |
| the repository's own metadata directory | skipped, `git_probe_failed` |
| ignored credential beneath a tracked ignore rule | **whole candidate skipped** |

The credential survived because its entire candidate was refused as one unit,
not because of the order its basename sorted in. That was the defect and it is
the thing the re-dogfood had to demonstrate.

One behaviour change worth recording: when a candidate is itself a repository
root the probe refuses it as `git_target_scope_ambiguous`, because the exact
target is the repository rather than something inside one. Per-action gating
never asked that question, since it only ever probed leaf entries. Refusing is
the right answer — removing a whole repository is what the worktree class and
its gates exist for, not something a bounded-tree class should do — but it is a
narrowing that no test would have surfaced.

### M2 decisions — original, frozen as written and superseded below

The original M2 block chose the temp-directory class as the first mutating class
and graduation-on-N-consecutive-matches as the unattended gate. It is kept for
history. It is not the current plan.

### M2 decisions — revised (2026-08-19)

M2 as originally written is frozen. Do not execute it.

**The temp-directory class is the wrong first class.** It is the host's
`TMPDIR`, measured in thousands of candidates, hot, and the class most likely to
vanish mid-walk or to consume the action budget. First mutating dogfood should
be a colder class with a closed selector — likely the worktree-artifact class
once its sentinel mapping is complete — not the temp directory of a machine that
is currently building software.

**Graduation-on-N-consecutive-matches is dropped.** A frozen plan whose actions
are all `already_absent`, vanished, or `skipped_gate` satisfies "no unplanned
target was acted on" while deleting nothing. That is the original 2-of-76
incident wearing better JSON. The match predicate needs an effectiveness clause:
a graduating run MUST reclaim at least one planned target that was present at
apply time, or it is `ineffective_reclaim`, not evidence that plan and apply
agree.

**The single-owner rule stands.** hostctl does not take over a class while its
incumbent runs. The first mutating step still disables exactly one incumbent,
but which incumbent follows from which class is the right first class.

**A cold class still needs a liveness gate.** The worktree-artifact class is
colder than the temp class, not cold. An agent working in a worktree right now
leaves it looking, by modification time, exactly like one abandoned last week —
the same shape as the Linux finding above, where age is the wrong question for a
directory whose lifetime is a session's lifetime. Before this class becomes
`auto`, it needs an active-claim gate under SPEC §10.4, with a real adapter
answering it. Attended `apply` may proceed without one; unattended `auto` may
not.

Neither decision changes the rule that apply is out of scope until a recorded
comparison on a real host shows the candidate set is honest.

## M2L — bounded headless Linux mutation

Mutation is not portable until it is exercised without a login session or GUI.
On a disposable headless Linux host, run the M2 plan validation, target-race,
locking, idempotency, limit, and outside-plan snapshot suites against
`storage/linux-fs`. Platform-specific unsupported assurances must cause
degradation or refusal, not skipped tests or Darwin-shaped fallback behavior.

M2L is accepted only with a real-host comparison bundle. It does not claim
parity with either Mac incumbent; it proves the frozen interface and safety
semantics survive the second platform.

The open finding from M0L is a hard prerequisite. The adapter now fails closed
unless `/proc` gives it complete process visibility, but no Linux class becomes
`auto` until that assurance and the candidate-specific re-check have passed the
real-host M2L comparison above.

The Linux adapter now runs the same apply gates as Darwin: it supplies its
`/proc` scan (cwd, root, descriptors, memory mappings, argv and build
environment) as the open-handle probe of the shared gate implementation, so
plain trees, build output inside a worktree, and whole linked worktrees are
gated identically on both platforms. That is implementation parity exercised
in a Linux container, not the recorded real-host comparison M2L requires.

## M3 — make fleet observation stop guessing

Scope: a fleet collector consumes `hostctl storage status --output json` in
place of config-file pattern matching. The collector remains read-only and never
invokes plan or apply.

Accepted when contract fixtures for ready, absent, stale, degraded,
unavailable, timeout, malformed JSON, newer compatible fields, and unsupported
schema versions map to the expected collector finding codes. A recorded run on
each available host proves the collector invoked the typed status command and
did not read the host config file. The old probe is removed only for hosts whose
capability/config state makes the typed result authoritative; other hosts retain
an explicit unsupported finding, never a false healthy result.

## M4 — supervisor class and self-scheduling

Scope: the `supervisor` class, unit derivation, the `<class> auto` verb, and
install-time and run-time drift detection, per SPEC §12. This is the milestone
that reverses the earlier "host supervisors remain authoritative" position, and
it is deliberately placed after mutation is proven rather than before: a tool
that schedules itself before it can be trusted to act is a tool that acts
unattended before it can be trusted to act.

Accepted when:

1. Unit derivation is a pure function of prescription, binary contract, and host
   paths. A golden test pins the derived content; two hosts at the same version
   with the same prescription produce byte-identical units modulo host-specific
   paths. A change to the prescription that should not affect scheduling
   produces no unit change.
2. Read-only commands never install, repair, load, or unload a unit. The M0
   before/after snapshot check is extended to the supervisor domain and passes on
   both platforms. `doctor` reports unit drift as a finding and changes nothing.
3. `auto` refuses, with the specified code and zero action callbacks: a
   truncated plan, a `review` class, an unsatisfied human gate, a non-`ready`
   prescription source, and a class whose capabilities no longer satisfy the
   plan. It never reads a TTY and never treats the absence of a human as
   approval.
4. `auto` emits its plan artifact and per-action outcomes in its envelope, and a
   run that reclaims nothing while its prescription says it should exits nonzero
   with `ineffective_reclaim`. A test proves an `auto` run whose every action is
   `already_absent` does **not** report success.
5. Ownership boundary: given an adversarial unit that is near-identical to a
   derived one but was not derived by hostctl, hostctl refuses to adopt, edit,
   load, unload, or remove it, and says which property failed.
6. On a host where units cannot be managed — no supervisor, insufficient
   privilege, an immutable image — the capability is `unavailable` with
   evidence, every other command still works, and nothing is silently skipped.
7. A recorded comparison on a real host between hostctl's derived unit and the
   incumbent's hand-written unit: schedule, arguments, environment, working
   directory, priority, and log destinations are enumerated field by field, and
   every difference is either justified or fixed. A property the incumbent has
   and hostctl's derived unit lacks blocks acceptance.

### The `auto` verb landed, 2026-08-21 — criteria 3 and 4

`storage auto` plans and applies in one process under a single exclusive class
lock, so no window exists between freezing a plan and acting on it. The design
point worth preserving: the mutating apply body is now *shared*
(`applyStorageArtifact`), not duplicated. `auto` inherits whole-plan validation,
candidate-atomic safety gating and journal rotation by construction. A second
implementation of those gates would be a second thing to keep correct, and the
one that runs unattended is the one nobody is watching.

Criterion 3 is met and tested: a truncated file-based plan, a named `review` class, a
non-`ready` prescription source, and an unavailable `class_apply` capability
each refuse with their own code. The shared validator owns the file-plan
truncation refusal. The later bounded-progress decision below adds a distinct
auto-only artifact without weakening that refusal. The
review-class refusal carries the reason in its message: *absence of a human is
not approval*. Two negative tests pin the rest: `auto` never reads stdin, and
never writes a supervisor unit.

Criterion 4 is met: the envelope carries the full plan artifact plus per-action
outcomes, and an `auto` run whose every action is `already_absent` exits nonzero
with `ineffective_reclaim`.

### Bounded-progress auto batches landed, 2026-08-30

Live dogfood found a liveness defect in the original criterion: a correctly
evaluated worktree set projected to more literal actions than one invocation's
ceiling, so every scheduled run refused the same truncated projection and made
no progress. `auto` now promotes only the deterministic whole-candidate prefix
to a new digest-bound batch. The batch records source truncation, selected and
deferred counts and apparent bytes, stop reasons, and cursorless recomputation.

The authority is a typed in-process call property, not a path string; a saved
file named like the origin label is refused. Candidate groups are structurally
checked for completeness, contiguity, order, and overlap. Worktree
administrative actions additionally require the destroy-scoped class, the
adapter capability, and exact equality with the live registered administrative
root. `docs/design-bounded-auto-batches.md` holds the criterion checklist.

Criteria 1, 2 and 5–7 landed with the shared supervisor interface. Golden and
lifecycle tests cover the derived Darwin LaunchAgent and Linux systemd user
timer/service; the real-host field comparison is recorded with Host B's
comparison evidence in its private config repository. The live incumbent remains
loaded, so the refusal gate deliberately prevents enabling hostctl there.

### Two gaps this exposed

**`active_claim_absent` is unenforceable today.** SPEC §11.1 makes that gate
MANDATORY for `auto` on a worktree-scoped class. The claims-v1 reader exists
(`internal/claims`) but is wired into no handler, and no gate consults it. This
is currently unreachable rather than unsafe — the `worktree` candidate kind is
schema v3 and cannot be declared by any config hostctl accepts. It becomes a
data-loss hazard the moment v3 lands. **Wiring the gate is a precondition of
shipping the worktree kind, not a follow-up to it**, and whoever ships v3 should
add an `auto`-side refusal for any worktree-scoped class whose claim gate is
absent, so the ordering cannot be got wrong by accident.

**hostctl holds no live config source on either Mac.** `config source status`
reports `state: absent` on Host A and on Host B. Every recording so far ran
against a staged config directory under a temp path — and on Host A that path
had since been reclaimed, by exactly the kind of class under test.

Nothing is wrong with the code. The point is that no milestone so far has
required hostctl to hold durable config state on a real host, so nothing has
established that it can on either. `config source init` against the private
prescription repository is an M5 prerequisite and is unrecorded on both Macs.

Two delivery facts belong with it, because both constrain how M5 can be
executed at all:

- **Host B has no Go toolchain and no package manager.** This confirms the
  delivery constraint recorded under M0 as a live property of the machine, not
  a hypothetical. Host B runs cross-compiled binaries shipped from Host A and
  verified by digest; it cannot build, and therefore cannot run the test suite
  that guards every claim in this document. Whatever M5 does about reversal, it
  cannot assume a working toolchain is present at cutover time.
- **The prescription repository now has a private remote.** The owner decided
  that host prescriptions may leave the machines they describe, as a private
  reviewed source with the same shape as the sibling agent-config repository.
  `config source init` is therefore reachable. It has still never been run as
  a recorded operation on either Mac, so durable config-source state remains
  an M5 prerequisite rather than an established fact. The remote URL belongs
  in that private repository, not here.

## M5 — first cutover

Scope: displacing exactly one incumbent unit, for exactly one class, on Host A.
This is the first time hostctl becomes a host's acting authority for anything,
and it is a milestone rather than an operational step because doing it wrong is
how a machine ends up with two owners or none.

Accepted when:

1. Incumbent protections are enumerated first, and any that cannot be
   materialised in hostctl's own protection model refuse the cutover rather than
   being dropped. The open decision in SPEC §14.2 must be resolved before this
   milestone starts.
2. The cutover is ordered and each step is verified: record the incumbent
   candidate set, disable the incumbent unit, verify it inactive, then enable
   hostctl's. A test and a recorded run both prove hostctl refuses to enable its
   own unit for a class while an enabled incumbent for that class is observable.
3. Reversal is a supported, recorded operation, and it is exercised **before**
   the forward step is trusted — a cutover whose rollback has never been run is
   an experiment, not a migration.
4. A bounded observation window in which unattended runs produce effective
   reclaim, change no path outside their frozen plans, and leave a journal that
   reconciles with observed free space.
5. The incumbent remains installed and re-enablable for the whole window.
   Removing it is a separate decision after the window, not part of this
   milestone.

## M6 — secrets class

Scope: the independent secrets v1 prescription, headed Darwin Keychain and
headless Linux file/TPM2-sealed adapters, attribute-only inventory, audited
verification, attended overwrite-gated write, and a reversible class cutover
from the headed incumbent. There is no external value broker, delete, plan,
apply, auto, or supervisor surface in v1.

Accepted when:

1. Darwin and Linux tests share the command/envelope/capability contract. Every
   write path makes the measured silent-truncation failure loud through a
   same-invocation byte comparison, and snapshot tests prove planted values do
   not appear in envelopes, errors, journals, argv, environments, or temp files.
2. On the headed reference host, a recipe committed before the run compares the
   incumbent name/presence set with hostctl's attribute-only set, verifies every
   prescribed retrievable item through read-and-discard, records prompt/timeout
   behavior, and captures no value. Any omitted name or indeterminate state is a
   disagreement, not an empty result.
3. On Linux, owner-only file roundtrips are recorded against filesystem
   authority. TPM2 sealing is supported only where `systemd-creds has-tpm2`
   succeeds live; otherwise the capability is unavailable and no file fallback
   is substituted.
4. `set` refuses terminal input, missing attendance, unknown references,
   assurance misses, an existing item without `--overwrite`, a non-Aqua or SSH
   Keychain session, an absent/insecure/held class lock, audit failure, channel
   overflow or unsupported encoding, and any readback mismatch.
5. The cutover document maps each incumbent secrets sub-surface separately.
   Names/presence/verify may move after the recorded comparison. External
   loaders and probes remain incumbent-owned because v1 deliberately cannot
   deliver values to them. The incumbent stays installed and re-enableable;
   deleting it is not part of M6.

## M7 — packages read contract

Scope: independent packages v1 prescriptions and read-only adapters for a
headed Darwin Homebrew authority and a headless Linux dpkg authority. Package
managers remain authoritative for dependency resolution, repositories,
transactions, installation, upgrades, and removal. There is no package plan,
apply, auto, or supervisor surface in this milestone.

Accepted when:

1. Both adapters produce one bounded local authority snapshot and project only
   reviewed references from it. Timeout, output overflow, malformed records,
   or a non-zero authority exit refuse the whole observation rather than
   inventing absence.
2. The command and capability contract is shared across Darwin and Linux,
   versions are observations with adapter-specific semantics, and the real
   binary read-only gate proves no config, runtime, manager, network, or host
   mutation.
3. A recipe committed before the headed run compares every prescribed name,
   authority kind, and presence state against the incumbent declaration and
   direct package-authority output. A corresponding headless run compares a
   reviewed fixture prescription with direct dpkg installed-status records.
4. Every disagreement is explained. An absent class, partial snapshot, or
   omitted reference is not an empty or successful result.
5. Any later mutation milestone separately specifies repository/network
   effects, privilege and manager-lock boundaries, prompt refusal, transaction
   evidence, and honest reversal before adding verbs to this class.

The post-comparison ownership decision is to retain the platform package
manager, not the incumbent aggregate command and not a new hostctl transaction
engine, as the mutating authority. `catalog_current` closes the observed gap
between mere presence and an incumbent bundle check using the installed local
catalog without network access. A recorded reverse/forward authority window is
required before parking the incumbent package workflow.

## M8 — managed-files read contract

Scope: independent managed-files v1 prescriptions and read-only Darwin/Linux
filesystem adapters for reviewed regular source documents and exact symbolic
links. There is no copy, templating, directory synchronization, plan, apply,
auto, or supervisor surface in this milestone.

Accepted when:

1. Both adapters verify prescribed source components without following
   symlinks, enforce a per-reference byte bound, detect source identity races,
   compare exact SHA-256 and exact link text, and never emit file content.
2. Every reference produces one typed state; permission errors and ambiguous
   observations are indeterminate, and the explicit current coverage floor is
   independently enforced.
3. A headed-Darwin recipe committed before the run compares every migrated
   incumbent file link with direct filesystem authority. Credential loaders,
   repository hooks, workspace routing, and supervisor units are recorded as
   retained responsibilities rather than silently absorbed.
4. A headless-Linux recipe committed before the run exercises the same contract
   against a fixture document authority and direct filesystem observations.
5. `make ci` proves every command is read only. Mutation requires a later
   milestone with collision refusal, fixed locking, frozen plans, atomic link
   replacement, receipts, and exercised exact reversal.

## M9 — managed-files mutation and reversal

Scope: graduate the reviewed-document and exact-link class from observation to
bounded convergence without expanding it into generic configuration management.

Accepted when:

1. Planning freezes host, prescription, adapter, capability, source, target, and
   parent identities under the pre-provisioned shared class lock and refuses
   collisions, unsafe parents, source failures, or ambiguity.
2. Apply requires one fresh complete artifact, takes the exclusive class lock,
   revalidates the exact source and every target precondition, and installs only
   an exact symbolic link through a same-parent atomic rename.
3. A durable owner-only receipt records intent before each syscall and outcome
   afterward. An interrupted intent is uncertain and blocks automatic retry.
4. Reverse requires an applied receipt, restores exact prior absence or link
   text in reverse action order, and the same plan can move forward again only
   from a recorded reversed state.
5. Darwin and Linux mutation fixtures cover absence, wrong-link restoration,
   collision refusal, unsafe parents, changed preconditions, interruption, and
   no-content output. A headed real-host bundle records a complete
   reverse/forward window before ownership changes.

## M10 — retained native services read contract

Scope: exact reviewed launchd-user and systemd-user units, with the native
supervisor retained as lifecycle authority and no mutation surface.

Accepted when:

1. Both adapters prove their user-manager authority is reachable and observe
   every exact prescribed unit once with bounded output and timeout. Darwin
   observes the exact per-reference `gui` or `user` launchd domain and never
   searches namespaces heuristically.
2. Absence is an authoritative native state; command errors, unknown states,
   omitted fields, and partial snapshots are indeterminate and fail closed.
3. `loaded` and `running` remain distinct reviewed expectations, and the
   complete current observation enforces `coverage.min_satisfied`.
4. Recorded Darwin and headless-Linux comparisons agree with direct native
   authority on every reference and count.
5. Cutover parks only the incumbent aggregate health wrapper. Native unit
   ownership does not move, and reversal changes no native service state.

## Deferred

### M11 candidate — toolchains read-only projection

The proposed `toolchains` class is a distinct, future read-only projection of
typed installed-inventory, declared-pin, activation/shim, provenance, freshness,
conflict, and shadowing evidence. It is not an extension of the packages class,
and it does not add installation, upgrades, shell activation, executable hooks,
reconciliation, or lifecycle mutation. The candidate design and its required
headed-macOS/headless-Linux comparison recipes, vocabulary-gap gate, and
admission criteria are in
[`docs/design-toolchains-class.md`](docs/design-toolchains-class.md).

Until those criteria are met, `toolchains` is not a hostctl command or graduated
class. No command-contract row, bundled schema, result code, adapter, or runtime
implementation is part of this candidate.

- Managed root directory. Config-source state currently lives entirely in the
  platform local-share cache area, with `state.json` as operational provenance
  (remote, ref, applied commit and time) and `last-attempt.json` as the closed
  update-attempt receipt, not desired state. A future managed
  root can absorb the whole `config-source/` directory as one unit; its checkout
  and state paths plus the context schema are the migration seam. No root is
  chosen here for locks, notes, scratch, journals, or other tool state.
- External secret brokering and loader migration. Secrets v1 intentionally has
  no value-delivery surface for outside tools, so those incumbent sub-surfaces
  remain until a separate adversarial design lands in hostctl. Do not extend
  the incumbent while completing that replacement.
- `network`, and any class for which a second implementation does not yet exist.
- Removing an incumbent entirely. M5 makes hostctl a class's acting authority
  and deliberately leaves the incumbent installed and re-enablable. Uninstalling
  it is a later, separate decision per host and per class.

Two items previously deferred have been promoted into the plan and are recorded
here so the reversal is visible rather than silent:

- *Scheduling ownership* was deferred with "host supervisors remain
  authoritative in v1". It is now M4, bounded by an ownership rule: hostctl owns
  the units that invoke hostctl, and nothing else.
- *Retiring the incumbent* was deferred as "a separate decision". The decision
  is now sequenced as M5 rather than left open, because an indefinite deferral
  is how two authorities end up managing one class by accident.

## Risks

| Risk | Enforced mitigation |
|---|---|
| Interface born Mac-shaped | M0L gates schema freeze; M2L gates portable mutation on a real headless Linux host |
| Interface born storage-shaped | M4 runs the kernel for a non-storage class; M6 proves it in full on a class with an outside incumbent |
| Scope creep into config management | SPEC §2 hard-stop plus schema rejection of composition fields |
| Silent no-op or selector drift | Required coverage floors, the 76/2/0 regression fixture, and `ineffective_reclaim` failure |
| An adapter overstates assurance | Closed constraint schemas, evidence bases, expiry, and adversarial capability tests |
| Two actors own one resource | Exclusive hostctl lock, verified incumbent-inactive ownership window, and M5's refusal to enable against a live incumbent |
| A plan authorises changed state | Bound host/config/capability/target identities and immediate per-target re-checks |
| Read-only commands mutate indirectly | Before/after filesystem, process, supervisor, and runtime-path snapshots |
| Unattended runs hide failure | `auto` emits its plan and outcomes, and reports `ineffective_reclaim` rather than success |
| Self-scheduling becomes unit management | M4 criterion 5: a unit hostctl did not derive is never touched |
| Prescriptions grow into programs | SPEC §10: conjunction-only gate vocabulary, no executable escape hatch, and forbidden constructs named in advance |

## System supervisor scope: staged native graduation

Explicit nonroot owner selection, system artifact derivation, and read-only
native observation are implemented. Existing user unit bytes remain unchanged.
Administrative install is not implemented in the binary; system apply refuses.
Remaining graduation evidence: bounded external installer and reversal, exact
incumbent retirement, native owner execution, independent execution freshness,
and an actual post-boot comparison. Templates and an enabled unit alone do not
satisfy those criteria.

### Judgment-v1 admission increment

Opt-in storage classes consume externally published remote-evidence judgments.
The explicit judge command owns bounded evidence collection and publication;
evaluation and destructive execution remain deterministic readers. This widens
the destroyable set for judged registered worktrees while retaining active
claims and every local safety gate. Supervisor derives a separate hostctl-only
publisher schedule. Verification covers strict documents, model substitution,
caps, apply-time expiry, non-force removal refusal, configuration/schema
agreement, doctor remediation and both native supervisor derivations. It does
not establish real-host parity or authorize fleet installation.
