# hostctl — specification

Status: draft v0. Normative words: MUST, SHOULD, MAY.

## 1. Purpose

`hostctl` gives an agent one typed way to ask a host what is true and to make
bounded changes to it, on machines whose underlying mechanisms differ.

The problem it solves is not "we lack scripts". Every host already has scripts.
The problem is that the *prescriptions* — what is safe to delete, where secrets
live, what "healthy" means — are written as prose in skills, READMEs, and
memories, and prose drifts silently away from what the machine actually does.
The motivating incident: a disk reaper reported success on every run for days
while matching 2 of the 76 directories it was meant to manage, because its scope
was a hardcoded path list that a build-layout change had quietly invalidated.
Nothing was wrong with the prose. Nothing asserted the prose was still true, and
an unattended schedule turned a stale assumption into a silent one.

`hostctl` exists to make those prescriptions executable, assertable, and
identical to call from any host. `VISION.md` states the product intention this
contract serves; where the two disagree, this document is authoritative.

**Behaviour here, facts there.** This repository ships algorithms, adapters,
gates, and schemas, and contains no machine facts. A prescription repository
ships roots, thresholds, names, and pins, and contains no behaviour. A rule that
can only be expressed by adding a host-specific branch to this binary is a
design failure. So is a prescription that has grown into a program. §10 states
where that line falls: safety policy is declarative and gate-shaped, algorithms
are handler-shaped, and there is no escape hatch between them.

**Invariants, and who decides.** Most of this document is instances. The
rules that stay true however good the caller, the model, or the operator
becomes are few, and every specific MUST and MUST NOT below is one of them
applied to a case:

1. **Unique work survives.** Content that may exist nowhere else is destroyed
   only after it has been preserved, or under an authorised decision (§11.6).
2. **Act on the exact thing judged.** Every authorisation — a plan digest, an
   acknowledgement, a judgment, a cutover approval — is bound to the identity
   and state that were judged, and any change voids it.
3. **Re-derive immediately before acting.** Each mutation re-checks its gates
   from live state, on the exact path or unit it is about to touch.
4. **Fail closed.** An error, a timeout, an ambiguous probe, or an answer from
   an unnamed authority means "not safe", never "safe to proceed".
5. **Did-not-look is not found-nothing.** Absence of evidence, skipped work,
   and every cap that stopped work early are stated, never inferred as healthy.
6. **Reads do not write.** A read-only command performs no hidden mutation.
7. **Own only what you derive,** and record who authorised every mutation.

hostctl is a safety layer, not a judge of value. It does not decide what is
worth keeping, which change is wanted, or when an incumbent may be displaced.
Deciders do: a person, a model, or a reviewed prescription for content that is
never unique. hostctl's job is to make any decider's answer safe to act on —
attended or unattended — when the answer is attributable, bound, and fresh, and
is re-derived from live state before acting (§11.6). A decider supplies a
judgement, never a fact hostctl can or must observe for itself.

The consequence for reading the rest of this document: a prohibition that
exists only because hostctl cannot judge a case is a gap a decider may fill
under §11.6, not a permanent refusal. Until the binary implements an
authorised path for a given case, that case still fails closed — a spec
permission is never a claim that the code already grants it. Where this
document names such a gap, it says which code gate still refuses.

## 2. Non-goals and the scope hard-stop

`hostctl` MUST NOT:

- act on more than one host per invocation,
- express ordering or dependencies between classes,
- template, loop, or conditionally compose its own configuration,
- observe or report on a fleet.

**Hard-stop rule.** The day a real requirement needs cross-class ordering,
`when:`/`depends_on`, or multi-host application, `hostctl` is being asked to be a
configuration-management system. Stop and use one. This rule exists to be
enforced, not admired: the schemas reject composition fields rather than
leaving the line to review judgment.

Division of labour with the surrounding roles:

| Role | Does | Acts? |
|---|---|---|
| a fleet observer | observes hosts, reports drift fleet-wide | no, by design |
| `hostctl` | answers about and acts on **one** host | yes, bounded |
| [`agentctl`](https://github.com/Git-on-my-level/agentctl) | delegates and observes agent work on a host | yes, on agent executions |
| `machine-config-<host>` | this host's desired state | data only |

A fleet observer SHOULD consume `hostctl <class> status --all` instead
of grepping host config files. Replacing inference with a typed read is the
main reason `hostctl` earns its existence beyond any single host.

`agentctl` is a sibling tool with the same shape — a typed CLI whose behaviour
ships in the binary and whose specifics live in a separate reviewed config
repository. The two are complementary rather than layered: `agentctl` owns
*what work is running*, `hostctl` owns *what the machine is*. Neither is
required for the other to function, and `hostctl` MUST build, test, and run with
no knowledge that `agentctl` exists — the integration below is an adapter behind
a generic capability, never a dependency. §10.4 states the rules; §11 names the
gate that motivates it.

## 3. Model

**Host.** One machine. Its canonical id is live-read from an adapter-declared OS
identity authority (for example IOPlatformUUID or `/etc/machine-id`) with an
evidence basis. It is never supplied by config or inferred from ComputerName,
hostname, GUI state, or a network lookup. If no stable authority can be verified,
factual reads report `host.id: null`; plan and apply are unavailable.

**Class.** A domain of host state with its own prescription, its own adapters,
and its own verbs. Classes are independent by construction (§2): no class may
order, gate, or depend on another. Every class prescription decomposes into
the same five parts — scope, selection, gates, handler parameters, coverage —
under the expressiveness contract of §10.

The intended v1+ class set, in the order the plan admits them: `storage`,
`supervisor` (units this host runs, including `hostctl`'s own — §12),
`packages`, `managed-files` (reviewed documents and exact links), `services`,
`secrets` (§13), `runtimes` (locally served models and
their pinned artifacts), `containers`, `machines` (local virtual machines), and
`network`. Naming a class here is intent, not a promise of an interface: a class
is specified only once **at least two independent sources exist to derive its
interface from** — two incumbent implementations, or one incumbent plus the
independent native authorities of a second platform (the secrets class, §13.5,
is the recorded instance of the second form). An interface derived from a single
implementation is that implementation's shape wearing a costume, and the cost of
discovering this after adoption is a schema that cannot be changed.

A class MUST graduate through the same sequence regardless of how simple it
looks: typed read, recorded real-host comparison against the authority that
manages that domain today, bounded plan, dry run, then mutation. §7's coverage
contract and the recorded-comparison bar of `PLAN.md` apply to every class
without exception, including read-only ones — a class that only reads must still
prove it reads correctly before anything is permitted to depend on it.

**Adapter.** A per-class, per-platform implementation. `storage/darwin-apfs`,
`storage/linux-fs`, `secrets/darwin-keychain`, `secrets/file`. Adapters are
compiled into the binary and selected by probing the host. There is no plugin
runtime, no dynamic loading, and no third-party adapter ABI: the interface
benefit is wanted, the plugin-versioning tax is not.

**Capability.** A named thing an adapter can do for a class, with a status and
structured constraints.

**Prescription source.** The explicitly selected, locally materialised
`machine-config-<host>` checkout. It is the only desired-state authority.
Operational receipts, locks, and apply journals are evidence about execution;
they MUST NOT contain desired state or override the prescription source.

## 4. Capability projection

```
hostctl capabilities <class> \
  [--require <capability>.<constraint>=<JSON-value>...]
```

Every capability MUST report one of three statuses:

- `supported` — the adapter can do this and has verified it on this host,
- `degraded` — it can do this with constraints the caller must accept,
- `unavailable` — it cannot.

Constraints MUST carry **assurance**, not merely availability. This is the
central safety rule of the design. Each security-, durability-, or
correctness-relevant constraint is a typed value with a `basis` of `probe`
(directly observed now), `implementation` (guaranteed by this adapter version),
`config` (prescribed but not observed), `inferred`, or `unknown`. `evidence`
identifies the probe or implementation guarantee without exposing secret data.
Two adapters that can both execute `secret_get` but provide materially
different protection MUST be distinguishable without reading source:

```json
{"secret_get": {"status": "degraded", "constraints": {
  "backing": {"value": "keychain", "basis": "probe", "evidence": "keychain-domain-v1"},
  "hardware_backed": {"value": true, "basis": "probe", "evidence": "keychain-acl-v1"},
  "requires_interactive_session": {"value": true, "basis": "implementation",
                                   "evidence": "darwin-keychain@1"}}}}
{"secret_get": {"status": "degraded", "constraints": {
  "backing": {"value": "file", "basis": "probe", "evidence": "lstat-v1"},
  "mode": {"value": "0600", "basis": "probe", "evidence": "lstat-v1"},
  "encrypted_at_rest": {"value": false, "basis": "unknown", "evidence": null}}}}
```

A caller that needs a hardware-backed secret store MUST be able to demand it and
receive a clean refusal rather than a silent downgrade:

```
hostctl capabilities secrets --require secret_get.hardware_backed=true
```

Missing constraints never satisfy a requirement. Requirements compare the
typed JSON value exactly; v1 has no ranges or implication rules. A requirement
also fails unless its basis is `probe` or `implementation`. The response MUST
show every requirement and whether it matched.

Each capability carries `probed_at` and `valid_until`. The top-level status is
`supported` only when the operation is executable and every baseline assurance
constraint defined by its schema has a satisfactory `probe` or
`implementation` basis. It is `degraded` when the operation is executable but
an assurance is weaker, unverified, or interactive; otherwise it is
`unavailable`. Configured intent and platform inference are never host facts.
Timeout, permission denial, ambiguous output, or an expired probe fails closed.

Assurance is not secrets-specific. Storage capabilities MUST expose, where
relevant, the basis and limits of target identity, filesystem-boundary checks,
open-handle detection, tracked/ignored-content inspection, reclaim
recoverability, free-space measurement, and lock coverage. Supervisor
capabilities must distinguish "unit file exists" from "loaded", "running", and
"will survive reboot". An adapter schema fixes the required constraint keys;
adapters cannot omit an inconvenient assurance and still report `supported`.

## 5. Verbs

Canonical grammar is `hostctl <class> <verb>`. Per class: `status`, `plan`,
`apply`, `auto`, `doctor`, `inventory`.
Global read-only commands: `context`, `capabilities`, `schema`, `version`,
`doctor`.

| Verb | Mutates | Meaning |
|---|---|---|
| `status` | no | what is true on this host now |
| `plan` | no | what `apply` would do, frozen and addressable |
| `apply` | yes | execute a specific, fresh, frozen plan |
| `auto` | yes | the unattended one-shot: plan and apply in one process (§12) |
| `doctor` | no | assert host and prescription agree (§7) |
| `inventory` | no | reproducibility facts for this class |
| `context` | no | paths, config repo state, host summary, human gates |
| `doctor` (global) | no | fan out to every class's read-only `doctor` (§7.1) |

**Bare `doctor` is a fan-out, not a class.** `hostctl doctor` runs each class's
own read-only `doctor` and reports the results side by side. It MUST own no
judgement of its own: a rule expressible only in the fan-out and not in a class's
own doctor is a second desired-state store in all but name (§1). It MUST NOT
invoke a verb that is not `read_only`, whatever that verb's name is.

**Dry run is the default.** `plan` is what a bare class invocation does. `apply`
MUST receive exactly one explicit `--plan <path>` reference to a complete plan
artifact. It does not accept a digest alone, "latest", or an implicit cached
plan. `plan` writes no file: its JSON result contains the artifact for the
caller to save. There is no `--yes` that skips planning.

**`auto` is the scheduled entry point, and it is not a shortcut.** It exists
because a supervisor unit cannot hold a plan file between two invocations, not
because unattended work deserves weaker checks. `auto` plans and applies inside
one process while holding one exclusive class lock, and the plan it applies MUST
be a complete, digested plan artifact that satisfies every rule of §6 — frozen,
bound, re-checked per target immediately before each mutation, and journaled.
Additionally:

- `auto` acts on `eligibility: auto` policy classes, and on a candidate of any
  other class only under an authorised decision (§11.6) recorded in the plan.
  `review` means "a decider still chooses"; it does not mean "a person must be
  present when the choice is executed". A review-sheet acknowledgement (§11)
  is attended-only because it binds a whole candidate list rather than each
  candidate's state; it is not an authorised decision for `auto`. Current
  implementation: `auto` filters to `eligibility: auto` classes and admits
  §11.6 answers only for retained recoveries, so a review class's own
  candidates are not yet reachable unattended.
- Unscoped `auto` evaluates every auto class independently. A class that is not
  plannable — missing root, unreadable root, coverage failure — is skipped and
  reported under `storage_class_not_plannable`; remaining auto classes that
  satisfied their contract are still planned and applied. Exit is partial (`3`)
  when any class was skipped after others applied, and refusal (`2`) only when
  no auto class could be planned. A missing root remains that class's failure;
  `auto` MUST NOT create missing roots. `storage plan` without `--class` still
  refuses the whole artifact if any selected class is not plannable.
- `auto` MUST NOT apply a truncated artifact. When the full eligible set was
  evaluated successfully but its literal projection exceeded a per-class
  budget, `auto` MAY derive a **bounded-progress batch** (§6.1): a newly
  digested, candidate-atomic artifact that completely represents a
  deterministic prefix and records both the source truncation and backlog. A
  ceiling permits a smaller complete unit, never a partial candidate or an
  unreported cap.
- `auto` MUST emit its plan artifact and its outcomes in the result envelope, so
  an unattended run is as auditable after the fact as an attended one.
- `auto` MUST NOT prompt, wait, or read a TTY: a design that works only where a
  human can answer a prompt does not work on a headless host. A human gate is
  satisfied by an answer, not by a presence — an authorised decision (§11.6)
  carried by a named authority satisfies it unattended, and absence of an
  answer never does. `auto` refuses any class whose human gates have no such
  answer.
- Every class MUST define an effectiveness finding for its `auto` runs: a run
  that changes nothing while its prescription says it should is that finding
  and exits nonzero. Storage's is `ineffective_reclaim`. Reporting success on
  every run while matching nothing is the exact failure this project exists to
  prevent, and it is most dangerous precisely where nobody is watching. A
  filesystem-wide free-space increase is attributable to a storage run only
  when that run applied at least one planned action; ambient capacity movement
  cannot make a zero-action run effective.
- `auto` for a class whose required capabilities are `unavailable` at run time
  MUST refuse (`2`) with the capability evidence in its envelope, and MUST NOT
  disable, rewrite, or skip repairing its own unit in response: the schedule is
  derived from the prescription (§12), not from capability state, so the
  refusal recurs and stays visible in `doctor` instead of vanishing with the
  schedule.

## 6. Plan and apply

A plan MUST be:

- **frozen** — a literal list of resolved targets, never a predicate re-evaluated
  at apply time,
- **addressable** — identified by a digest over its own content,
- **perishable** — invalid after `plans.max_age_minutes` (default 30),
- **bounded** — subject to per-class `automatic.max_items` and
  `automatic.max_bytes_gib`. Those ceilings apply independently to each
  policy class in the plan. A plan covering N classes MAY contain up to
  N times `max_items` actions. Truncation is attributed to the class that hit
  the budget and MUST NOT skip later classes. `storage plan --class NAME` and
  `storage doctor --class NAME` restrict evaluation to one policy class; the
  plan artifact's `class` remains `storage`, and `storage_classes` lists the
  included policy classes. Any truncation MUST be stated in the output.

  A budget bounds how many targets are planned, never how much of one target is
  planned. A target's expansion is ordered deepest-first, so its final action is
  the removal of the target itself; a plan MUST therefore admit a target's
  expansion whole or omit it entirely, and MUST NOT count a target in
  `planned_candidates` unless its whole expansion is present. Admitting a prefix
  would describe emptying a directory while retaining it. An eligible directory
  candidate whose per-entry expansion exceeds `max_action_items` alone MUST
  instead be admitted as a directory unit: a single `remove_directory` action
  whose path is the candidate root and whose recorded size is the tree's
  apparent regular-file bytes (§ apply, directory units). The item ceiling
  bounds what a reviewer must read, and one directory line is more reviewable
  than a refusal that silently leaves the largest trees unreclaimed forever.
  If a directory candidate fits an empty item budget but its per-entry
  expansion would exceed the remaining item budget after earlier candidates,
  the planner MUST use the same directory-unit representation when that whole
  unit fits the remainder. Representation may reduce item count, never the
  complete apparent-regular-file byte charge; an incomplete compact
  measurement is indeterminate and MUST fail closed. This rule keeps candidate
  admission atomic without making completeness depend on lexical order or
  encouraging a host to inflate its reviewed ceiling.
  The byte ceiling is not negotiable by representation: a target whose bytes
  exceed `max_action_bytes` — or a non-directory target over any ceiling — can
  never be admitted, and MUST be reported with the distinct truncation reason
  `candidate_exceeds_limit` and skipped rather than stopping the class, so that
  it does not block every later target for as long as it exists. The permitted
  truncation reasons are `max_action_items`, `max_action_bytes`, and
  `candidate_exceeds_limit`.

The plan artifact contains `schema_version`, `host_id`, class and adapter id and
version, hostctl major version, `created_at`, `expires_at`, prescription source
identity and content digest, the capability projection digest, `storage_classes`,
ordered actions,
per-class `matched_candidates`, `eligible_candidates`, `planned_candidates`,
`planned_actions`, `vanished_candidates`, and truncation counts, limits and
truncation state, and its digest. Each
action contains the literal
path, operation, expected filesystem/device identity, and target identity and
metadata observed by `lstat`; it contains no glob or selector. The digest is
`sha256:<lowercase-hex>` over RFC 8785 JSON Canonicalization Scheme bytes with
the `digest` member omitted. The plan schema requires UTC RFC 3339 timestamps,
sets `expires_at` from the configured TTL, and permits at most 300 seconds of
future clock skew. These rules are not adapter choices.

`capability_digest` binds stable assurance: capability status, executability,
and constraint values/bases/evidence. It MUST NOT include `probed_at` or
`valid_until`. Probe freshness and plan perishability are different clocks.
Adapters today set `valid_until` to now+30s because free-space and similar
probes go stale that fast. `plans.max_age_minutes` defaults to 30. Stretching
probe TTL to the plan TTL would claim those facts remain true for half an hour;
comparing a later probe's digest while timestamps are inside it would make every
human-approved plan stale within 30 seconds, and even within one second.
Apply MUST re-probe and require (1) the stable digest still matches, (2) live
probes are unexpired at apply time, (3) status remains satisfactory. Apply is
not implemented in this milestone; this is the contract it will have to keep.

Before applying planning quotas, `bounded_tree` MUST exclude a removal target
whose immediate parent has the sticky bit set when the effective UID is
nonzero and owns neither the parent nor the entry. Count these exclusions in
the plan's class `admission_rejections.sticky_directory_ownership`. They consume
no actions or deferred batch slots. Apply still rechecks planned targets and
reports unexpected unlink failures as `failed`.

Directory units are the default reclaim representation. An eligible directory
candidate for `bounded_tree`, `worktree_artifacts`, and the tree half of
`worktree_reclaim` MUST be planned as a single `remove_directory` action whose
path equals the candidate root. Per-entry expansion is reserved for
non-directory candidates and for the small administrative gitdir that follows a
whole-worktree removal. A plan MUST NOT expand a cache or tmp tree into one
action per blob: that burns the apply-time budget on probes and never deletes
the tree.

Apply MUST execute a directory unit with a recursive removal only when that
action is the candidate's sole in-tree action, and only after the
candidate-atomic safety gates pass at apply time — the open-handle probe over
the whole subtree, plus either proof the target is outside any repository or
the tracked-content, ignored-allowlist, and credential probes within one; those
gates, not per-entry inode pinning, are what authorise the subtree. The action's
recorded size MUST be the tree's apparent regular-file bytes at plan time so
budgets and the reclaim journal describe the tree, not the directory inode.
Apply never follows symlinks. An unplanned child under an authorised directory
unit is part of the subtree and is removed with it. Per-entry expansions still
leave an unplanned sibling intact and fail the parent partial.

The `max_action_items` overflow collapse in the budget rules above remains for
any residual per-entry expansion (administrative gitdirs, and older plans). It
is not the primary way directory candidates become units.

Ordinary exact-target apply measurement uses a 30-second operation window.
Generic directory-unit removal opens each directory relative to its parent
descriptor without following symlinks. It unlinks symlink entries and refuses
a device boundary or, on Linux, a changed or unverifiable mount ID. On a permission error it
may grant the owner mode `0700` on a directory within the authorized tree and
retry the failing operation once. It never changes ancestor permissions outside
the tree. Native worktree removal and retained-recovery removal keep their
own authorities and gates.

A directory unit's recursive measurement and recursive removal receive
distinct windows, each independently capped by the remaining frozen-plan apply
deadline (`expires_at`) rather than sharing one 30-second context. Ordinary
point measurements remain at 30 seconds. Measurement that exhausts that overall
deadline MUST NOT start the removal. After recursive measurement, apply re-reads
the target identity and prescription, then evaluates claims and candidate safety
before removal. A timeout is `apply_operation_timeout`;
the run is partial, and measured reclaim bytes are recorded only for a
completed removal, never the whole planned size of a timed-out tree.

`apply` MUST reject the whole plan before acting when its digest is wrong; its
host, class, adapter major version, or config digest differs; its timestamps are
expired or implausibly in the future; it was truncated; required capabilities
are no longer satisfactory; or the current config source is not `ready` (§9).
There is no override. A bounded but truncated plan is useful for review but is
not authorisation to mutate.

### 6.1 Bounded-progress batches

A bounded-progress batch is not a truncated plan with its flag cleared. It is
an optional member of the additive `storage-plan/2.0` shape: a newly digested,
complete, candidate-atomic plan over a deterministic prefix. Its safety does not
come from the process that built it — every apply re-reads the plan once,
validates its digest and freshness, and re-derives each target's gates from live
state immediately before acting (§6) — so the invariants permit an attended
`storage apply --plan` of a fresh batch exactly as of any other complete plan.
Current implementation: file apply still refuses a batch under
`plan_bounded_batch_unsupported`, including a file whose name resembles the
in-process origin label, and only the locked `auto` invocation that projected a
batch may apply it.

Promotion requires all of the following:

- the eligible set was fully evaluated and every selected candidate has its
  complete action expansion;
- candidate groups are contiguous and non-overlapping. Their order is the
  deterministic selection order recorded in the batch: the historical
  class-name then candidate-path order, or the explicitly configured critical
  pressure order (class name then descending apparent candidate bytes, with
  candidate path as the tie-break);
  classes that may share a path window (§6) can both select nested paths, so
  promotion walks groups in that order and defers a group nested with an
  already kept group of another class as `candidate_overlaps_selection`. The
  deferred candidate stays eligible and the next fresh evaluation decides what
  remains; no class is ranked above another;
- at least one complete candidate fits, at least one candidate remains, and no
  candidate is permanently larger than its configured ceiling;
- selected and deferred candidate counts and apparent bytes are recorded per
  class and in aggregate, with the exact stop reasons; and
- `source_projection_truncated: true` remains inside the new digest while the
  batch's own `limits.truncated` is false.

The next run recomputes from live state without a cursor, preserving the config
repo as the only desired-state store. It may repeatedly retain a candidate whose
gates changed, but never silently skips one: remaining counts and bytes are
emitted through result limits, and a batch that applies nothing remains an
effectiveness failure. A vanished candidate root or ambiguous accounting probe
aborts promotion and forces a fresh evaluation.

Apply reads the plan file once into memory before validation and never follows
changes to that file. Immediately before each destructive action it rechecks
the source content digest and every target gate as one precondition set. A
config change, path substitution, mount change, or newly indeterminate probe
therefore rejects that action.

`apply` MUST re-verify every gate for each target immediately before acting on
that target, on the exact path it is about to touch. A target failing re-check is
skipped and reported, never forced. Re-check rejections MUST be surfaced: a run
where re-check rejected everything is a failure signal, not a quiet success.

This is deliberately one incumbent's plan/apply discipline, generalised. The
`max_age_minutes` TTL and the frozen-manifest-plus-digest approval shape are
taken directly from it, and credited here because an interface that quietly
absorbs a good idea from the tool it replaces should say so.

Apply is idempotent per action: the exact target already being absent is
`already_absent`, not an error; the target path resolving to a different object
is `skipped_gate`, never a deletion. Successes are not rolled back when a later
action fails. The result reports every action as `applied`, `already_absent`,
`skipped_gate`, `skipped_in_use`, `uncertain`, or `failed`. A fresh positive
process activity or execution claim retains its exact target as `skipped_in_use`
and does not count as an execution failure. Missing, stale or indeterminate
activity evidence still fails closed. Any `failed`, `skipped_gate`, or
`uncertain` result makes the run partial; a replay can safely finish remaining
actions while the plan is fresh.

Directory removal is incremental, not transactional. Native worktree removal
uses the caller's remaining directory-operation deadline, with a bounded
30-second fallback only when the caller supplies no deadline. Preflight
authority probes retain their separate bounded windows. A native removal
error or cancellation, including ordinary directory deletion, MUST report that
the target tree or native worktree registration may be
partially changed, with optional `mutation_uncertain: true` in apply and auto
results. `mutated` reports confirmed target mutation or salvage publication;
`mutated: false` does not establish no mutation when `mutation_uncertain` is
true. Preflight failures before native removal do not set this uncertainty.
A published salvage bundle's recovery path MUST remain in the action report
even when later verification, synchronization or removal fails, and in the
outcome journal whenever that record can be durably written.
Such failures remain failed actions, claim no reclaimed bytes, and cannot
become a successful no-work automatic receipt.

Apply maintains an owner-only operational journal, not desired state. Before a
destructive syscall it durably records the plan/action digest and `started`;
afterward it durably records the outcome and measured bytes. On restart, a
`started` action without an outcome is reported as `uncertain` and is resolved
only by the same exact-target re-check; it is never assumed applied. Journal
write or sync failure prevents the destructive syscall and is an operational
failure.

**A journal is scoped to one plan, and a run rotates it.** The journal answers
"what did *this* run do, and what is uncertain from the run before it". It is
not an archive, and it MUST NOT accumulate across plans: a journal bound to one
plan digest and never rotated makes the second run on a host refuse until a
human deletes a file, which is the worst available failure shape for an
unattended verb — it succeeds once and fails on every tick thereafter, silently
and forever. This was found by dogfooding rather than by tests, and it is
recorded here so the rule is inherited rather than rediscovered.

The rule: a run whose plan digest differs from the journal's rotates it,
retaining exactly one previous journal. Rotation MUST happen only after the
previous journal has been read and its `uncertain` actions resolved or
reported, because the retained copy exists for crash recovery and for nothing
else. A journal that cannot be read, rotated, or written fails the run closed,
as any journal failure does.

This rule is not storage-specific. Any class that journals — including any
future access journal — inherits it, and a class that invents its own retention
scheme is a defect rather than a variation.

Any command that combines config with a host probe reads and hashes the config
before and after the probe. A change produces no plan and no prescription-health
claim. This detects non-hostctl edits that advisory locking cannot prevent.

Locks are per host and per class, and classes contend only with themselves.
Because classes are independent by construction (§2), class X MAY plan or
apply while class Y is mid-apply; no correctness property may depend on
cross-class exclusion. The invariant is that **every candidate has exactly one
deciding class**, so no outcome depends on which class ran first. Overlapping
root paths are therefore admissible exactly when the documents themselves prove
the classes' candidate sets disjoint, without seeing the filesystem and without
cross-class precedence. An overlap with no such proof is a prescription defect:
config validation MUST reject an overlap it can state, and `doctor` MUST report
one it observes. Each recognised proof is a validator rule; a new proof shape
is additive and needs a validator change, never a host branch. The proofs
recognised today:

- **Disjoint by candidate kind.** `worktree_artifacts` (staged
  generated-artifact basenames) and `worktree_reclaim` (linked worktree roots)
  select different candidate kinds, so the pair is disjoint by handler rather
  than by `exclude_globs`.
- **Disjoint by stated subtree partition.** Two `worktree_artifacts` classes
  rooted at the same path, when one class requires
  `enclosing_container_has_file` and the overlapping roots state a mutual
  literal-name prune. Every `container_names` entry of that required sentinel
  MUST be a member of the other class's overlapping root `exclude_names`, and
  every `discovery.artifact_names` entry of that other class MUST be a member
  of the enclosing class's overlapping root `exclude_names`. Scope already
  applies `exclude_names` as an exact basename match at every walk depth and
  does not descend into a matching directory, so the outer scanner cannot
  select inside the named containers and the inner scanner cannot select
  inside the outer artifact directories. Different root paths remain
  overlapping because a nested root could start below the other scanner's
  pruning boundary. A defined but unrequired enclosing sentinel, a container
  name or outer artifact name missing from the corresponding `exclude_names`,
  or any covering that would require inferring names from globs is no proof.

Neither proof is cross-class ordering: either class still applies
independently. Where classes may still select nested paths, a bounded batch
defers the nested candidate rather than ranking one class above another
(§6.1). The prescription source is the one shared input, and it needs no
cross-class lock: every apply binds the content digest it read once, so a
concurrent config update invalidates remaining actions through the per-action
re-check rather than through blocking.

Status, capabilities, plans, inventory, and doctor take the shared
per-host/per-class advisory lock; apply takes it exclusively from preflight
through its final journal record. Locks use a fixed, owner-only, pre-provisioned
runtime inode reported by `context`, work without a GUI on Darwin and Linux, and
are released by the kernel on process death. A read-only command never creates
the inode; if it is absent, consistency-sensitive commands fail and context
reports the installation defect. The default is no waiting. Lock contention or
a lock timeout is a reported refusal, including holder metadata when safely
available. Unattended `storage auto` is the one bounded exception: it polls the
same inode with capped backoff for at most three minutes, below the shortest
admissible supervisor interval, and cancels that wait on SIGINT or SIGTERM. This lock only coordinates hostctl. It is not the safety argument
against other writers — those are excluded by nothing hostctl controls, which is
why every action re-derives its gates immediately before acting (§6). What the
lock cannot provide is a single decider: hostctl MUST NOT apply a class while
another automated authority still acts on that class, unless that authority
participates in the same lock protocol. One acting authority per class is the
§12 cutover invariant, and it holds whether or not the two would race.

## 7. Doctor, and the two directions of drift

`doctor` MUST check drift in both directions:

1. **Host drifted from prescription.** The ordinary case. The prescription says
   a reaper is loaded; it is not.
2. **Prescription drifted from host.** The case that actually bites. The
   prescription is running happily and no longer describes reality — a scope
   that matches nothing, a path that no longer exists, a rule whose selector has
   silently stopped selecting.

Direction 2 is the failure mode this project was created by. It cannot be
derived from "zero eligible deletions": an empty class may be healthy. The
coverage contract and the counts vocabulary below are class-generic — every
class with automatic policy MUST declare measurable coverage floors in its own
schema; storage's field names are used here for concreteness. Every
automatic policy class therefore MUST declare a measurable coverage contract:
`min_discovered_items`, plus either a positive `min_matched_items` or an
explicit `allow_no_matches` exception with a reason and expiry.
`discovered_candidates` means items yielded by discovery: entries reached by
bounded discovery or artifact directories found by staged worktree discovery,
never intermediate paths traversed to find them. `matched_candidates` means
entries selected by names/markers before age, size, pressure eligibility, and
destructive gates. `eligible_candidates` counts candidates that pass those
gates. `planned_candidates` counts eligible candidate roots that contribute at
least one action after applying that class's plan budget, while
`planned_actions` counts the literal filesystem actions contributed by the
class. Doctor also reports `vanished_candidates`, roots, selector digest,
assertions, and an evidence sample.

Both `doctor` and `plan` report `planned_candidates` and `planned_actions`. A
recursive eligible directory can therefore make `planned_actions` greater than
`planned_candidates`. The plan artifact's per-class `planned_actions` counts
sum exactly to `limits.planned_action_items`; `limits.max_action_items` and
`limits.max_action_bytes` are the per-class ceilings. Doctor reports those same
per-class counts and the same limit/truncation projection. Candidate counts in
both outputs come from the same class evaluation used to build that projection.

A name listed in `artifact_names` that has no corresponding rule in a required
`parent_has_file`, `enclosing_container_has_file`, or `parent_has_dir` sentinel is a prescription
bug: config validation MUST reject it. The same basename, if it still reaches
evaluation, is `unselectable`: it is visible in evidence and MUST NOT count toward
`matched_candidates`. Matches that can never pass a required sentinel must not
satisfy a coverage floor. A required `enclosing_container_has_file` sentinel
MUST also reject any `artifact_names` entry that equals one of its
`container_names`, so an auto class cannot select both an enclosing build
container and the compiler-output directories inside it.

An expired exception, a missing root, discovery below its floor, or a selector
that cannot be evaluated is direction-2 drift. Matches below their floor are
drift. Zero eligible candidates or planned actions can still be healthy: age,
retention, and protect gates are expected to admit nothing. A class MAY set
`min_eligible_items` (>= 1) when empty admission is itself a failure; omitting
it preserves the zero-eligible-healthy default. There is no `allow_no_eligible`
exception — that would force expiry paperwork onto every age-gated class. A
probe error or insufficient permission is `indeterminate`, not healthy, and
makes doctor fail closed. This makes the motivating 2-of-76 layout change
expressible and testable as, for example, `min_discovered_items: 60` and
`min_matched_items: 60`; merely checking that one root exists would not catch it.

**Severity decides the verdict, and a warning is not a refusal.** Every doctor
finding carries exactly one severity, and the severity — not the finding's
identity — determines the outcome:

- `critical`: the host does not satisfy its prescription. `doctor` refuses:
  `ok: false`, exit `2`, and `result.healthy` false. The refusal MUST name the
  critical findings that failed the verdict.
- `warning`: a threshold the prescription itself declares as advisory was
  crossed, or a condition worth reporting that has not invalidated the
  prescription. `doctor` succeeds: `ok: true`, exit `0`, `result.healthy` true.
  The finding stays in `result.findings` and MUST also be echoed in
  `envelope.warnings`, so a consumer keying on codes sees it without reading the
  result body.
- `information`: an input that could not be judged. It has no effect on the
  verdict in either direction.

A prescription that declares both a warning and a critical floor for the same
quantity has already said which of the two is a refusal; a tool that refuses at
both has discarded the distinction the prescription drew. `warn_free_gib` is
exactly this case: a host between its warning and critical free-space floors is
in the state the warning floor exists to name, and reporting that state as a
refusal — with every class healthy and nothing else wrong — trains every
consumer to ignore exit `2` from `doctor`, including the critical one. A
threshold whose only tier is named a warning (`growth_warn_gib_per_hour`) is
advisory for the same reason. `result.healthy` therefore means "no critical
finding", and `ok` continues to be true only for exit `0` (§8).

Every `doctor` envelope MUST carry at least one `next_actions` entry, on the
refusal path as much as the success path. A refusal that names no way forward
is the failure this rule exists to prevent: the codes registry already records a
remediation command for each finding, and an envelope that omits it forces every
caller to re-derive it.

Suggested `hostctl` commands in `next_actions[].details.argv` and whole-host
doctor subsystem `argv` MUST preserve the invocation's explicit `--config` and
`--class` selections when the destination command accepts those flags and the
suggestion does not already name a selection. In particular, a class-scoped
doctor must not suggest an unscoped plan. Source-management commands retain
their own source authority and do not accept `--config`; class-independent status
commands do not accept `--class`. Apply still requires its explicit frozen plan.
A suggestion is a request, and a request cannot answer itself (§11.6): it never
carries an acknowledgement, overwrite permission, or other action-authorizing
flag forward. Argument arrays remain arrays (including paths with spaces); a
suggestion grants no permission to act and any declared placeholder still
requires caller input.

An apply that reclaims nothing observable while headroom is below the
prescribed reserve, or that cannot re-probe free space after successful
removals, is a named `ineffective_reclaim` finding and a partial failure, not a
quiet success. Journaled reclaimed bytes and the observed free-space change
measuring differently is not that finding: on a copy-on-write filesystem,
clones share extents, purgeable space and snapshots defer release, and
concurrent writers move the baseline for the whole apply window, so byte
agreement is not a property an honest run can promise. A disagreement beyond
tolerance MUST be reported, with both numbers, as the
`reclaim_measurement_divergence` warning on an otherwise successful run.

Where the filesystem can say how much of a file no clone shares, apply asks it
in the same bounded walk that measures the action and reports the answer as the
action's `measured_private_bytes`: the part of `measured_bytes` removal can
free. On APFS this is the per-file private size attribute; a volume or
platform that does not answer leaves the field absent, never zero. Summaries
add `measured_private_reclaimed_bytes` over answering actions and
`private_unmeasured_actions` counting the rest, so "did not ask" stays distinct
from "nothing was private". An estimated (entry-limit) measurement, a moved
archive, or any incomplete walk has no private answer. Divergence details carry
both figures. When a class's applied removals measure at least 1 GiB, every one
answered, and their private bytes are under a quarter of the measured bytes,
the run MUST name that class in a `reclaim_shared_extents` warning: it is
deleting clones of something that survives, and a green run that freed little
is the failure this specification exists to make loud. Private bytes are
evidence only; they change no budget, ordering, admission or exit status.

### 7.1 The whole-host fan-out

`hostctl doctor` answers one question — does this host satisfy every
prescription it has? — by asking each class's own read-only `doctor` and
reporting each answer as its own row, with the class's exit code, registered
codes and a reason.

Each row carries exactly one state:

- `healthy` / `unhealthy` / `unavailable` are **verdicts**. `unavailable` is the
  fail-closed answer for a class whose doctor could not reach a judgement at
  all — a held lock, an indeterminate probe, an unusable prescription source —
  and MUST NOT be reported as healthy.
- `not_configured` means the class was looked up and this host has no
  prescription for it. It is an answer, not a verdict.
- `not_evaluated` means the fan-out deliberately did not run that class's
  doctor, and MUST state why. A class whose doctor is not `read_only` belongs
  here: it is declared and skipped, never quietly run and never quietly
  dropped.

The overall state is the worst **verdict**. A row with no verdict never colours
it, and the result MUST therefore state, per class, both what the verdict covers
and what it excludes with the reason. This is §7's rule about "did not look"
versus "looked and found nothing" applied to a whole host: a verdict that
silently omitted the classes it never judged would be exactly the green run that
did nothing.

The exit code is the most severe of the exits of the classes that produced a
verdict, in §8's order for multiple failures. A host where no class produced a
verdict has nothing to assert and exits `4`; it is never `0`.

## 8. Output and failure contract

Stdout carries results and nothing else: one line holding one JSON document by
default. A command that exits nonzero writes nothing to stdout, ever.

Every nonzero exit writes one JSON line of at most 300 bytes to stderr, parse
failures included, as the last line there. When the failure has a result, such as
doctor findings, a partial apply or lint diagnostics, the document that carries
it is the stderr line just before:

```json
{"code":"config_not_ready","message":"... (state=absent)","retryable":false,
 "write_sent":false,"next":"hostctl explain --code config_not_ready"}
```

`message` names what was wrong and is cut visibly when it would not fit; it never
repeats a word that may be a secret value. `next` is one command that parses.
`retryable` is true only for contention, a deadline or a race, where the same
command can succeed with nothing changed. `write_sent` is false only when
nothing can have been written. On success stderr is empty, except for commands
documented as streaming progress there.

`--output text` renders the same result as short plain lines instead of JSON; it
changes presentation, not meaning or exit status. `--output json`, which `--json`
abbreviates, is the default. Both are accepted at any position.

The complete normative envelope, which `--verbose` prints, is:

```json
{"schema_version":"1.0","command":"storage.status","request_id":"...",
 "generated_at":"...","host":{"id":"..."},
 "config":{"state":"ready","source":"...","digest":"..."},
 "side_effect_class":"read_only","ok":true,"result":{},
 "warnings":[],"errors":[],"next_actions":[],
 "limits":{"limited":false,"reason":null}}
```

With `--verbose`, a failure prints that envelope on stderr in place of the
default lines, so stderr is one JSON document. The default document is the same envelope with these
members left out, and nothing else changed:

- `null` and empty envelope members, and empty `details`. `limits.limited` is
  always present.
- For a successful class `status` with a `ready` config: `host`, `request_id`,
  and every `config` member but `state`. `generated_at` stays, so freshness is
  always stated. A config that is not `ready` is reported whole.
- `null` members of results that only observe: context, doctor, status,
  inventory, capabilities, census, preview, lint and install admission. Frozen
  plans, review sheets, activity receipts and the results of commands that can
  write keep every member, because callers save them and hand them back.

An empty array inside a result is always printed: it means "looked and found
none", which an absent member does not.

`version`, `help`, `schema` and `explain` answer from the binary alone. They read
no host fact, clock or config, and their document has only `schema_version`,
`command`, `ok`, `result` and `errors`, with or without `--verbose`.

A class `status` lists exceptions first. By default it prints `counts`, the rows
that need attention, and `healthy_omitted`, the number of rows left out; `total`
and every nonzero count are stated. `--all` prints every row and every count.
`secrets status` states `assurance` once per backing, and a row carries its own
only where it differs. `services status` leaves inspection and recovery argv to
`--service NAME` and `--all`. `storage status` leaves out device evidence and
per-class trends, and counts the trends in `class_trends_omitted`.

`warnings`, `errors`, and `next_actions` are arrays of objects with stable
`code`, human-readable `message`, and structured `details`; consumers MUST use
codes, not messages. `result` is a command-specific object, or `null` on a
failure that has none. `limits.limited` is true for any item, byte, time, or probe
budget that stopped work, and says which budget was hit. Unknown fields may be
ignored; missing required fields are a schema violation. Paths and secret values
are redacted according to the command schema, never opportunistically.

`request_id` is a UUID generated in memory for the invocation, and all envelope
timestamps are UTC RFC 3339. Command schemas state which result fields may be
`null`. In a result whose nulls are dropped, an absent field that its schema
allows to be `null` means `null`; `--verbose` prints it. An empty collection is
never interchangeable with either.

`context.result.human_gates` is an array of `{id, status, reason, evidence}`.
Status is `satisfied`, `required`, or `unavailable`. A plan names every human
gate its handler requires; apply re-probes each one and refuses unless all are
`satisfied`. A TTY or GUI process existing is not evidence that a human approved
the requested action.

Every command declares one `side_effect_class`: `read_only`,
`local_operational_write`, or `external_side_effect`. `storage.apply` is
`local_operational_write`; deletion is not mislabeled merely because it has no
network effect. Read-only commands do not refresh config, create locks or cache
files, update access times intentionally, or append observation history.

Exit codes are stable: `0` complete success; `1` CLI usage error; `2` safety or
capability refusal with no requested action performed; `3` partial completion;
`4` absent, stale, host-mismatched, or malformed config/input; `5` operational
or internal failure. A limit before any action is a refusal (`2`); a limit after
some actions is partial (`3`). Multiple failures use the most severe outcome in
the order `5`, `3`, `4`, `2`, `1`. `ok` is true only for exit `0`. A signal or
crash may prevent an envelope; apply's journal must make the uncertain action
visible to the next run.

The argv grammar is the bundled command contract, `command-contract.json`,
which `hostctl help --all --json` prints. It lists each command's argv words and
the flags the command accepts and requires. Its `flag_arity` map says whether
each flag token consumes the next argv word (`value`), stands alone (`switch`),
or depends on the command (`per_command`, which each command that lists the flag
resolves in its own `flag_arity`). A token absent from that map is not a flag
the parser accepts.
The parser resolves commands and flags from this table, not from a list of its
own. An argv that matches no entry is a usage error, and nothing runs.

Asking for help never acts. `--help` or `-h` anywhere in an argv prints help for
the command or family the argv names, even where a `value` flag would consume
the word. Help is plain text on stdout with exit `0`: at most 2 KB for the root
page and 1.5 KB for one command. `hostctl help [WORDS]` prints the same pages.
Naming an unknown command is a usage error with or without `--help`.
`hostctl --version` is `hostctl version`.

`hostctl schema` lists bundled normative JSON schemas and their digests. All
examples in this document are illustrative subsets unless labelled normative.

## 9. Configuration

One implementation, many config repos: the behaviour/facts split of §1, applied
to storage on disk.

- **This repo** ships behaviour, adapters, and schemas. It contains no machine
  facts.
- **`machine-config-<host>`** holds the desired state: class definitions,
  thresholds, roots, markers, pins.
- Config resolution is deterministic: explicit `--config <dir>` first, then the
  configured managed source, then the legacy host-local source pointer when no
  managed source is configured; there is no cwd search. A configured managed
  source with no matching host prescription is a refusal and MUST NOT fall back.
- The managed source is a cache of a private reviewed Git repository. Init and
  update are explicit local-operational-write commands; read-only commands never
  fetch, pull, repair, materialise, or activate config. Update fetches only the
  configured ref, requires a clean checkout and a fast-forward transition, and
  records the applied commit atomically. A mutating update that acquired the
  overlap lock also atomically replaces a bounded owner-only last-attempt receipt
  in the managed source base when that attempt closes. The receipt records
  schema, start and finish timestamps, ok, a closed outcome, registered codes,
  and the applied commit only after final provenance verification succeeds. It
  MUST NOT contain raw messages, URLs, credentials, environment, the envelope, or
  config content. Overlap refusals and read-only commands MUST NOT write or
  replace that receipt. A receipt write failure is an error and MUST NOT be
  reported as success. A clean checkout at a different commit
  is not called dirty, but it is unapplied and cannot authorise planning.
  The last explicitly fetched reviewed commit lives at `refs/hostctl/reviewed`,
  outside remote-tracking namespaces. Init starts an empty repository; init and
  update fetch exactly the enrolled ref into that private destination with an
  empty Git refmap, never a wildcard branch refspec or implicit tracking update.
  Ordinary remote-tracking fetch/prune MUST NOT replace or delete this marker.
  If the private marker is absent, read-only inspection MAY use the legacy
  `refs/remotes/origin/hostctl-reviewed` as comparison evidence. Only a legacy
  value equal to the applied commit in the source state can satisfy readiness
  or be migrated. Update verifies that equality under its overlap lock before
  any fetch, then atomically creates the private marker without overwriting an
  existing ref. It leaves the legacy ref in place. A mismatched legacy value
  retains the reviewed-ref mismatch and refuses update; a missing or
  uninspectable marker remains unknown/unavailable, never implicitly trusted.
  Status exposes registered warnings for an occupied cached legacy name
  (`config_source_reserved_ref_collision`) and additional registered worktrees
  (`config_source_linked_worktrees`). The former can represent a legacy marker
  or a fetched colliding remote branch; read-only inspection cannot establish
  remote branch presence or freshness. Worktree enumeration uses NUL-framed
  records so paths cannot fabricate entries. Linked worktrees share refs, so
  development SHOULD use a separate clone. These are warnings rather than
  refusals: the private namespace isolates ordinary fetch/prune, while the
  unchanged commit, cleanliness and ancestry gates still decide readiness.
  Failed local ref or worktree probes are unavailable and fail closed. Warnings
  appear in source status and command envelopes, including doctor diagnostics;
  they do not change successful exit codes or authorise mismatched provenance.
  A derived user-supervisor unit MAY invoke `config source update` on a native
  launchd or systemd timer. That unit is computed from the binary contract, not
  from a second desired-state store: its argv is exactly `config source update`,
  the remote and ref are the already-enrolled values in managed source state, and
  install, enable, disable, and remove are explicit plan/apply operations. The
  schedule MUST NOT init, change remotes, pull a binary, or reset a dirty,
  missing, or non-fast-forward checkout. A disabled unit is not invoked. Install and enable require enrolled source
  state; disabling or removing a derived unit remains possible after that state
  is lost, using the same ownership and plan checks. An unenrolled host refuses
  update before fetch. Concurrent updates refuse rather
  than wait. Update enforces one shared 120-second deadline across its Git probes;
  systemd additionally bounds service startup. launchd ExitTimeOut bounds shutdown,
  not runtime. Schedule commands use the installed hostctl launcher on PATH,
  verified against the running executable, so upgrades keep the scheduled path stable.
- Managed host selection scans only
  `hosts/<name>/<class>/*.{json,yaml,yml}` and binds each file's `host_id` to the
  live probed host identity. Human host names are directory labels for people;
  the bound `host_id` is the authority, and a mismatch is `host_mismatch` rather
  than a fallback. One repository MAY carry many hosts and many classes; a host
  MAY be prescribed for one class and unprescribed for another, and an
  unprescribed class reports `absent` rather than borrowing another host's or
  another class's prescription.
- A prescription repository is expected to be **private**, and `hostctl` MUST
  behave identically whether it is public or private: no telemetry, no implicit
  network access on read paths, and no command that transmits prescription
  content anywhere. Git authentication remains owned by native Git/SSH (below),
  so private-repo access needs no credential handling inside `hostctl` at all.
- The source identity includes canonical path, host id, commit (when Git-backed),
  cleanliness, content digest, `reviewed_at`, and `valid_until`. Its state is
  exactly one of `ready`, `absent`, `malformed`, `unavailable`, `host_mismatch`,
  `dirty`, or `stale`. `unavailable` means inspection failed (including read
  denial or a failed local Git probe), with a diagnostic and remediation; it
  never satisfies ready-config admission. `malformed` means inspected invalid
  content or a verified provenance mismatch. `stale` means `valid_until` has
  passed; lack of network knowledge is
  reported separately as `remote_freshness: unknown`, never guessed to be
  current or stale. Activation receipts are operational provenance, not a
  second desired-state source.
- `reviewed_at` and `valid_until` are required UTC RFC 3339 values, and
  `valid_until` MUST be later. A missing or invalid value is `malformed`, not an
  infinite validity period.
- `version`, `schema`, `context`, `capabilities`, and factual inventory/status
  probes work without config and report `config.state`. Prescription-derived
  fields are `null` with a stable warning, not filled by defaults. `plan`,
  `apply`, and prescription agreement in `doctor` require `ready` config;
  otherwise they make no mutation and exit `4`. Malformed or unknown fields,
  duplicate class names, non-canonical roots, and host-id mismatch fail closed.
- Successful factual `status`, `inventory`, and `capabilities` probes without
  ready config exit `0` with a config warning; they do not claim prescription
  health. `doctor`, `plan`, and `apply` exit `4` in that state. A failed
  `capabilities --require` is instead a gate refusal (`2`).
- A dirty source can be inspected by read-only commands but never authorises a
  plan or apply. A plan binds the complete content digest, not merely Git HEAD.

`config source init --plan` and `config source update --plan` are read-only and
list their complete intended local operations without creating the cache or
contacting the remote. Actual init/update are `local_operational_write`; Git
authentication remains owned by native Git/SSH. Source status compares against
the last explicitly fetched reviewed ref and therefore reports network remote
freshness as `unknown`.

### 9.1 Prescription index and document lint

`context` MUST include `result.prescriptions`, a fixed-order index of `host`,
`storage`, `secrets`, `packages`, `managed-files`, `services`, and `workspace`
documents in the selected host root. Each entry carries `class`, `paths`,
`state`, and `inspect_argv`. `result.service_orientation` lists the prescribed service
names and expectations with counts, and no argv. This is presence evidence only: `present` never
means valid, current, available, or healthy. `absent` means the known document
paths were inspected and absent; multiple storage formats are `ambiguous`;
inspection errors or non-document objects are `indeterminate`; an unresolved
source is `not_inspected`. Inspection commands MUST preserve the selected root
with `--config`; an unknown root produces an empty argv. Host metadata points
to `config lint`; class documents point to their read-only `status`. The index
MUST NOT run a class doctor, resolve an account, or read a secret value.
Derived supervisor settings remain part of the storage prescription.

`config lint --config DIR` MUST validate every supported document present in
one explicit host root, including `host.json` and roots without storage. The
class decoders MUST share syntax, semantic, duplicate-key, and ordered UTC
validity checks with runtime loading. The validator does not bind to the live
host, require clean Git state, resolve `current_user`, or inspect prescribed
resources; the envelope retains the ordinary host/source provenance projection.
All present documents MUST name the same host id. Elapsed validity is a warning,
never authorization to use an expired prescription. Unsupported class documents
remain outside the fixed layout; this command is not a repository-wide scan.

Successful lint exits `0`; any invalid, ambiguous, inaccessible, or conflicting
supported document, or a root with no supported documents, exits `4`. Failure
puts the `diagnostics` and the same document coverage in `result`, in place of
the summary fields. Coverage is `result.documents` either way. Entries are `valid`,
`invalid`, `absent`, `ambiguous`, `indeterminate`, or `not_inspected` when
the host root could not be resolved. The original summary fields
continue to describe storage when present, otherwise the first valid document;
`class_count` and `classes` remain the storage-policy summary and are `0`/`[]`
without storage. `expired` means at least one document expired; each warning
names its file. Native account resolution remains runtime-only.

Lint reads at most 16 MiB per document, or the existing 64 KiB workspace bound,
and reports at most 50 diagnostics. Exceeding a bound MUST be explicit in
`limits` and MUST NOT succeed. Input must be a regular file; special-file races
must not turn lint into a wait for a writer. Repeated reads create no artifacts,
fetch nothing, and perform no repair. Current binaries always emit both indexes;
their new fields remain optional in the bundled v1 result schemas so recorded
older envelopes retain their meaning. Tests enforce their presence on current
results on macOS and Linux.

### 9.2 Starter storage prescription (`storage init`)

A host with no config repository has nothing for `plan` to evaluate. `storage
init --config DIR --root DIR [--root DIR]... [--plan]` is the on-ramp: it writes
one reviewable storage prescription into an existing host root so that
`config lint`, `storage doctor` and `storage plan` can run immediately. It adds
no resolution path. The written root is selected exactly like any other, by
an explicit `--config`, and a host with a managed source or pointer keeps it.
The full config repository remains the full-power path; the starter is a file
in the same layout, to be committed, edited and eventually moved into one.

The starter is data rendered from host facts the binary can observe: the probed
host id, the account's canonical home and cache directories, and the `--root`
directories the caller names as holding git checkouts and linked worktrees.
It is conservative by construction:

- Every class is `eligibility: review`. The starter can plan no action until a
  person acknowledges specific candidates (§11). It declares no `supervisor`,
  so no cleanup is scheduled and `auto` has nothing to act on.
- It declares the built-in `claims_publisher` (§11.3.1) over the `--root`
  directories, writing to a per-account state path beside the runtime
  directory, and both worktree classes read it through `active_claim`. Until
  that document is fresh, every candidate in those classes is retained by the
  claim gate. The publisher's unit is the only one the supervisor derives from
  the starter.
- Every class uses only shipped gates, honours the protect marker
  `DISK_SPACE_KEEP`, and opts into no narrowed veto: no judgment, salvage,
  ignored-content disposal, merged-work proof or disposable marker. Whole
  linked worktrees require plain containment of HEAD in a ref advertised by the
  `origin` remote.
- Coverage floors are unknown on a new host, so each class carries an
  `allow_no_matches` exception whose reason says so and which expires with the
  prescription. The validity window is 90 days, after which the prescription
  is `stale` and plans refuse until a person reviews it.
- Classes: build output (`node_modules`, `.next`, `target`, `.build`) inside
  worktrees, each beside its regenerating manifest and required to be
  git-ignored with no tracked content; whole linked worktrees; tool caches
  that their tools re-create on demand; and, on macOS, Xcode DerivedData. Cache
  roots are `optional`, so an absent cache is not a coverage failure.
- Every class is aged by the newest change anywhere inside the candidate
  (`age.source: recursive`), because a file written deep in a tree does not
  refresh the tree's own timestamp. The walk reads every entry of a candidate
  that holds up to 5,000,000 of them, within the per-candidate evaluation
  deadline. A candidate too large or too slow to read completely is never
  planned from a partial age (§11.0).

Init MUST NOT overwrite. Any existing storage prescription name (`.json`,
`.yaml`, `.yml`) in any form refuses with `storage_init_prescription_exists`,
and so does an inspection error. Publication writes a private temporary file
beside the target, re-checks that no prescription name has appeared, and
publishes with a hard link that fails rather than replace a file. Init does not
create the host root, does not initialise Git, and refuses the managed
config-source cache, a root that is the home directory or one of its ancestors,
a missing root, and roots for which the storage validator rejects the rendered
document. The home directory and its ancestors are recognised by file identity,
so another spelling of the same directory on a volume that ignores case is
refused too. The document is validated by the same decoder and validator runtime
loading uses before anything is written. A host with no verifiable host id
refuses. A root inside a Git repository is left dirty with a warning, because
a dirty source never authorises a plan. When the written root is `ready`, init
offers `next_storage_publish_claims`, `next_claims_publisher_supervisor` and
`next_storage_plan`, in that order; otherwise it offers only `next_config_lint`.

`--plan` is `read_only`, writes nothing, and returns the exact document and its
digest. Without `--plan` the command is `local_operational_write`. Exit `0` on
success, `2` on any refusal, and `5` when the write itself fails. The committed
examples under `docs/examples/storage-starter/` are the starter rendered for
fixed example facts, and a test fails when they drift from the renderer.

## 10. Prescription expressiveness

This section resolves what was the leading open question of this design, now
recorded as resolved in §14: how much policy a prescription may express before
it becomes a programming language with a JSON syntax, and how little before
every new host shape needs a change to this binary. The evidence is
`docs/schema-gaps.md` — eight policy shapes one real host needed that a
handler-only schema could not state — plus a ninth found later: gating on the
state of a pull request in a code-hosting service.

**Decision.** A prescription expresses policy through a **closed, conjunctive
gate vocabulary** shipped and versioned by this binary, combined with **typed
parameters to a closed set of compiled handlers**. There is no escape hatch: a
prescription MUST NOT name an executable, script, expression, or template to be
evaluated, on this host or anywhere else. The reason is binding, not distrust of
code: a prescription's digest must bind what it means, and an executable's
meaning is not in the digest. Storage schema v2 (§11) is the first instance of
this model, not a special case of it.

**Judgement that the vocabulary cannot state comes from a decider, not from an
executable.** A model or a person may weigh evidence no closed predicate can
express. That judgement enters hostctl as an answer — attributable, bound to the
exact state judged, fresh, and re-derived before acting (§11.6) — through a
shipped reader for a named authority. The prescription names where answers come
from and what they may decide over; it never names the program that decides.

### 10.1 The five-part skeleton

Every class prescription MUST decompose into the same five parts, whatever the
class manages:

1. **Scope** — what the class looks at: roots, supervisor domains, package
   universes, unit sets. Scope entries are literal and enumerable; there is no
   computed scope.
2. **Selection** — which discovered items the class manages: names, globs,
   markers, exact pins. Selection is the only part that can widen the set of
   items a class may act on, and it is what coverage floors (§7) measure.
3. **Gates** — typed predicates that must all hold before an item may be
   mutated. Gates are the safety argument, stated declaratively.
4. **Handler and parameters** — which compiled algorithm runs and its typed
   parameters: discovery staging, traversal order, ranking mechanics, budgets.
5. **Coverage** — the floors that make a silently vacuous selector fail
   (§7), so a prescription that has stopped describing the host says so.

Each class defines its **candidate kind**: the typed object its discovery
yields — identity, name, and the class-declared facts a gate may test. A gate
predicate declares which candidate kinds it applies to. The skeleton, the gate
composition rule, the audit rule, and the versioning rules below are
class-generic; the vocabulary *entries* are per-domain, because a predicate
designed only around file deletion is storage-shaped and would fail every
other class.

### 10.2 Gates: composition and bounds

Gate composition is fixed as **fail-closed conjunction**. A candidate is
eligible only when every declared gate passes. There is no disjunction between
gates, no negation of a composite, no nesting, no references between gates or
between classes, no variables, no user-defined predicates, and no arithmetic
beyond the literal comparisons a predicate's own closed parameter schema
declares. A predicate MAY carry bounded internal structure (such as `all_of`
and `any_of` file sets) only where its own schema defines it.

Each predicate type MUST: be compiled into the binary; have a closed parameter
schema; declare the candidate kinds it applies to; terminate on bounded input
within a declared probe budget; and define its indeterminate outcome. An
indeterminate predicate — timeout, permission denial, ambiguous output,
unavailable prober — is a gate that did not pass, never one that did.

**The monotonicity rule**, which is the reason composition is conjunction and
not an algebra: adding a gate to a class MUST only shrink the set of items
that can be mutated. The set widens through exactly two doors, each separately
reviewable: Selection, which is enumerated and coverage-floored, and an
authorised decision (§11.6), which is attributable, state-bound and recorded in
the plan — judgment admission (§11.5) is the recorded instance. A construct that
widens the set from inside the gate language — `or` across gates, `not` over a
composite, conditional gates — breaks the property a reviewer relies on and is
not added to the vocabulary. A requirement that appears to need one is almost
always two classes of different width, or a question for a decider; it is a
design event, not a schema patch.

This is also the boundedness argument. The gate language has no iteration, no
recursion, no references, and no user-defined terms, so evaluation is a single
pass, linear in candidates times declared gates, and the language cannot
become Turing-complete by accident: every path to expressive power runs
through adding a construct this section forbids.

**Admitting a vocabulary entry.** A new predicate type is admitted only with
the concrete prescription that cannot otherwise be stated, a statement of its
indeterminate semantics, and its candidate kinds. It MUST pass the audit rule
below. A predicate derived from a single host is admissible — several v2
predicates were — but it is reviewed for what it would mean on the other
reference platform before the class schema that carries it freezes.

### 10.3 The audit rule

The review criterion for this whole design is: **can a reviewer reading only
the prescription tell what will be deleted — or disabled, removed, or
downgraded — and why it is safe?** This section makes that a placement test
for every field:

A reviewer reading only Scope, Selection, and Gates MUST be able to state
every item shape the class may destroy and every condition under which an item
is spared, without reading Go. Any field that decides *what may be destroyed
or spared* is policy and belongs in those parts, wherever it currently lives.
Handler parameters MAY configure only how discovery is staged, how trees are
walked, how candidates are ranked, and how work is budgeted — never whether an
item is destroyable.

A class that admits decider answers still passes this test, because the
reviewer can read what the decider is allowed to decide over: the authority
named, the candidate shapes it may answer for, the gates that still hold
regardless of the answer, and the freshness bound. A reviewer does not need
to predict the answer; they need to know its blast radius.

A known violation of this rule exists in storage schema v2 and is recorded in
§11 rather than hidden: `sub_actions.relative_globs` names destroyable
descendants of retained items inside handler parameters.

### 10.4 External-fact gates

The ninth recorded gap gates deletion on the state of a pull request in a
code-hosting service — a fact that lives outside the host. Such a gate is
admissible under this model only as a compiled predicate type that:

- is backed by a typed adapter capability carrying §4 assurance, so what
  "merged" means and how it was verified is inspectable;
- requires the prescription to name the remote authority explicitly — network
  access on behalf of a gate is always prescription-declared, never implicit,
  which keeps §9's no-implicit-network rule intact;
- is evaluated only by commands whose contract declares the network read;
- treats unreachable, unauthenticated, timed-out, and ambiguous answers as
  indeterminate — the gate did not pass — and satisfies a gate only from an
  answer fresh within the bound the predicate declares. A remembered answer
  from an earlier invocation is not fresh for a destructive gate; reuse inside
  one bounded run is a freshness bound the predicate states explicitly.

The first external predicate is now specified: `remote_change_request` in
§11.2, arriving as a vocabulary entry under the rules below rather than as an
exception to them. This section fixes
the rules the first one must obey, so that it arrives as a vocabulary entry
and not as an exception.

**Facts owned by another authority on the same host** obey the same rules. The
fact does not have to be remote to be external: it is external whenever
`hostctl` is not the authority for it and must therefore ask, and can therefore
be told "I don't know".

The motivating case is the **active-claim** predicate family, and it is the same
failure shape recorded against a Linux temp class in `PLAN.md`: a directory
whose lifetime is a *session's* lifetime cannot be judged by its age.

This is additive to the age and version-control gates, not a replacement for
them. Recursive newest-mtime (§11) already catches a candidate something is
actively writing, and version-control gates already catch work that is dirty or
unpushed. Both remain the cheap first line. What neither answers is a candidate
that is **alive but quiet** — a build, a long computation, a blocked network
call, a session paused for review — whose newest write is genuinely old and
whose contents are genuinely committed, and which something nonetheless still
depends on. Version-control state is the sharper case: its blind spot is
precisely the *unrecoverable* work, because committed and pushed content is the
content a remote can restore, and uncommitted content is what deletion actually
destroys. The recorded Linux finding is the clean example, with no version
control involved at all: every candidate belonged to a running service, and they
passed a 168-hour age gate because those services had been up for weeks.

Age asks what happened to a candidate. This family asks whether anything still
depends on it, which is a different question. A predicate in this family answers
"does another authority currently claim this candidate?" and MUST:

- be backed by a typed adapter capability under §4, so *which* authority was
  asked, how it answered, and how fresh the answer is are all inspectable;
- name that authority in the prescription, never discover it by scanning the
  host for tools it recognises;
- treat an unreachable, unparseable, or timed-out authority as indeterminate —
  the gate did not pass — because "the claim service is down" is the moment a
  cleanup tool is most likely to delete live work;
- be a *retaining* gate only. An authority that reports no claim never makes a
  candidate eligible on its own; it only fails to block one. This preserves
  §10.2's monotonicity rule.

`agentctl` (§2) is the first intended adapter for this family, because it
already knows which executions are non-terminal and where they are working. The
predicate and its capability MUST remain generic: the vocabulary entry names the
*question*, an adapter answers it, and a host that has never heard of `agentctl`
reports the capability `unavailable` with evidence and keeps working. A
vocabulary entry named after a specific tool would be that tool's shape wearing
a costume, which §3 rejects for classes and this section rejects for predicates.

### 10.5 Versioning, and how it fails

- The vocabulary is part of the class schema version. A prescription naming a
  predicate type, handler, parameter, or enum value this binary does not know
  is `malformed` and fails closed (exit `4`) — never ignored, never defaulted.
- Adding a predicate type, handler, or optional parameter is a minor schema
  change. Removing one, or changing the semantics of one, is a major change.
  `hostctl schema` reports the schema versions the binary accepts.
- A prescription's meaning changes only through its own reviewed edit or an
  explicit major schema migration. Two binary versions that both accept a
  schema version MUST evaluate the same prescription identically; predicate
  semantics are pinned by tests in this repository.
- The fail-closed summary: unknown vocabulary is `malformed`; an indeterminate
  predicate retains its candidate and is reported; a Selection entry that can
  never pass a required gate is a prescription bug — rejected at validation
  where statable, `unselectable` at evaluation otherwise (§7).

### 10.6 What was rejected

- **A closed handler set alone** (the pre-v2 model): `docs/schema-gaps.md` is
  its verdict. Nearly every safety-relevant policy fell through into handler
  code, leaving the config carrying roots and decoration — prose again, just
  less readable, and every new host shape a Go change.
- **An escape hatch to host executables**: covers everything immediately and
  puts safety-critical policy back into unreviewed code — the exact failure
  mode §1 exists to prevent. It is also a plugin runtime by another name,
  which §3 rejects, and it breaks the review model: a prescription digest
  would no longer bind what the prescription means.
- **A free predicate algebra** (unrestricted composition with `or`/`not`):
  breaks the monotonicity rule, moves the audit burden from reading a list to
  mentally evaluating an expression tree, and disjunction is precisely where
  safety arguments quietly widen.

## 11. Class: storage (schema v2; v3 in §11.1–§11.3)

The first class, chosen because two independent incumbent implementations
already existed to derive the interface from: a declarative, config-driven
reclaim tool on one host, and an independently written set of five scheduled
single-purpose reapers on another. Deriving from both is what keeps the
interface from being one implementation's shape wearing a costume, and it is the
rule §3 now generalises to every class.

The closed normative shape is bundled as `storage-config.schema.json`. Its class
policy separates the safety gates a reviewer must be able to audit from the
typed algorithms an adapter executes:

```json
{"schema_version": "2.0", "host_id": "darwin:4F...", "reviewed_at": "...", "valid_until": "...",
 "headroom": {"warn_free_gib": 300, "critical_free_gib": 150,
              "protected_reserve_gib": 150, "growth_warn_gib_per_hour": 100},
 "plans": {"max_age_minutes": 30},
 "automatic": {"max_items": 500, "max_bytes_gib": 200},
 "classes": {"<name>": {"eligibility": "auto|review",
                        "handler": "<adapter handler>",
                        "handler_parameters": {
                          "discovery": {"mode": "bounded|staged_worktrees"},
                          "sub_actions": []},
                        "roots": [{"path": "...", "max_depth": 5,
                                   "all_children": false,
                                   "exclude_names": []}],
                        "name_globs": [],
                        "protect_markers": [],
                        "disposable_markers": [],
                        "sentinels": {}, "require_sentinels": [],
                        "age": {"source": "self|recursive|recursive_excluding",
                                "min_age_hours": 24,
                                "critical_min_age_hours": 6,
                                "exclude_globs": []},
                        "retention": {"keep_most_recent": 3,
                                      "size_floor_mib": 1024,
                                      "below_floor_min_age_hours": 1440},
                        "exact_pins": [],
                        "coverage": {"min_discovered_items": 1,
                                     "min_matched_items": 1,
                                     "min_eligible_items": 1},
                        "description": "..."}}}
```

This schema is the first instance of §10's skeleton: `roots` are Scope;
`name_globs`, markers, and `exact_pins` are Selection; `sentinels` +
`require_sentinels`, `age`, `retention`, and `eligibility` are Gates;
`handler`/`handler_parameters` are the typed algorithm; `coverage` is §7's
contract.

Named sentinels are composed as a fail-closed conjunction by
`require_sentinels`. `parent_has_file` rules are keyed by the candidate's exact
basename and carry `all_of` and `any_of` file sets that must sit in the
candidate's immediate parent. `enclosing_container_has_file` is the narrower
inner-artifact predicate: it walks literal parents of the candidate, bounded by
`artifact_max_depth` and stopping at the worktree marker, and passes only when
exactly one ancestor basename is in the sentinel's closed `container_names`
and that container's parent has the same `all_of` / `any_of` regular-file sets.
The walk uses `lstat`, refuses a symlink, path-escape, or out-of-root parent,
checks the evaluation deadline on each hop, treats a permission or walk-budget
failure as indeterminate, and treats a missing, unknown, or ambiguous enclosing
ancestor — or a walk that never reaches the worktree marker — as a failed
sentinel, not a pass. Its pass evidence names the candidate, the enclosing
container, and the owner package directory that holds the sibling manifest.
The deletion target remains the inspected inner directory: `Path` equals
`CandidateRoot`.

`parent_has_dir` is the immediate-parent project-bundle predicate, added in
schema 2.5. A git-ignored build directory whose parent contains a project
bundle cannot be stated with `parent_has_file`, because those bundles are
directories and their basenames are not one literal. Rules are keyed by the
candidate's exact basename. Each pattern is a single leading `*` plus a
literal dot-suffix, such as `*.xcodeproj` or `*.xcworkspace`. A path separator,
a bare wildcard, a `..` segment, an absolute or empty pattern, or a wildcard
after the suffix is malformed. Evaluation reads only the candidate's immediate
parent through a directory descriptor and stops once a fixed entry budget is
exceeded, without reading the rest. A pattern list is at most eight names,
each at most 64 bytes, and a sentinel maps at most 32 candidate basenames. A match passes only when
`lstat` shows a directory that is not a symlink and is not the candidate or
another candidate named by the same sentinel: a pattern that matches one of
those basenames is malformed, because deleting the candidate would destroy
the proof that admitted it. A missing match, a matching file, a matching symlink, a name that
only contains the suffix, a non-canonical path, a path outside the declared
roots, or a path that does not reach the worktree marker inside those roots
is a failed sentinel. A permission error, a listing or walk over budget, or a
deadline is indeterminate. The predicate is valid only on `staged_worktrees`
discovery. It does not replace `git_ignored`, `git_tracked_empty`, age,
active-claim, credential-marker, or open-handle gates. Apply rechecks it on
the frozen candidate path before deletion. Pass evidence names the candidate,
its parent, and the project directories that proved it; the deletion
target is the candidate itself. One sentinel carries either
`parent_files_by_candidate` or `parent_dirs_by_candidate`, never both: a
prescription that needs a manifest file and a project bundle in the same parent
names two sentinels and requires both, under the same conjunction as every
other gate. A prescription that does not name `parent_has_dir` encodes, digests,
and evaluates exactly as before the member existed.

*Admission record (§10.2).* The prescription it exists for: git-ignored,
untracked IDE build output (for example a `build/` directory beside a
`*.xcodeproj` bundle) inside staged worktrees, whose parent holds no
regular-file manifest, so no `parent_has_file` rule can name it. Candidate
kind: a staged-worktree artifact directory. Indeterminate: a permission or read error on
the candidate or its parent, a listing over the entry budget, a worktree walk
over budget, or a deadline. It is a narrowing gate only: it can make nothing
eligible that its class's Selection does not already name. The predicate is
platform-neutral — it reads directory entries and `lstat` kinds only, and on a
headless Linux host the same prescription evaluates identically, typically
matching nothing. *Audit placement (§10.3).* The patterns live in the
sentinel, under Gates; nothing in handler parameters decides what it admits.
A required `parent_has_dir` does not make its class a provable subtree
partition partner for another staged artifact class on the same root; that
pair is still a cross-class root overlap.

Exact pins are equality-only identifiers. Retention ranks by the configured
age source. Staged worktree walking remains a typed handler parameter because
it defines an algorithm rather than deletion safety. `eligibility` is `auto` or `review`.

One recorded violation of §10.3's audit rule survives in v2:
`sub_actions.relative_globs` names destroyable descendants of retained items
inside `handler_parameters`, where a reviewer auditing gates will not look.
It is kept in v2 because moving it changes the frozen schema and every
recorded plan digest; the next storage schema major MUST move what-may-be-
destroyed fields out of handler parameters. A `review` class is evaluated for coverage and appears in doctor and
plan counts, but it is never auto-eligible: candidates that pass every other
gate are retained with reason `eligibility_review`, and the class contributes
no plan actions **unless a person has acknowledged specific candidates**.

**The acknowledgement path.** `review` means "safe by every rule the
prescription can state, and a person still decides". Without a second half that
sentence has no way to end except editing the class to `auto`, which approves
every candidate the class will ever match rather than the ones on the table
today. The second half is a document, not a prompt: `hostctl` has no TTY path,
and a frozen plan must record what authorised it.

`storage review --class NAME` issues a `review-acknowledgement-v1` document
listing exactly the candidates held by `eligibility_review`, each with the gates
it passed, its size and age, and its filesystem identity. It is read-only and
writes no file, exactly as `plan` is. Every candidate arrives `acknowledged:
false` and `acknowledged_by` empty: issuing a sheet is not approving it. This
is §11.6's attributability applied to a document: `hostctl` MUST NOT fill in
`acknowledged_by` from the invoking account, because the account that issued
the sheet is not necessarily the decider, and a request cannot answer itself.

`storage plan --acknowledgement PATH` reads a signed document back and plans the
candidates it approves. The flag MAY repeat, one document per class. Three
bindings are checked, and each failure is its own registered code:

- **host, prescription digest, and class selector digest.** Approval was given
  under a set of rules; if the rules moved, the operator approved a different
  question and the document is void rather than partially honoured.
- **per-candidate device and inode.** A path can be reused by an entirely
  different worktree between review and plan. Approval binds to the thing, not
  the name; a changed identity drops that candidate with a warning naming it.
- **expiry**, the freshness bound: an answer nobody has revisited must not
  keep authorising removals on a host whose state has moved on. The bound is
  24 hours from issue in the current binary; it is a freshness parameter, not a
  property of human review, and may become prescribable without changing the
  rule.

An acknowledgement is **not** a gate override. The class's gates are evaluated
at plan time and re-checked per target at apply time exactly as for an `auto`
class; an approved candidate that has since gone dirty, unsynced, or claimed is
not planned, and the operator is warned which and why. The document supplies
only the fact the host cannot derive: a person said yes to these.

**Registered worktrees.** The acknowledgement path plans an approved candidate
of a destroy-scoped `worktree_reclaim` class, and that plan carries the
administrative removal that deregisters the worktree. `storage apply`
authorises that removal for exactly the candidates an acknowledgement in the
plan names, and only while all of these hold in the live prescription at apply
time:

- the class is still destroy-scoped `worktree_reclaim` with eligibility
  `review`;
- the class names an `active_claim` document, as `storage auto` requires of a
  whole-worktree class, so the per-target claim re-check has something to read;
- the acknowledgement was issued no more than 24 hours before apply. Plan-time
  expiry alone would let a plan written at hour 23 be applied later;
- the plan's action on the candidate root targets the device and inode that
  were approved. The sheet's identity check runs before the plan expands a
  candidate, so a directory swapped at the same path in between would
  otherwise be planned under an approval given to another. The plan records
  each approved identity, `storage plan` refuses to write a plan whose root
  action targets a different one, and apply compares them again here.

When an acknowledgement in the plan authorises nothing for a candidate, the
refusal gives that reason rather than reporting the acknowledgement as absent.

Another candidate of the same class, the same path under another class, and a
recovery action are not authorised by an acknowledgement. Without one, `storage
apply` authorises an administrative removal only for a class that declares
`judgment`, and otherwise refuses the plan with
`plan_worktree_destroy_unsupported`, naming what is missing. `storage apply
--dry-run` validates with the same inputs and refuses the same way. `storage
auto` takes no acknowledgement; it authorises these actions for a class whose
eligibility is `auto`. A class that sets `destroy.ephemeral_ttl_reclaim` is
outside this
limit: its plan carries no administrative action, so this refusal does not
apply to it.

The approval is recorded in the frozen plan artifact — class, who acknowledged,
the document's digest, the admitted candidate roots and the identity each was
approved as — and is therefore inside the plan digest. It cannot be attached to
a plan afterwards, and cannot be stripped from one without invalidating it.

What that record is, and is not: apply reads the approval from the plan, bound
by the plan's digest, and does not re-read the signed document.
`acknowledged_by` is a statement, not an authenticated identity. The
acknowledgement path keeps "every rule passed" apart from "a person said yes"
for an operator, or an agent, that follows the procedure. It is not a control
against a process that already holds the account's authority and chooses to
write the approval itself; such a process could as easily change the
prescription. The member is omitted entirely
when no review class contributed, so plans built before the mechanism digest
identically.

`auto` takes no review sheet. That is not because the decider is a person; it
is because a sheet binds candidate identity but not the state a decider saw, so
a candidate's contents can change under an unchanged signature, and only a
person re-running `plan` closes that gap. Absence of a human is never approval.
Unattended action on a decider's answer — a person's or a model's — goes through
§11.6: an answer that is attributable, bound to the exact state judged, fresh,
and re-derived before acting. A review answer carried by an authority and bound
per candidate to its state digest would satisfy that rule for review classes;
the current binary implements §11.6 only for retained recoveries.

Capabilities: `free_space`, `growth_rate`, `class_plan`, `class_apply`,
`worktree_reclaim`, `clone_backed_copy`.

Adapter constraints that MUST be reported rather than assumed:

- `shared_free_pool` — on APFS, sibling volumes share one container, so free
  space is a container property and a per-volume reading is not independent.
- `clonefile` — whether copy-on-write clones are available. On macOS `cp -c`
  silently performs a full copy across volumes rather than failing, so an adapter
  claiming this MUST verify same-device before relying on it.
- `open_handle_probe` — how in-use is detected, and whether it fails open or
  closed. `lsof +D` is directory-only and emits a usage error on a regular file;
  an adapter that reads that as "in use" will silently do nothing.

Apply-time content gates are one implementation on both platforms. The
tracked-content, ignored-content, credential, generated-fixture, Git
object-garbage and linked-worktree gates are Git and filesystem logic with no
platform dependency; only the open-handle probe is platform-specific (`lsof`
plus native process metadata on Darwin, a `/proc` scan on Linux). An adapter
reuses the shared gates by supplying its open-handle probe, never by
re-implementing a gate. `class_apply` and `worktree_reclaim` are therefore
`supported` on Linux exactly when the system Git the gates execute is a usable
executable and a complete `/proc` scan succeeds; either failing makes both
`unavailable` with the reason as a probe constraint. `class_plan` stays
`degraded` on both platforms because open handles are checked only at apply.

The in-use gate includes process working directories and explicit build paths
in supported argv options and Cargo target variables. A reference claims its
exact path and the candidate trees enclosing that path. A working directory
above a candidate does not claim the candidate. The kernel reports a process's
paths with symbolic links resolved, while a candidate found below a linked
directory keeps that directory's spelling, so each reference is compared with
the candidate both as planned and with the links in its parent directories
resolved; a candidate whose parent cannot be resolved is refused. The
candidate's own final component is not followed, because removing a link
leaves its destination in place. Linux reads procfs and retains
its root and file-descriptor checks, and also refuses a target any process has
mapped into memory (`/proc/<pid>/maps`, including unlinked mappings), which is
how a running binary or a loaded native module stays in use after its
descriptor closes. An exited process awaiting its parent's wait whose only
task is its leader holds nothing and is skipped; a zombie leader with live
threads, or a process whose state cannot be read, refuses, with one exception.
The kernel does not permit an unprivileged caller to read another user's
process, nor its own when that process is non-dumpable or holds a capability
the caller lacks. Every account on a systemd host has two of the latter,
`systemd --user` and `(sd-pam)`; agents for SSH and GPG keys, keyrings and
sandboxed browser processes are others. A process the kernel denies an
unprivileged caller is outside the check: the scan does not inspect it, counts
it, and says so in the open-handle verdict and in the capability's
`unreadable_scope`. It still refuses when that process is a known build tool,
because the directory it writes to is named in arguments the caller cannot
read. A privileged caller is permitted to read every process, so for it any
unreadable process refuses. A process of that kind holding a file or working
directory inside a candidate is therefore not seen by an unprivileged caller.
A process that is exiting has released its memory map, and procfs then denies
its descriptors; a process that denied a read is skipped once it has
verifiably exited, under the same rule as any other vanished process, whoever
the caller is. A kernel thread has no user memory, so it has no arguments or
environment: for a process the kernel's own task flag in `/proc/<pid>/stat`
identifies as one, an empty argument list is a complete answer. Its working
directory, root, descriptors and mappings are still checked. Any other live
process with an empty argument list refuses. A `/proc` mounted
with `hidepid` hides processes the caller cannot ptrace, and whether a
capability lifts that for every process cannot be proved from procfs; such a
view is incomplete whoever the caller is, so every scan refuses and
`class_apply` and `worktree_reclaim` are `unavailable`. Linux compares paths as resolved in hostctl's own mount
namespace; a process in another mount namespace that reaches the target only
through a bind mount is not translated, and the capability constraint says so. Darwin checks processes with the caller's
effective user (all users for a privileged caller) alongside the existing
`lsof` gate. Unreadable in-scope metadata refuses the target. A known build
tool under a different effective user or a Cargo tool with a redacted launch
environment makes the verdict indeterminate.
The probe never scans the candidate tree for build targets.

A process table changes while it is read. A process whose metadata could not
be read is skipped only when a fresh lookup taken after the failed read proves
it can no longer hold the target: no process has that PID, the process is
exiting or a zombie, the PID now belongs to a process with a different start
time, or the process now runs as a different effective user (which the rule for
other users above then governs). A process that still exists as the same
lifetime and user is re-read for a bounded window, because the kernel briefly
refuses argument reads across `exec`; a failure that persists refuses the
target. Processes started after the snapshot are outside it, as they are for
`lsof`. A verified claim is reported in preference to another process's
unreadable metadata; both refuse.

The adapter's apply capability verifies the mechanism, not the host's current
processes: the process table must list the calling process and its own
metadata must be readable. Another process's state at that instant is not a
capability; the per-target gate refuses for it. When a required capability's
live probe timed out or was partial, apply refuses with
`plan_capability_unsatisfactory` naming the incomplete probe; if the live
capability digest also differs from the plan, apply still reports
`plan_capability_mismatch` alongside it (noting the incomplete probe) so an
incomplete probe cannot mask a real capability change.

Storage history records pre-cleanup capacity and any class sizes already
measured during a locked automatic evaluation. A frozen-plan apply records
capacity because it does not evaluate whole classes. State is atomically
replaced in the owner-only runtime directory. It keeps one observation per UTC
hour for the last 48 hours, then one per UTC day through 120 days. Where a
bucket has multiple observations, broader class coverage takes precedence.

`storage status` and `storage doctor` read this history without updating it.
They report observed class bytes and compare complete observations with matching
selectors over a 12–48 hour window nearest one day. Advisory anomalies flag at
least 5 GiB/day of class growth, at least 2 GiB/day with a doubling from a
positive baseline, or at least
20 GiB/day of lost free space. A time-to-full estimate requires at least a day
of comparable capacity and two declining intervals of at least six hours each.
The estimate assumes the measured net burn continues. Missing or stale history,
partial class observations and unreadable state remain distinguishable in the
result and cannot authorise action.

The storage instance of §1's first invariant: a handler removes only content
that is shown to be non-unique — recoverable elsewhere, a verified copy, or
generated — or that a reviewed prescription declares disposable because it is
never unique, or that an authorised decision (§11.6) covers after preservation.
Unknown content retains its target. A handler never overrides a native
authority's own safety check, and re-verifies open handles immediately before
deletion. Every opt-in below that narrows a veto (`ignored_copies_of`,
`ignored_disposal`, `generated_fixture_proofs`, judgment, recovery review) is a
proof of non-uniqueness or a decider's answer, never an exemption from this
rule. In the current vocabulary that means, without exception: never remove
tracked files outside native worktree removal, never force-remove a registered
worktree, never tolerate credential markers within the declared ignored-content
probe scope unless a prescribed proof above applies, and re-verify open handles
immediately before deletion. In v1,
ignored content blocks deletion unless every ignored path matches a closed,
adapter-versioned allowlist of known generated artifacts and no credential
marker or secret-pattern probe matches. The allowlist is executable behavior,
not per-host desired state. An unavailable, partial, timed-out, or
permission-denied Git, credential, or open-handle probe rejects the target.

Credential detection inside an allowlisted tree is **by name, not by content**.
The generated-directory probe inspects the root, its entries, and the entries of
its direct child directories (maximum depth two). It MUST NOT recursively
inspect dependency or generated stores merely to hunt credential names. Deeper
contents of virtualenvs, installed packages, checkouts and compiler output are
outside this probe's assurance. This explicitly broadens the destroyable set:
a credential-shaped name deep inside generated output is no longer a veto.
Root and direct-child `.env`, `.npmrc`, private-key and credential-document
basenames still block, except a packaged `.env` / `.env.*` under
`node_modules/<pkg>/` (npm packages such as `dotenv-cli` ship one). A secret at
the `node_modules` store root still vetoes. `.venv` store-root and direct-child
`.env` files still block. Service-account markers are exact basenames, never a
component prefix that also matches SDK directories named `service_accounts`.
Dotenv variants and the existing non-dependency certificate suffix policy remain.

Built application and resource bundle contents beneath `.build`, `build` or
`DerivedData` are rebuildable output; packaged `.env` and `.npmrc` do not veto
removing the generated artifact. This exemption does not apply to source bundles
outside those build roots or to secret markers in ancestor directories.

Git may report compact ignored directories. The adapter MUST establish the
allowlist through non-generated parents, pruning at generated boundaries and
applying the shallow probe there. Non-generated ignored files still refuse;
source-tree credential markers remain protected. Any timeout, unreadable required
directory, ambiguous result or entry-budget overflow in the required probe scope
MUST refuse. Intentional depth pruning is declared assurance, not a claim to have
inspected deeper entries. No content scan may veto an allowlisted artifact.
A generated-artifact class MAY prescribe `generated_fixture_proofs`, a list of
at most 32 reviewed public fixture identities. Each identity is one exact clean
candidate-relative path below a package directory and a `sha256:` digest. No
globs, store-root files, dot segments or whole-worktree class may use this
exception. A proof waives only the named regular file, at most 64 KiB, after a
bounded content-identity read with no symlink components and unchanged descriptor
identity, size, mode and mtime. Reviewed public upstream bytes are the reference;
this is not a rule that declares arbitrary credential content disposable.
Modified fixtures, unreadable files, special files and all additional credential
markers retain their ordinary veto. No content or observed digest enters output.

Planning uses the same credential-only gate as the final native apply probe, so
known fixture mismatches are visible retention before an action is frozen. Apply
re-reads the exact bytes immediately before removal; a successful plan grants no
later waiver. An adapter without this assurance withholds proof-bearing
candidates explicitly, while classes without proofs keep their existing gates.
Linux currently reports this proof assurance unavailable; no native parity is
claimed. This proof reads local files only and adds no registry network calls.
The Darwin capability versions this rule as `darwin-git-ignored-content@9`,
reports its depth and bundle exemption, and uses `darwin-generated-artifacts@6`.

An allowlist entry names a generated artifact by basename, by extension, or by
basename beneath one specific parent where the bare name proves nothing
(Flutter's `ephemeral` under `Flutter/`, the plugin `.symlinks` farm under
`ios/` or `macos/`). One file is admitted by structure rather than name:
Android's `local.properties` counts as generated only while every key is a
tool-written SDK location, because it is also where projects keep API keys; any
other key refuses. `key.properties`, the Android signing configuration, is a
credential marker.

Protection remains an existing on-disk authority. Adapters recognize configured
protect and disposable marker polarities, report their evidence, and refuse
protect-marked targets. This is §1's binding invariant applied to protection:
a protection must be bound to the thing it protects, not to its name. A marker
inside a directory travels with that directory, survives a rename, and cannot
go stale relative to a registry that has forgotten the path was deleted and
recreated, so `hostctl` MUST NOT relocate protection into path-keyed config.
Config may add protection (exact pins only narrow); it never replaces or
removes a marker.

This has one unresolved consequence for replacing an incumbent. An incumbent may
hold protection in a **registry** carrying provenance a bare marker lacks — a
reason, an owner, a date. Cutting over by ignoring that registry silently drops
protections a human deliberately recorded, which is the worst possible direction
for this class to fail in. Two shapes are compatible with the rule above: a
`protect` verb that writes a marker *file* and encodes reason and owner inside
it, or a migration step that materialises every incumbent registry entry as a
marker and refuses to proceed on any entry it cannot place. §14 records the
choice; until it is made, a cutover MUST enumerate incumbent protections and
refuse rather than assume there are none.

### 11.0 Scope and Selection members added after v2.0

Every member below is additive and minor under §10.5: a prescription that omits
it behaves exactly as before, selector digest included. They are grouped here
because they share a history worth recording.

None was designed in the abstract. Each was found by translating a second,
independently written implementation's policy into this vocabulary and failing —
either the prescription was refused, or a recorded comparison on a real host
disagreed with the incumbent and the disagreement traced back to something this
schema could not say. The evidence is in
`docs/finding-scratch-class-overlap.md` and in the reference host's recorded
comparison findings, which are kept with that host's other comparison evidence
in its owner's private config repository (§14.1).

| Member | Where | What it says |
|---|---|---|
| `exclude_globs` | root | do not discover entries whose basename matches |
| `exclude_markers` | root | do not discover entries bearing these marker files |
| `min_size_bytes` | class | do not select entries below this size |
| `entry_types` | class | select only these filesystem entry kinds |
| `prune_at_match` | discovery | do not descend into an entry already selected |

The five scope/selection members above are implemented. Storage schema is 2.6,
which adds the `git_object_garbage` sentinel. 2.5 added `parent_has_dir` and
2.4 added `enclosing_container_has_file`. 2.0 through 2.5 are still accepted.
A sentinel type is malformed on schema versions older than the one that added
it, and valid on every later one.

`git_object_garbage` takes no parameters. It passes only for a regular file
directly inside an `objects/pack` directory that Git itself reports as
garbage. Git leaves these behind when a repack or fetch dies partway: a temp
pack, index or reverse index that was never renamed into place. On one
recorded host they had grown to 18 GiB, ten to fifteen new files a day, in a
repository no reclaim class covered. The authority is the repository's own
object store, and hostctl does not infer garbage from names. Name globs still
narrow what a class selects, and the sentinel is the proof. The predicate:

- requires `bounded_tree` with `bounded` discovery and `entry_types` exactly
  `[file]`;
- refuses a non-canonical path, a candidate that is not a regular file, and a
  symlinked `pack`, `objects` or Git directory component;
- runs Git's read-only `count-objects -v` against that Git directory, with
  replacement objects, hooks and fsmonitor disabled and no optional locks,
  bounded to ten seconds and 4 MiB of output;
- understands only Git's four per-file garbage diagnostics, and requires every
  reported path to be absolute and inside that pack directory, and the listed
  count to equal Git's own `garbage:` total. Anything else, a failed or
  timed-out Git, or a directory Git does not recognise as a repository is
  indeterminate, so the gate did not pass.

One evaluation pass asks Git once per object store. The apply recheck asks
again, fresh, immediately before each removal. Age and the open-handle probe
still apply: a repack in progress holds its temp files open, and the age
floor is the prescription's statement of how long an abandoned temp file must
sit before it is trusted to be abandoned.

`age.critical_min_age_hours` is an optional additive age-policy member. It is
considered only for `eligibility:auto` classes that declare it, and only when
the one capacity observation taken for the current planning or automatic run
has `free_bytes` at or below `headroom.critical_free_gib`. The comparison is
inclusive: exactly the threshold is critical. This change has no warn tier.
The selected tier and effective age floor are bound into the evaluation and
plan evidence, and apply rechecks the same bound selection rather than taking
a new pressure decision per candidate. Review classes, automatic classes that
omit the member, and ordinary idle evaluation use `min_age_hours` unchanged.
The critical floor changes age eligibility only; pins, protection markers,
claims, coverage, worktree safety, candidate atomicity, immediate apply
re-verification, and cross-class ordering remain unchanged. Because pressure
and age selections are serialized inside the plan digest, newly produced
planning and automatic plans carrying this evidence intentionally have new
digest values; the additive optional fields keep existing plans readable and
do not require a storage schema bump.

`age.exclude_globs` under `recursive_excluding` is a separate member with its
own rule: a pattern that matches a **directory** excludes that directory's
entire subtree from the age measurement, not merely its own entry. Per-entry
matching alone would read as working while doing nothing, because the
timestamps that keep a tree young are on files *inside* the excluded directory,
under names the pattern was never written to match — a vendored dependency
checkout's `.git/modules/.../index` is the case that forced this, since Git
touches it on its own schedule and it is not evidence the surrounding build
tree is in use. Exclusions apply to age only. The measured size always covers
every entry, because every one of those bytes is still reclaimed.

An age read from a candidate's contents (`recursive` and `recursive_excluding`)
MUST come from every entry that is not excluded. An age taken from part of a
tree can be older than the newest change in it, which would make a tree in use
look idle. The walk therefore continues to the directory-unit measurement bound
of 5,000,000 entries, not the 100,000-entry bound that applies to a walk that
reads size alone, so every candidate the planner can size was aged completely.
A candidate above the entry bound, or one whose walk exceeds the per-candidate
evaluation deadline, is withheld as indeterminate in planning and refused at
the apply recheck, whatever its handler. No plan may carry an action whose age
came from a partial walk. A `self` age is read from the directory alone, so
there an incomplete walk leaves only the size unknown.

The first two exist so that disjointness can be *stated*. Two classes claiming
one root are a prescription defect that config validation must reject (§6), and
the incumbent resolved the ambiguity implicitly — a name matching the labelled
pattern was "understood" not to be unlabelled. `hostctl` has no cross-class
precedence to lean on, because §2 forbids it, so what was implicit has to become
explicit. Marker selection is unbounded, which is why excluding by name alone
was not enough.

The last three exist because a class's *selection* was wider than the
incumbent's in ways nothing in the schema could narrow: it matched plain files
where the incumbent matched directories, matched small entries where the
incumbent had a size floor, and kept descending into a candidate it had already
selected.

That last one deserves a note. `prune_at_match` defaults to false for
compatibility, but pruning is very likely the better behaviour: a candidate
nested inside another candidate of the same class is what makes candidate
grouping ambiguous, and it is why the candidate identity required for
candidate-atomic gating (§6) could not be recovered from path prefixes at apply
time. Changing the default is a separate decision and has not been taken.

### 11.1 The worktree candidate kind (schema v3)

Storage schema v3 adds one candidate kind and the gate vocabulary it needs.
`docs/design-worktree-class.md` carries the full rationale, the rejected
alternatives, and the accepted risks; this section is the contract.

Schema v2 already accepts the `worktree_reclaim` handler, `destroy`, and
`active_claim` ahead of the v3 major, and `vcs_synced` lands the same way: an
additive top-level class member `{"remote": NAME}`, required whenever
`destroy.scope` is `worktree` — a v2 prescription may not destroy worktrees on
`vcs_clean` alone, because clean proves only that nothing uncommitted would be
lost, not that anything committed survives. In v2, untracked files always
block a destroy-scope candidate (the narrow reading of "untracked handling is
prescription-declared"); the declared `untracked` knob arrives with v3.

Two independent incumbents motivated it, and they differ in exactly the way §3
requires before an interface may be derived. One reclaims build artifacts
*inside* linked worktrees and keeps the worktree. The other reclaims *whole*
worktrees. They agree on every safety question and disagree only about what is
destroyed.

The second incumbent is also the clearest recorded instance of the failure
§10.3 exists to prevent, in its inverted form. Its entire prescription for the
class is an eligibility, a handler name, and a prose description: every safety
property is compiled, nothing about what will be destroyed is visible to a
reviewer, and it runs unattended. §10 was written mostly against a prescription
growing into a program; here the program *is* the prescription. `hostctl` MUST
NOT inherit a class in that shape. The rules below exist to make the same
behaviour auditable.

**One kind, two scopes.** There is one candidate kind, one handler
(`worktree_reclaim`), and a required top-level `destroy` member whose `scope` is
`worktree` or `artifacts`. The destructive-scope difference MUST be an auditable
prescription field and MUST NOT be a handler branch: two classes would each be
derived from a single implementation, which is the costume failure §3 forbids.
`destroy.artifact_names` is required when and only when scope is `artifacts`,
and names the destroyable descendants of a retained candidate.

**Ephemeral TTL reclaim.** A whole-worktree class can explicitly set
`destroy.ephemeral_ttl_reclaim: true` with self age, `salvage: patch`, and a
salvage root outside the reclaim roots. This policy uses the selected normal or
critical age floor and the current claims and process activity, with
`DISK_SPACE_KEEP` protecting both the worktree and descendants of a marked
ancestor. It does not consult judgment or remote completion. The plan
contains one directory action per candidate. Apply rechecks those gates
immediately before removing the exact tree. An unregistered directory can
participate if it still carries a non-submodule Git file.

A clean checkout whose HEAD is contained in a local remote-tracking ref needs
no archive. Otherwise the remover publishes a manifest, a Git patch (bounded
to 4 MiB), and up to 16 MiB and 1,024 files of regular non-generated untracked
content. It pins HEAD in the local repository when possible, records capture
omissions in the manifest, and removes the original directory without retaining
a worktree copy. A patch-only archive depends on the shared repository for
the base commit. The separate `recovery_compaction.disposable_ignored` option
allows compaction of previously retained copies to discard ignored content
while still verifying the tracked patch and untracked snapshot and preserving
the necessary commit refs.

A storage root with `optional: true`, or a root in a class with a
`coverage.allow_no_matches` exception, reports `absent_allowed` on ENOENT.
Other filesystem errors and coverage floors retain their existing effect.
Linked and staged discovery exclude submodule Git files and stop looking for
worktree roots once they have found a worktree.

**Discovery: roots scan, registry confirms.** For standard reclaim, scope remains enumerable roots
(§10.1). The version-control registry MUST NOT be the scope: a registry is
computed, unbounded, and cannot be reviewed in advance. Discovery scans the
configured roots; the registry then confirms each candidate. The two disagree in
two directions and each is a typed finding, never a merge:

- `worktree_unregistered` — the scan found a worktree-shaped directory the
  registry does not know. It MUST NOT be treated as a candidate: it can never
  satisfy `worktree_registered`.
- `worktree_outside_scope` — the registry names a worktree under no configured
  root. It is reported as the early-warning form of scope drift and is not
  acted on.

Only confirmed registered candidates contribute repositories to the subsequent
registry scope observation. An unregistered leftover remains a visible
non-candidate; its missing administration directory must not make confirmed
sibling repositories unevaluable. Errors reading a confirmed repository remain
indeterminate. Bounded evidence samples preserve failure explanations ahead of
ordinary retention or scope observations.

**Gates.** Each is a typed, conjunctive vocabulary entry under §10.2.
Composition is conjunction only; there is no `or` and no `not`.

- `worktree_registered` — the candidate is a worktree the registry claims.
  MANDATORY when `destroy.scope` is `worktree`.
- `vcs_clean` — no uncommitted or otherwise private local state. See the
  broadened definition below.
- `vcs_synced` — the candidate's head is contained in a ref the named remote
  advertises **now**. A local remote-tracking ref MUST NOT satisfy it: that is
  a cached answer to a question about the remote.
- `vcs_merged_to` — ancestry containment in a named remote branch. Optional,
  narrowing.
- `remote_change_request` — the first §10.4 external-fact predicate. Optional,
  narrowing. Its rules are in §11.2.
- `active_claim_absent` — the §10.4 active-claim predicate. MANDATORY for any
  class with `eligibility: auto`, in both scopes.

**`vcs_clean` means more than a clean working tree.** A worktree whose status
output is entirely empty may still hold state that exists nowhere else. Paused
operations — an interactive rebase stopped at a step, a paused merge,
cherry-pick, or bisect — keep their rewritten commits and their progress in the
worktree's own administrative area, which deregistration destroys. This is
verified behaviour, not a hypothesis: a worktree paused mid-rebase can present
a spotless tree while holding commits reachable from nothing else.

`vcs_clean` therefore requires all of: no tracked modifications, no operation in
progress, and no worktree-private recorded state beyond `HEAD`. Untracked
handling is prescription-declared. An adapter that cannot enumerate the version
control system's worktree-private state MUST answer indeterminate: "I cannot
list what removal would destroy" is not clean.

A `worktree_artifacts` class that requires both `git_ignored` and
`git_tracked_empty` MAY treat parent-worktree `tracked_modifications` as
non-blocking for those generated candidates. The exception is candidate-local:
required sentinels still run and MUST pass, and it MUST NOT apply to
whole-worktree destroy, private operations, indeterminate VCS probes, or any
`vcs_clean` reason other than `tracked_modifications`. Apply-time credential,
open-handle, tracked-content, and private-operation probes are unchanged.

Whether a stash is worktree-private is a fact about the version control system,
not a general truth. Where stashes live in the shared repository they survive
removal and need no gate; an adapter MUST report which is the case as an
`implementation`-basis fact, and a system with worktree-local stashes MUST treat
them as blocking private state.

**Concluded is not the same property as recoverable.** `remote_change_request`
establishes that work was *concluded*. `vcs_clean` with `vcs_synced` establishes
that nothing *unrecoverable* would be destroyed. These are different properties
and a prescription chooses which it requires.

A class requiring {registered, clean, synced, unclaimed, aged} reclaims
candidates that never had a change request. A class that also declares
`remote_change_request` is strictly narrower. Both are conjunctive and both obey
§10.2; expressing the choice as a disjunction across gates is forbidden and
unnecessary. Omitting an optional gate is not a degraded configuration and MUST
NOT warn.

**Removal mechanics.** Whole-worktree removal stays inside the §6 plan model:
literal actions frozen at plan time. An adapter MAY use the version control
system's fixed-argument, non-force worktree-removal primitive for the literal
candidate root when that is the only operation that couples directory removal
with registry reconciliation. It MUST NOT invoke a shell, accept command text
from a prescription, add a force option, or substitute a different path. The
candidate-atomic apply probe MUST first reproduce and exceed the primitive's
safety checks. A locked or ambiguously registered worktree is `skipped_gate`.

A nonjudged candidate's expansion is the tree in post-order, deepest first, ending with
the worktree directory, and **then** deregistration of the administrative
directory, also as literal post-order actions. The ordering is normative.

Those deregistration actions are the **one designed exception** to §6's rule
that every action lies inside its candidate root: the administrative directory
lives inside the repository, not under the worktree. The plan MUST mark them —
`scope: "administrative"` on the action — rather than leaving apply to infer
which of two containment rules applies from the paths. A plan containing no
such action omits the member entirely.

An adapter may authorise them only when it exposes the `worktree_reclaim`
capability and the current prescription names the action's class as
`handler: worktree_reclaim` with `destroy.scope: worktree`. Otherwise apply MUST
refuse under `plan_worktree_destroy_unsupported`. File-based apply authorises
this scope for a judged class, and for the candidates a current review
acknowledgement in the plan admits (§11, "The acknowledgement path",
"Registered worktrees"); the locked in-process `auto` invocation authorises it for a class
whose eligibility is `auto`.

The worktree gate set is a different conjunction from tree reclaim:
open handles over the tree *and* the administrative directory, the
{registered, clean, synced} set re-checked at the candidate root immediately
before acting, any declared `active_claim_absent` authority re-asked at that
same boundary, and the ignored-allowlist and credential probes retained
unchanged unless the explicit ignored-salvage policy below preserves unknown
ignored drafts. Remote containment proves only committed history. Only known
generated artifacts, verified primary copies, or verified opt-in ignored salvage
may pass that gate. An ignored `.env` inside a fully synced worktree is exactly
the content that exists nowhere else. A paused operation, a live CWD, a new
execution claim, an unavailable claims authority, or a remote-containment
failure is `skipped_gate`. The ordinary tree-reclaim tracked-content rule is
not relaxed; whole-worktree removal uses this different, stricter conjunction.

Before planning spends candidate byte or action quotas, an otherwise admissible
registered whole worktree MUST pass a fresh, bounded native ignored-content
probe under the same allowlist, credential veto, and prescribed primary-copy
rule used at final removal. A refused or unavailable probe remains visible as
withheld and consumes no planning quota; it MUST NOT disappear from the matched
set. The probe runs only after the candidate's logical safety, pin, and age
gates permit admission, with at most two minutes per candidate under the class
evaluation deadline. Positive ignored-content admission MUST NOT be cached
across invocations using the judgment state digest, which does not bind ignored
bytes or primary-copy contents. A late removal refusal is instead a conservative
operational veto under the removal-refusal ledger contract below: ignored-content
and credential refusals stay sticky until the bound candidate state changes. Final apply MUST repeat the complete native
safety conjunction immediately before removal. A confirmed unregistered
leftover retains its separate native leftover safety path.
This native Git/filesystem admission reader is portable across storage adapters;
read assurance alone MUST NOT advertise whole-worktree mutation support. An
adapter without the complete final removal conjunction remains unavailable for
worktree reclaim even when its admission read succeeds.

That reason — content that exists nowhere else — is also the credential veto's
boundary. A whole-worktree class MAY declare `destroy.ignored_copies_of:
primary_worktree`. Apply then waives an ignored-content or credential verdict
for one entry only when the entry demonstrably holds nothing unique: a regular
file of at most 256 MiB whose SHA-256 equals the regular file at the same relative
path in the primary checkout of the same shared repository, or a
symlink whose stable target resolves outside both candidate and administrative
directory (removal unlinks the link,
never its target). Directories are never waived. The primary checkout is the
directory whose `.git` directory is the shared repository, whether or not its
config sets `core.bare`: the reference only has to be durable and outside the
candidate. A `name.git` bare repository, a separated git dir, or any
unconfirmed round trip waives nothing, so every entry keeps its ordinary
verdict. Opting in never refuses a candidate that needs no waiver.
Regular-file comparisons MUST stream under the worktree gate's context deadline
through descriptor-rooted paths with no symlink components. Both files MUST be
rechecked after both hashes for descriptor and path identity, size, mode, mtime
and ctime, under the change-time trust rule below; rooted parent and root path identities MUST remain unchanged. A
primary reference that aliases the candidate through a symlink proves no copy
and MUST retain the ordinary veto. The comparison runs at the same apply
boundary as every other worktree gate. Omission keeps every veto unchanged. The
darwin adapter reports this as `darwin-ignored-copies-of-primary@2`, and its
credential-marker set also names dotted `.<profile>.env` spellings (`.dev.env`), which
a judged reclaim would otherwise have treated as unknown drafts
(`darwin-git-ignored-content@8`).

A whole-worktree patch-salvage class MAY opt into `destroy.salvage_ignored:
true`. For a candidate already admitted by judgment or host-verified delivery,
non-generated ignored regular files are preserved in the same verified private
salvage bundle under `ignored/`, with path, size and SHA-256 entries in the
manifest's optional `ignored` array. Generated allowlisted stores retain their
existing probes and deletion behavior; they are not archived. Credential markers
MUST NOT enter salvage: absent explicit ephemeral disposal below, only regular files byte-identical to
verified primary-worktree copies may pass the prescribed primary-copy rule.
Absent explicit ephemeral disposal, symlinks, special files, multiply linked files (`st_nlink > 1`), and files
whose allocated bytes are smaller than their logical size keep the candidate.
Native allocation and link-count metadata MUST be available and stable across
the descriptor-rooted read; unknown metadata fails closed.

A whole-worktree reclaim class MAY declare
`destroy.ignored_disposal: credentials_and_symlinks`. This is default-off and
valid only when **every** class root explicitly declares `lifecycle: ephemeral`.
Root lifecycle is reviewed operator intent, not inferred from a directory name;
its optional values are `ephemeral` and `durable`. Omission authorizes no disposal.
The option makes ignored credential-marker regular files and ignored symlinks
disposable, independently of `salvage_ignored`. The regular-file-only archive
format does not represent links: opted-in ignored symlinks are discarded, never
followed or archived. FIFOs, sockets and devices remain refused in inspected
ignored scopes, including credential-named entries. Credential directories are
traversed, never waived wholesale. Existing generated-store scope bounds remain
in effect. Disposable leaves require confined parent/root and leaf identity,
mode, size, mtime and ctime checks; inspection opens no credential payload.
Disposal runs before primary-copy comparisons or salvage reads. Other ignored
drafts still require their existing preservation or generated-content proof.

This option MUST NOT relax tracked content, non-ignored untracked content,
dirty state, unique commits, claims, age, open-handle or judgment gates. If unique
work requires whole-tree recovery, the disposable leaves are discarded in place
first, after every other gate has passed and immediately before the transfer:
the complete ignored-content admission runs again and any refusal unlinks
nothing; each admitted leaf is re-opened through pinned parents and unlinked
only while its identity and kind are unchanged; and a second admission must
find no disposable leaf left. Any failure keeps the tree at its original path.
A remover that cannot discard keeps the tree in place rather than transfer
ignored credentials. No disposable credential content may be written into a
salvage bundle or a retained recovery. Successful removals
report optional `discarded_ignored_credentials` and `discarded_ignored_symlinks`
counts in actions, summary and loop receipt. Counts describe inspected leaves
within existing required probe scopes; symlinks (including credential-named
links) count only as symlinks. Repeated gates replace counts, never accumulate
them. Refused candidates report no discarded entries; a recovery-retained
candidate reports the leaves discarded before its transfer.
No payload or symlink target enters these count fields. The shared native
Darwin/Linux admission probe implements the same policy without a graphical
session.

`destroy.salvage_ignored_max_bytes` bounds aggregate allocated bytes of ignored
payloads per candidate (`st_blocks` in 512-byte units), independently of the existing patch-plus-untracked bound. Omission
means 268435456 bytes (256 MiB); an explicit value MUST be an integer from 1 to
1073741824 and requires `salvage_ignored: true`. The opt-in requires whole-worktree
patch salvage and its existing private root. Admission is read-only and checks
the same selection, cap, credential rules and stable descriptor-rooted reads.
Exceeding the bound or any read, archive, sync or read-back failure keeps the tree.
After publication, final gates MUST repeat ignored selection against the verified
archived path-and-digest set. New or changed scratch keeps the tree, including
writes after artifact archival; no archive, fsync or remote IO follows the final
local ignored-content, credential and activity gate. Immediately before every
delivered removal, including status-clean trees with no untracked artifacts,
apply MUST re-read every published `ignored/` file and match its size and SHA-256
to the capture. Publication root and bundle identities MUST match before and
after these local, read-only checks. Any missing, replaced or changed archive
keeps the tree. This does not exclude
ordinary writers after that gate; native non-force removal retains its existing
race and uncertainty semantics.

Doctor class reports and automatic receipt plan class counts expose optional
`admission_rejections` objects mapping rejection codes to candidate counts.
Counts are collected before planning quotas, independently of bounded evidence
samples, so a reclaim verdict withheld by native admission remains visible.

A judged whole-worktree class MAY declare `destroy.salvage: patch` with an
absolute `destroy.salvage_root` that lies outside every root the class reclaims.
Salvage preserves content before reclaiming the active path of a judged tree,
including a status-clean tree. The worktree's unique local content is written into a new bundle
under the salvage root:
- the tracked diff against HEAD excluding deletions (`git diff --no-renames --diff-filter=d --binary HEAD`, staged and unstaged, at most 4 MiB);
- deleted paths in the manifest's optional `deleted` array, read separately with
  NUL-delimited Git output (non-UTF-8 paths refuse rather than losing bytes in JSON) and restored as deletions before applying the patch;
  original deleted content remains recoverable from HEAD;
- every untracked, non-ignored regular file (patch plus non-ignored payload at most 64 MiB);
- a `hostctl-salvage/1` manifest naming the worktree, branch, HEAD, and every
  file's size and SHA-256. Deleted paths participate in final capture equality,
  and their metadata remains subject to the 4 MiB Git transcript bound.

Tracked recovery uses Git's native patch representation, including its built-in
text and line-ending normalization. It is not a bit-identical archive of every
tracked working-file representation; untracked regular files are preserved as
their exact bytes.

After judgment, claim, pin, age and applicable ignored-content admission gates,
registered patch-salvage candidates MUST pass a fresh read-only capture preflight
before selection quotas. It uses the same 4 MiB Git transcript and 64 MiB combined
patch-plus-untracked bounds as final capture, within a 30-second child deadline.
Clean status may avoid payload reads in preflight; final publication has no
status-clean bypass. Unsupported, oversized,
changed or unavailable content is visibly withheld; no source bytes enter the
report and no bundle or refusal-cache entry is written. Final capture, durable
publication and byte-identical recapture remain mandatory after this preflight.

The bundle is assembled in a private temporary directory. Untracked reads are
descriptor-rooted, reject symlink traversal, and enforce the byte bound while
reading; a changed file identity or metadata refuses salvage. Every file is read
back and matched against its written digest. Publication requires checked file
and directory synchronization and an atomic rename. The resolved salvage root
must remain outside the candidate, including through ancestor aliases, and its
identity is rechecked before mutation. After bundle publication, apply MUST
repeat claim, workspace, admission, live completion, registration, private-state,
open-handle/cwd and ignored-content gates under the same storage lock. It MUST
recapture HEAD as well as untracked and tracked content and compare them with
the bundle capture. A failed probe, timeout, changed HEAD or changed content
keeps the active tree and reports the published recovery path.

Change-time trust. Every descriptor-rooted read that rechecks a leaf's
identity, size, mode, mtime and ctime (salvage reads here, primary-copy
comparisons and disposable leaves above, and judgment's local binding in
§11.5) binds its first observation of that leaf only once the clock the
platform stamps file times from, read before the observation, is at least one
timestamp granule past the leaf's ctime. mtime is caller-settable, and a
kernel or filesystem that stamps from a coarse clock gives a same-size rewrite
with a restored mtime made within the same granule an identical ctime, so an
equality recheck of a younger observation proves nothing. The granule is
derived once per filesystem (from the filesystem type and, where needed, a
kernel-stamped ctime on that filesystem) and floored at the platform floor;
when a filesystem cannot be classified, it falls back to the coarsest decimal
granule the stamp's sub-second digits are consistent with, and to two seconds
for whole-second stamps. A too-young leaf is re-observed once after a bounded
wait on that clock; a leaf that is still too young, a ctime ahead of the
stamping clock, an unreadable stamping clock or a missing ctime refuses the
read as changed.
Quiescent files are bound without waiting. Times stamped by another machine's
clock (network filesystems) are trusted only as far as that clock agrees with
this host's.

A storage lock does not exclude ordinary filesystem or Git writers. Delivered,
status-clean trees MAY be deleted using plain `git worktree remove -- <path>`,
never `--force`. Delivery means authoritative HEAD ancestry in the live default
tip, exact HEAD-tree equality with that tip, or HEAD exactly matching a live
pushed branch. Ignored content does not dirty status and is removed with the tree.
After final host gates, apply MUST hold the native detached `HEAD.lock`, capture
current HEAD and publish and verify a non-overwriting
`refs/hostctl/reclaimed/<tree-id>` pin in the common repository before removal.
The pin includes HEAD and its recovery citation in its identity: reuse of a
worktree path or a different proof never overwrites an older pin or its metadata. A commit arriving before lock acquisition is pinned; a detached
commit after acquisition cannot update HEAD. Pins have no automatic expiry or
pruning policy; a future retention change requires separate review.

For delivered trees containing only prescribed literal untracked artifacts,
apply MUST first durably publish and read back a verified bundle. It then moves
exact artifact inodes into a protected archive using rooted directory descriptors,
verifies their bytes, and uses the same pinned, non-force removal. Changed
artifacts refuse removal and preserve their actual inode. Any other untracked
file or tracked modification found by native Git refuses removal. Native Git's
status check and directory deletion are not a filesystem transaction; activity
and claim checks remain mandatory and no general writer exclusion is claimed.
After artifact archival and all fsync and pin IO, apply MUST repeat the local
ignored-content/credential and open-handle/cwd probes as its final step before
native removal. No archive or network IO may follow those probes. Their failure
or timeout keeps the active tree and the protected archive. The remover keeps
its native HEAD lock file but closes its descriptor before these probes, so it
does not classify its own lock as an open handle. Reports deduct retained
archive bytes from measured reclaimed content.

Unique commits, tracked modifications and unknown untracked content MUST NOT
be deleted. When patch recovery is configured, native `git worktree move` may
relocate the complete tree to the verified bundle's `worktree/` child, retaining
registration and detached HEAD. Late files, index state, commits and writes
through existing descriptors survive there. Native move failure or timeout is
reported as uncertain mutation with the recovery path. Cross-filesystem moves
are refused; no copy-and-delete fallback is permitted. Relocation reports zero
disk bytes reclaimed. Without a recovery destination these trees stay in place.
Recovery trees MUST remain registered and MUST NOT be automatically deleted
except as an authorised decision under §11.6 allows.
Each published bundle contains `.hostctl-retained-worktree`. A marked bundle
with a `worktree/` child is a retained recovery; one without is a patch bundle.
Every storage removal refuses, under a bounded probe, a target within a marked
bundle or containing a marker. A target that is itself a marked bundle is
refused too, with one exception: bundle expiry. A `bounded_tree` action on
exactly its candidate, a direct child of one of its class's roots, whose class
declares only positive age floors, may remove a patch bundle whose marker is a
regular file with the exact salvage content and which has no `worktree/` entry
of any kind. A `worktree/` that exists in any form, an unreadable bundle or
marker, a nested marker, or an exhausted probe budget keeps the bundle. Removing
an authorised recovery keeps the marker, so its bundle becomes a patch bundle
under the same expiry. Restoring recovery trees uses native worktree move.

Untracked status MUST enumerate individual files (`--untracked-files=all`). A
literal directory pattern ending in `/` matches descendants of that directory,
never a same-named file; a file pattern never matches a collapsed directory.
Config admits literal relative artifact paths and the narrow `*.marker` glob,
not general source-matching globs. Every unbundled apply-time untracked probe
fails closed. Patch bundles still refuse oversized, nonregular, hidden,
filtered or distinct staged-and-unstaged content before artifact removal or relocation.

Every authoritative ancestry probe MUST disable replace objects and grafts.
Only symbolic-ref exit 1 proves a detached HEAD; all other errors are
indeterminate. For rewritten-history delivery, the legacy `patch_equivalence`
setting now requires exact HEAD-tree equality with the live default tip tree.
History patch IDs are not evidence: reverts, whitespace changes and merge
resolutions can falsify them. The conservative equality proof may retain
otherwise delivered work when the default tip has additional edits.
`github_pulls` instead proves permanent committed-work preservation through a
merged GitHub PR whose recorded head equals local HEAD exactly and whose live
`refs/pull/<number>/head` advertisement still equals that HEAD. This independent
proof requires neither merge ancestry nor default-tip tree equality: later
mainline changes and reverts do not erase the PR head or the local recovery pin.
Closed-unmerged and differing-head PRs never satisfy it. Metadata or network
failure keeps the tree. The pin reflog MUST record and verify the repository,
PR number and initial proven HEAD before removal. Reused pins must have the
same verified citation; a different citation publishes a separate pin.
Any tip-tree probe failure stops proof collection without falling through to
GitHub. Apply repeats live completion after salvage IO; local state digests
never substitute for current remote evidence.

Patch salvage does not preserve a distinct index and working-file version of
the same tracked path. Judged removal MUST refuse such staged-and-unstaged
content, including when the working file equals HEAD and the combined patch is
empty. Assume-unchanged and skip-worktree index flags also refuse removal;
neither status nor an empty diff proves the absence of hidden edits. Tracked
filter attributes refuse patch-based removal because clean conversion can hide
unique filesystem bytes. These checks precede the status-clean fast path and
run again at the final remover. Patch collection disables external diff,
text conversion, filesystem-monitor helpers, replacements and grafts; Git
diagnostics are separate from patch and metadata bytes. The
`hostctl-salvage/1` protocol and its restore behavior are unchanged.

The live registration probe MUST return the exact administrative root. Apply
MUST require the terminal planned administrative root, or a judged root action's
`expected_administrative_root`, to equal it and every
administrative action to remain beneath it; a digest-valid action elsewhere is
still refused. The tree-root removal precedes every administrative action, and
the administrative expansion ends at that exact root.

A judged whole-worktree candidate MUST be one tree-root directory action,
carrying `expected_administrative_root`; native Git owns registration changes,
so redundant administrative actions MUST NOT consume its item budget. The root
action conservatively charges both tree and administrative expansion bytes.
The administrative-root binding is valid only on a whole-worktree root action,
and the worktree reclaim capability and native final registration, private-state,
handle and preservation checks remain mandatory. Legacy administrative plans
retain their existing validation.
Legacy nonjudged plans retain their directory-unit and administrative expansion
shape for compatibility, but apply MUST never unlink existing administrative
entries separately, including after a refused tree-root action. Native Git
owns the registration. Without a configured reviewed recovery destination the
registered tree remains untouched. An unregistered leftover has no confirmed
private state or HEAD and MUST also be kept rather than recursively removed.

Gating is candidate-atomic (§6): the verdict is computed once per candidate and
MUST NOT be invalidated by the same run's own removals. A sibling that is
ineligible, or that could not itself be evaluated, MUST NOT veto candidates
that already passed. Class-level `indeterminate` means the class could not be
evaluated at all — an unreadable root, incomplete root discovery — not that one
nested path failed a sentinel.

**Coverage and the silent-failure shape.** Beyond §7's floors, doctor MUST make
two assertions for this kind.

*Structural reconciliation*, which is not a configurable knob: every worktree
that an encountered repository's registry places under a configured root MUST
also have been found by the scan. A registry entry the scan missed is
direction-2 drift and fails doctor — this is what catches a change in how
worktrees are materialised on disk, which absolute counts would not. A registry
that cannot be enumerated makes the assertion indeterminate, which fails closed.

*Indeterminate saturation*, the finding `gate_indeterminate_saturation`: doctor
MUST report, per gate, how many matched candidates were retained with that gate
indeterminate. A class in which every matched candidate is retained *solely* by
indeterminate external gates fails doctor. Without it, an unreachable authority
produces a class that satisfies every floor, reports zero eligible, exits green,
and does nothing — the motivating incident wearing this class's clothes.

The finding is computed over the gates the class **declares**. An optional gate
the prescription omits has no outcomes and contributes to neither side of the
ratio. A *definite* gate answer — young, dirty, unmerged, claimed, or a
change-request authority that answered and knows nothing — is the class working
and never contributes to saturation.

**Eligibility on cutover.** A `worktree` scope class MUST remain
`eligibility: review` until a recorded comparison bundle exists on the host and
the bundle records matched and eligible path populations separately. Matched
paths establish discovery coverage; exact target parity compares only the
incumbent's eligible paths with hostctl's eligible paths. Every eligible target
`hostctl` would reclaim that its incumbent would not is
individually attributed, in a recorded decision document, to a stated
prescription rule. A prescription that omits `remote_change_request` is expected
to be *broader* than an incumbent that requires it. Broader is the more
dangerous direction, and §7's rule that unexplained disagreement blocks
acceptance is not waived by the disagreement being intended.

### 11.2 `remote_change_request`: the first external-fact predicate

The first concrete instance of §10.4, and the rules there apply in full.

Capability `change_request_probe`, carrying §4 assurance: which service was
asked, at which endpoint, on what authentication basis, and probe freshness.
The name is deliberately generic — "pull request" is one service's vocabulary
for a concept every code-hosting service has.

The prescription names the remote authority explicitly: a `service` drawn from
a closed enum the binary ships probes for, a literal `endpoint`, an
`identify_by` mode, and `satisfied_states`, the closed set of states that pass.
Adding a service or an `identify_by` value is a minor schema change.

Verdicts:

- Exactly one change request found, in a satisfied state: **passed**.
- **No change request found: not passed** — and this is a definite failure, not
  indeterminate. The service answered; its answer was that it knows nothing,
  which is no evidence anyone concluded the work. The distinction matters
  because §11.1's saturation finding counts only indeterminacy.
- Multiple found: passed only if every one is in a satisfied state. Any other
  mixture is ambiguous and therefore indeterminate.
- Unreachable, unauthenticated, rate-limited, timed out, unparseable:
  indeterminate.
- Detached head, or no upstream from which to identify a change request: not
  passed.
- Only a fresh answer satisfies the gate (§10.4). This predicate declares no
  cross-invocation freshness window, so a previous run's journal, a previous
  plan, or a local mirror of service state is never fresh for it.

The command evaluating this gate MUST declare the network read in its contract.
The command contract has no such declaration today; §14 records it.

**Authentication is an honest gap.** The probe generally needs a service
credential. Until the secrets class (§13) exists, exactly two bases are
admissible: an anonymous read where the service permits it, or a credential
owned and supplied by native tooling outside `hostctl`, which is the posture §9
already takes for version-control authentication. The capability reports which
basis is in effect. Where neither is available the capability is `degraded` or
`unavailable`, the gate is permanently indeterminate, and §11.1's saturation
finding makes that loud rather than quiet. A prescription that cannot fund this
gate SHOULD declare `vcs_merged_to` instead; declaring both is permitted, since
conjunction only narrows.

A probe MUST NOT fall back to anonymous access when a configured credential is
unavailable. Anonymous rate limits would then produce saturation whose cause is
invisible. Anonymous is a declared configuration, never a fallback.

### 11.3 `active_claim_absent` and the claims-v1 protocol

The §10.4 active-claim predicate, and the reason `auto` is reachable for this
kind at all. Age asks what happened to a candidate; this gate asks whether
anything still depends on it.

Capability `active_claim_probe`, with assurance constraints for the authority
asked, the protocol version, the document's freshness against its declared TTL
(basis `probe`), and whether the authority declares it speaks for the
candidate's location.

**The integration surface is a published document, not an executable.** The
prescription names the authority as data: an id and a literal path to a claims
document the authority maintains. `hostctl` ships the schema and the reader,
and that is the entire surface. It MUST NOT name, discover, or invoke a tool.

`claims-v1` is a JSON document carrying `protocol` (the literal `claims-v1`),
`authority_id`, `generated_at` (UTC RFC 3339), `ttl_seconds`, `coverage_roots`
— the absolute paths the authority claims to speak for — and `claims`, a list
of `{path, holder, state}` for every location it currently considers held by
non-terminal work. Every path is absolute, every claim names a holder, and both
lists are present even when empty: an omitted list cannot be told from an empty
one, and "the authority speaks for nothing" must be said rather than inferred.
The authority MUST write it atomically and MUST rewrite it synchronously when
work starts or stops; a TTL refresh tick is a backstop, not the primary
mechanism, so that the race window is one document write rather than one
polling interval.

`ttl_seconds` MUST be positive and MUST NOT exceed 3600. This is the freshness
invariant given a number. The upper bound exists because the TTL is a backstop: a document declaring a day of validity has made
the backstop the mechanism, and an authority that died an hour ago is then
indistinguishable from one answering now. A document declaring more is
malformed.

Planning MUST read the document **once per class evaluation**, not once per
candidate, so one plan is derived from one frozen answer set. Freshness MUST
use the time of that read, including time spent waiting for earlier classes or
discovering candidates; the run's frozen policy-age timestamp is not a clock for
external evidence. Mutating apply is stricter: it MUST re-read the document immediately before the first destructive
action for each candidate, because ownership can start after planning or after
an earlier candidate in the same apply was checked. The resulting verdict is
candidate-atomic and may be reused only for that candidate's contiguous action
expansion.

Verdicts, fail-closed:

- Document missing, unreadable, malformed, or older than `generated_at +
  ttl_seconds`: **indeterminate**. The authority is not answering, and that is
  the moment a cleanup tool is most likely to delete live work. This case is
  precisely what a claim-*marker-file* design cannot distinguish from "no
  claim", which is why the document carries freshness at all. Each of the four
  is a distinct registered code with its own remediation, because "start the
  authority", "fix the permissions", "fix the writer" and "fix the refresh
  loop" are four different instructions.
- Document `authority_id` other than the one the prescription names:
  **indeterminate**, under its own code. Accepting an answer from an unnamed
  authority would let any writer at that path authorise destruction.
- `generated_at` further in the future than 300 seconds — the same skew
  tolerance the plan artifact permits: **indeterminate**. Freshness measured
  against a clock that disagrees is not evidence.
- Candidate outside every `coverage_roots` entry: **indeterminate**. The
  authority does not speak for it.
- Candidate at or below a claimed path, or a claimed path at or below the
  candidate: **claimed**, with the holder in evidence. This is a *definite*
  answer and does not contribute to §11.1's saturation finding.
- Fresh, covered, no overlap: **passed**.

Doctor MUST make the unanswerable cases loud. A class whose authority is not
answering fails doctor under that failure's own code; a class whose authority
answered but whose every gate outcome was indeterminate fails doctor under
`gate_indeterminate_saturation`, naming the class, the gate, the authority's
coverage roots, and the per-outcome counts. Without both, a class with an
unreachable or mis-scoped authority satisfies every floor, reports zero
eligible, exits green, and does nothing.

The dependency runs one way and its whole width is one JSON schema. A host with
no such authority reports `active_claim_probe` unavailable with evidence and
carries on; the gate is then permanently indeterminate there, which correctly
blocks `auto` for any class declaring it.

**Mandatory for `auto`.** Config validation MUST reject `eligibility: auto` on
any class using the `worktree_reclaim` handler that does not declare
`active_claim_absent`, in either scope. This makes PLAN's revised M2 decision —
a cold class still needs a liveness gate — a schema rule rather than a review
convention. Attended `apply` MAY proceed without it; unattended `auto` MUST
NOT. The requirement covers `artifacts` scope because deleting a mid-review
agent's build output forces a rebuild that may be expensive or, for a stateful
build, unrecoverable, and the alive-but-quiet shape is identical.

A claims document found stale when apply checks a candidate is re-read every
five seconds for at most 150 seconds, and never past the apply deadline. Only a
fresh answer can admit the candidate, and a fresh claim still refuses it. A
document still stale at the bound refuses exactly as before, and the reason
records how long apply waited. This absorbs a late publisher tick during a
long run without relaxing the gate. When the last maintenance run refused
candidates for this reason, storage doctor reports the warning
`claims_authority_lagging`, pointing at the publisher rather than the trees.

#### 11.3.1 The built-in process observer

A host with no orchestrator that publishes claims would otherwise leave the
gate permanently indeterminate, so `auto` worktree reclaim would never act
there. `hostctl` therefore ships one authority of its own: a process observer.
This does not break the one-way rule above. The observer does not name, discover,
or invoke any tool. It reads the process table, a fact this host can observe, and
publishes the same `claims-v1` document any other authority would. The reader
treats its document exactly like any other.

**Prescription.** An optional `storage.claims_publisher` member enables it:

```json
"claims_publisher": {
  "document": "/absolute/state/dir/hostctl-claims.json",
  "coverage_roots": ["/absolute/worktree/root"],
  "refresh_minutes": 1,
  "ttl_seconds": 180,
  "linger_seconds": 600
}
```

`document` and every coverage root MUST be canonical absolute paths, and a
coverage root MUST NOT be `/`. `refresh_minutes` is 1 through 15 (default 1).
`ttl_seconds` MUST cover at least two refresh intervals and MUST NOT exceed
3600 (default: three intervals). `linger_seconds` is 0 through 86400 (default
600). The publisher always writes authority id `hostctl-processes`; the id is
not configurable, so a process observation can never be published under an
orchestrator's name. Config validation MUST refuse three cases, each of which
would leave a class permanently indeterminate:
- a class whose `active_claim.document` is the publisher's document but whose
  `authority_id` is something else (`config_claims_publisher_mismatch`);
- a class naming `hostctl-processes` at any other document (same code);
- a class root on the publisher's document that lies outside every coverage
  root (`config_claims_publisher_coverage_gap`).

**Command.** `storage publish-claims [--config PATH]` is a
`local_operational_write` that requires a ready config. It:
1. takes a lazily created publisher lock, not the storage lock;
2. reads its linger memory;
3. records `generated_at` *before* observing anything;
4. reads every process it may inspect: the working directory, the root when it
   is not `/`, and the explicit build paths the apply-time process check
   already recognises in argv and the Cargo environment, both as written and
   resolved.

It publishes one claim for each observed path at or below a coverage root, with
holder `pid-<pid>` and state `running`. The kernel reports resolved paths,
but the gate compares paths lexically, in the spelling candidates are discovered
under. So every coverage root, and every root of a class that reads this
document, is resolved, and a path observed through any of them is published in
both spellings. Discovery never follows a symlink below a root, so these
spellings are the only ones a candidate can be asked in. A root that does not
exist yet is resolved through its nearest existing directory, so work started
there after it is created is still mapped. If a root cannot be resolved, which
includes a link on its path that has no destination, publication fails rather
than leaving that location covered and unclaimed.
A path stays claimed with state `recently_observed` for `linger_seconds` after
its last process was seen; the memory for this lives in an owner-only `.observed`
sidecar file. The document and the sidecar are written atomically as owner-only
0600 files in an owner-only 0700 directory. Repeating the command with the same
observation produces the same document.

**Failing closed.** Each of the following refuses and leaves the previous
document untouched, so its TTL expires and every candidate becomes
indeterminate:
- the process listing fails, exceeds its bound, or misses its deadline;
- a privileged caller cannot read a process, or on Darwin a process owned by
  the caller cannot be read (a process verified to have exited is skipped);
- a build path cannot be resolved, or a Cargo process's environment is
  redacted;
- the linger memory is unreadable or malformed;
- another publisher holds the lock;
- a write is refused.

A process belonging to another user, which the caller is not permitted to read,
is outside the observer's view. It is counted in `observation.not_visible` and
raises the warning `claims_processes_not_visible`. On Linux this also covers the
caller's own processes that the kernel denies it: non-dumpable ones, and ones
holding a capability the caller lacks, such as `systemd --user`.

**Coordination.** The observer MUST NOT write `coordination`, and it MUST NOT
take the storage lock. It cannot attest the start/release protocol: it sees work
only after the work starts, and starting work does not take the lock. It also
must not queue behind `storage auto`, which holds the storage lock across a
whole apply; if it did, its own document would go stale and apply would refuse
every candidate. Its assurance is therefore the observation-only assurance that
§11.3 and the claims contract already define. Apply re-reads the document under
the held storage lock before each candidate, and an overlapping claim retains
that candidate. Every other gate still runs, including the open-handle and
process check at the moment of deletion.

**What it cannot see.** This MUST be stated wherever the feature is offered.
- A session paused with no local process, once `linger_seconds` has passed.
- Work driven from another machine over a network mount.
- Other users' processes when the caller is not privileged, and processes
  hidden by `hidepid` or in another PID namespace.
- A file held open without a working directory in the tree. Only the apply-time
  open-handle check sees that.
- Work that starts between the last refresh and apply's own process check. The
  start-versus-reclaim race is not closed.

An orchestrator that publishes synchronously and implements coordination remains
the stronger authority. A class names one authority, so a host that has an
orchestrator points its classes at that orchestrator.

**Scheduling and doctor.** When `claims_publisher` is present, the supervisor
derivation adds one hostctl-owned unit:
- launchd: `dev.hostctl.storage-claims`;
- systemd: `hostctl-storage-claims.service` and `hostctl-storage-claims.timer`.

The unit runs `hostctl --config PATH storage publish-claims` every
`refresh_minutes`, with a first run at load or boot and no calendar tick. It is
derived with or without a maintenance schedule, and it is installed, enabled,
disabled and removed through the ordinary §12 plan/apply flow. Its freshness is
the document's own: `storage doctor` reads the document exactly as the gate
does and reports `claims_publisher_not_fresh` (critical) when it is not
answering, and `claims_publisher_unit_not_loaded` (critical) when the unit is
absent, unloaded or drifted.

### 11.4 Why v3 is a major, and what it pays down

Adding the handler, the kind, the gates, and the capabilities would be a minor
change under §10.5. Two supersessions force the major, and both SHOULD be paid
in the same one:

1. `discovery.mode: "staged_worktrees"` is replaced by the `worktree_reclaim`
   handler. Its `artifact_names` member moves to `destroy`, and its worktree
   marker becomes adapter knowledge rather than prescription data.
2. §11 already records the `sub_actions.relative_globs` debt with the
   obligation that the next storage major MUST move what-may-be-destroyed
   fields out of handler parameters. This is that major. `sub_actions`
   destroyable-descendant globs move to `destroy.relative_globs`, unifying the
   "what dies inside a retained candidate" concept across kinds. Shipping v3
   without paying this would knowingly schedule a third major for a second
   instance of one defect.

A third addition rides the same major, recorded in
`docs/finding-scratch-class-overlap.md`: roots gain `exclude_globs`, mirroring
the existing `name_globs` syntax. Scope can currently exclude by exact name
only, which makes it impossible to state that one class claims every child of a
root *except* those another class selects by pattern. Without it, two classes
that a reviewer would call obviously disjoint are refused as overlapping, and
the only alternatives are cross-class precedence — forbidden by §2 — or leaving
the disjointness implicit, which is what made the overlap invisible on the
incumbent for as long as it existed. It is Scope rather than Gates, so §10.2 is
untouched.

`exclude_globs` is purely additive: a prescription that omits it behaves
exactly as before, so by §10.5 it is a **minor** change and MAY ship ahead of
v3 rather than waiting for it. It is described here because v3 is where it
would otherwise have been discovered, not because it is blocked on it.

Migration is the existing §10.5 machinery. Recorded plan digests are unaffected:
plans bind their own schema version.

### 11.5 Judgment admission (judgment-v1)

A whole-worktree class MAY opt into `judgment` with an `authority_id`, an
absolute `document` path, and a canonical checkout-relative Markdown `policy`
path. The policy is bytes for the external publisher, never interpreted gate
syntax. Its SHA-256 digest binds each document to the current policy. Each class
has a distinct output document. `max_items` defaults to 20 and MUST be 1–20;
`max_age_seconds` defaults to 21600 and MUST be 1–21600. `run_timeout_seconds`
defaults to 600 and MUST be 60–3600: one judge run's discovery, host evidence
collection and model publication share a single deadline, the largest
`run_timeout_seconds` among the classes it judges, and seven tenths of it is
the host evidence window. A host whose discovery alone consumes most of the
default prescribes a longer run instead of publishing almost nothing; the run
still reports `limits` when it stops early. Judgment requires
`age.source: self`. Existing classes without judgment retain their behavior.

This deliberately widens the destroyable set: for a registered linked worktree,
a fresh exact-path reclaim judgment replaces the clean/synced admission
requirement, including dirty or locally unsynced trees. It does not add a gate
composition operator. Claims, pins (including `DISK_SPACE_KEEP`), age,
registration, private operations/refs, locks, open handles, required sentinels,
and adapter safety remain conjunctive. Primary checkouts are never admitted.
The document binds the local HEAD, status, directory inode and mtime and a
versioned digest of Git-reported dirty file bytes and the raw index. A changed
binding needs another judgment. Unregistered leftovers cannot obtain judgment admission without registered
remote evidence. Classes without judgment retain their separate directory-unit
leftover path; no judgment invents a remote-containment assertion for them.

`storage judge [--class NAME] [--config PATH]` selects the named auto class or all
auto classes with judgment. It is `local_operational_write`; only this explicit
publisher command may fetch remote evidence or invoke the installed publisher.
The new judgment path in evaluation, apply and auto reads documents and local
state only. It holds no destructive storage lock during publication. One fetch
per owning common Git directory establishes containment by the prescribed remote; uncertain or
missing remote evidence cannot produce reclaim. Evidence uses directory mtime
and inode apparent size, bounded Git status, HEAD and ahead/behind. Separately,
judge scheduling ranks candidates by bounded apparent regular-file bytes, using
four workers, at most 100000 entries and one second per tree within a shared
thirty-second sizing phase. An incomplete measurement is a lower bound, counted
in `size_measurements_incomplete` and envelope/result limits; it never supplies
an admission byte charge, a state binding, or model evidence. New/expired
candidates are measured before existing answers. Policy bytes and their digest
accompany the evidence. A cap sets envelope `limits.limited` and result `limited`;
the next run resumes from the verdicts actually published. The complete
successful observed provider and model must match the publisher contract;
substitutions fail closed.

`judgment.publisher` prescribes that contract. `adapter: agentctl` passes a
reviewed `selector` (`family` or `model`, optionally `harness` and `version`;
plain identifiers only) to the agent supervisor, which chooses harness, model
and provider; hostctl names no model. Every request asks for `read_only`
access, and an envelope that does not report `read_only`, a completed outcome
and an untruncated final assistant result is refused. The attested identity is
`agentctl:<harness>`/`<model>` as the supervisor resolved it, and must satisfy
any harness or model the selector pins. That identity is the supervisor's
resolution of the request, not a provider attestation; a prescription that
needs a specific model pins it. The supervisor's own timeout is kept inside the
publish deadline, which is the rest of the judge run's deadline and never less
than two minutes. Omitting `publisher`, or `adapter: omp`, is the legacy
adapter with its fixed provider and model and no selector. `adapter: host`
runs no model and takes no selector: a candidate host evidence decides is
published as usual, and every other candidate is published as a host `retain`
that names the missing publisher as its reason, so it is visibly looked at
and kept rather than missing from the document. `max_items` bounds model
calls, so under a host contract it defers nothing. A host contract accepts no
model attestation, never reads or repairs the shared publisher quota state,
and is never reported
as an unavailable publisher; it is strictly narrower than any model adapter.
A document attested by one adapter never answers for a class prescribing
another.

Every named adapter is optional. hostctl looks for `omp` on `PATH`,
`~/.bun/bin` and `~/.local/bin`, and for `agentctl` on `PATH` and
`~/.local/bin`; that lookup is a readiness hint, never proof. A class whose
adapter is absent still validates: the host verdicts keep flowing, the model
candidates wait with `judgment_publisher_unavailable`, and `doctor` reports
that finding with the adapter named and the shipped alternatives (`agentctl`
for a model, `host` for none). A present adapter without a fresh verified run
is reported as exactly that. hostctl never accepts a prescription that names a
command (§10): a model the binary does not ship reaches judgment through the
agent supervisor's selector.

Local binding is bounded to 30 seconds, 4 MiB per Git metadata read or raw
index, 64 MiB aggregate index/file bytes and 20000 Git-reported dirty paths.
Local binding of clean trees does not trigger a recursive filesystem walk. Dirty captures hash
raw bytes through descriptors anchored to the root and every parent directory,
without following symlinks; index bytes distinguish staged and unstaged state.
Two captures must agree, and descriptor identity, size, mode, mtime and ctime
must remain stable under the change-time trust rule of §11.1. Links, nonregular files or dirty submodules encountered in
that enumeration, split indexes, hidden index flags, exceeded bounds and races
withhold admission with controlled diagnostic reasons. Git can omit special or
ignored entries; this binding does not replace the final filesystem safety
gate. Status probes disable filesystem monitors and repository filters and use
full native stat checks; no external diff, text conversion or filter helper
selects the hashed bytes. Only the resulting digest enters evidence and the
model prompt, never file contents. The version change invalidates older
bindings, and a matching digest does not prove remote upload or salvage.

Remote recoverability alone MUST NOT establish work completion. The judge
live-reads the prescribed remote's symbolic default branch and its exact
advertised tip; HEAD ancestry in that tip establishes concluded work. For
credential-free prescribed GitHub
remotes, an additional fixed reader MAY establish a squash/rebase completion:
the exact candidate HEAD must equal or be an ancestor of a closed, merged
pull request head that remains advertised by the prescribed remote, and the
request's merge commit must be an ancestor of the live default tip. An open
request whose head contains the candidate vetoes that path.
Each explicit judge run MAY read the prescribed remote's complete advertised
pull-request head set once, bounded to 4 MiB and 40000 refs, and reuse exact
ref/object observations only within that run and repository/remote identity.
Malformed, duplicate, oversized or failed advertisements are incomplete
coverage, never evidence that a request head is absent. Other exact ref reads
may also be cached within the run; later invocations always refresh them.
The metadata reader uses the installed authenticated `gh` with bounded output
and timeout, and a full result page is incomplete coverage, never no requests.
One refusal is an answer rather than a failed read: the code-hosting service's
definitive statement that the prescribed repository holds no commit with the
candidate HEAD's exact object ID (for GitHub, HTTP 422 with its fixed "no
commit found" message naming that object ID). No request of that repository,
open or merged, can then preserve or contain HEAD, so completion is
`unresolved` — never concluded — and its reason records that the repository
answered, keeping the negative proof distinguishable from missing evidence in
the verdict and in the apply-time delivery check. Every other refusal,
including any other 422, a different object ID, rate limiting, authentication,
server and transport failures, remains incomplete evidence.
Other remote hosts have no pull-request adapter; topic-only preservation is
visibly unresolved. Missing readers, failed reads, unavailable ancestry and
ambiguous identities cannot produce reclaim. Neither policy prose nor a model
may override missing completion evidence: that is §1's division of labour, not
a limit on the decider. Completion is a fact hostctl observes; whether
concluded work is worth keeping is the judgement the model supplies. Work that
is not shown concluded has no path to a decider in the current binary; the
invariants admit one that preserves the work first and then asks, exactly as
retained-recovery review does (§11.6). These network reads occur only during
explicit judgment publication, never in evaluation or destructive admission.

Slots are spent only where a verdict can be used. A candidate whose self age
cannot reach the class's age floor before a verdict issued now expires is not
judged and is counted in result `deferred_young`. A candidate that already holds
an unexpired reclaim, retain, or non-transient uncertain verdict whose state
binding still matches a fresh local snapshot is not re-judged or fetched again.
Instead, each publication carries such verdicts, for candidates still
discovered, into the new document unchanged, with their original per-verdict
`judged_at`; the result counts them in `carried`. A verdict expires at its own
`judged_at` plus the lesser of the document TTL and `max_age_seconds`, even
inside a fresh document, so carrying never renews admission; a document whose
TTL is shorter than the one being written carries nothing. All fresh decisions
are carried for coverage. A failed local snapshot cannot establish an unchanged
state, and changed local state invalidates retained and uncertain diagnostics too. A failed model run publishes
no new model reclaim, while host decisions and previously attested decisions
may survive with their original lifetime. A model mismatch drops every carried
model decision. A `judged_at` later than its document is invalid.

Host evidence decides what needs no judgment. Each run collects host evidence
for a priority window that scales with the backlog from 150 to at most 600
candidates. Missing and expired verdicts precede transient evidence retries,
which precede existing valid decisions; ties use descending observed apparent
bytes, then canonical path. Discovery-only gate evaluation does not impose a
separate candidate count window before this ordering. Pins, claims and all
other discovery/admission gates remain unchanged. From that evidence
alone, and marked `source: host`:
- incomplete evidence (a fetch, containment or local probe failed) is
  `uncertain`, because a reclaim could not be reconciled against it anyway;
- unresolved work completion is `retain`, even when a remote topic branch
  preserves HEAD; it is not evidence of actual work in progress;
- a tree whose `git status` is empty (no tracked change, no untracked file) and
  whose work is concluded and HEAD preserved by the prescribed remote is `reclaim`, citing
  the host's own verified remote observation.

Only candidates with concluded work, prescribed-remote evidence and local
changes go to the publisher, and
`max_items` bounds that set alone. Completed host and model verdicts are the
durable coverage checkpoint: a publisher deadline leaves unfinished candidates
ahead of completed rows in the next run, irrespective of legacy `last_path`.
Under unchanged state and successful evidence/publication, N model candidates
converge in ceil(N / max_items) runs, subject to the explicit collection and
publication deadlines. A document whose every verdict is
host-decided is attested by the publisher `hostctl`/`host-evidence-v1`. When
model verdicts are present, the attested model publisher must match, either
from this run or, for carried model verdicts, from the run that produced them.

Incomplete host evidence is a retryable diagnostic, never reclaim, including
local reads, remote fetches, default-branch and pull-request probes, ancestry,
and remote identity changes during collection. The unsupported-prescribed-name
diagnostic requires a configuration change and is not retryable. Legacy host
rows with those controlled reasons are recognized too. The first failure is
retried on the next eligible invocation without waiting for verdict TTL.
Optional per-verdict `transient_failures` (1 through 16) and `retry_after`
record scheduling evidence in the existing judgment document. Only repeat
failures on the same path with equal non-empty state digests back off: one
minute, doubling to a fifteen-minute ceiling. A changed or unknown binding
resets both the failure count and cooldown; absence of a binding cannot prove
that a path still names the same tree. A success
clears both fields; no expired retry deadline or old failure can establish
reclaim without a fresh complete evidence collection. Missing retry metadata
permits retry; malformed or excessive metadata refuses the document. Model
output cannot set host retry metadata. Retry state never renews a carried
verdict's original `judged_at`, and no new desired-state store is introduced.
Four collection workers bound concurrent fetch/evidence work, with at most one
fetch per common repository and effective remote identity per invocation.

Judge class results add `matched`, `coverage_known`, `unevaluated_remaining`,
`transient_remaining`, `transient_retries`, `transient_deferred`,
`unchanged_carried`, and `size_measurements_incomplete`. `matched` covers the
selector's entire matched set, including candidates withheld by other gates.
`unevaluated_remaining` counts paths absent or expired in the readable written
judgment document; `transient_remaining` counts unexpired retryable host rows.
Unavailable publication evidence sets `coverage_known: false` and counts every
matched path as unevaluated. `transient_retries` counts prior failures actually
collected again; `transient_deferred` counts paths skipped by their own repeat
failure cooldown. These metrics survive publisher failure and describe the
actual readable document, including partial checkpoints. Pins and age gates
may leave unevaluated paths intentionally; zero unevaluated alone is not a
health verdict while transient failures remain. Existing refusal/partial exit
semantics and per-row safety gates are unchanged.

Before waiting for the model, the publisher atomically checkpoints any fresh
and carried host decisions. Already verified model carries remain available under
their original publisher attestation; all carried timestamps stay unchanged.
Without accepted prior provenance only host carries enter the checkpoint, under
host attestation. Pending model decisions are withheld, never re-attested as host
evidence. Final publication reconciles the model normally, including dropping
model carries on observed substitution. An interrupted model run therefore
leaves completed decisions usable. Publication failures
report whether a document was replaced and whether its durability was confirmed;
published and carried counts describe the document actually written.

A failed model run still publishes this run's host verdicts and the carried
verdicts, records its closed code in `model_failure`, and exits as a refusal.
It never publishes a new model verdict, and doctor reports
`judgment_publisher_unavailable` for a fresh document that carries
`model_failure`. An observed model substitution also drops every carried model
verdict. Thus a publisher outage stops only the candidates that genuinely need
judgment. Results report `host_decided`, `model_judged` and `model_deferred`.

Reclaim carries that expire within the prescribed judge run timeout plus the
plan maximum age are scheduled for fresh evidence collection, ahead of usable
carries, even when local state is unchanged. This does not extend any verdict:
only fresh collected evidence and a new decision can issue a new timestamp.
Missing and expired per-candidate verdict skips report `judgment_candidate_missing`
and `judgment_verdict_expired` respectively in the unapplied reason histogram.

An assistant error from the required provider/model is
`judgment_publisher_rate_limited` for HTTP 429 or a provider rate-limit error,
otherwise `judgment_publisher_unavailable`. Details contain only a bounded,
redacted provider message. Missing provenance or completion is unavailable;
`judgment_publisher_model_mismatch` is reserved for an observed substitution or
a host-attested document carrying model verdicts.

Rate limits persist a shared publisher `reset_at` in owner-only judgment runtime
state, atomically written under the short admission lock. This is quota evidence,
not desired state or reclaim admission. Offset-free provider reset timestamps use
the host local zone; explicit offsets are preserved. A missing, invalid or past
reset uses a one-hour retry deadline. Every stored deadline is bounded to at most
six hours from the current host clock, including after a backward clock step;
a newer provider reset replaces the previous deadline even when earlier. Invalid
persisted state is atomically rewritten to a one-hour deadline with a warning.
State failures defer model work and surface an operational error while host
verdict publication continues. Before a model attempt, a one-hour fallback with
an ownership token is durably armed under the admission lock. Only that attempt
may clear its fallback; a provider reset supersedes it. A failed reset write or
crash therefore leaves bounded backoff for later processes. Until that deadline, every selected class still collects host
evidence and publishes host verdicts, but skips model calls. Results and judgment
receipts report `skipped_rate_limited` and RFC3339 `reset_at`; skipped candidates
receive no new model verdict. Unsubmitted batches after a rate-limit response
also count as skipped and are excluded from `model_judged`. A deferred model
pass never advances the publication cursor beyond completed model verdicts.
A skipped needed model pass exits as a refusal and
records `model_failure: judgment_publisher_rate_limited`. Host-only work continues
across selected classes. At the deadline, the next tick may try the model again.

A judged removal refusal is recorded in a local removal-refusal ledger
(`storage-removal-refusals.json` in the storage runtime directory, owner-only,
at most 2000 entries, written only by apply under the storage lock) with the
candidate's state digest at the moment of removal. Evaluation and apply recheck
withhold an unchanged candidate as `removal_refused:<code>` while its refusal is
no more than six hours old. Older entries do not veto a retry; all destructive
gates still run again. Invalid timestamps and future-dated entries remain active.
After evidence collection, the judge excludes new and carried verdicts whose
state digest matches a live refusal. Changed-state evidence remains queued for
re-judgment. A successful removal clears its entry.

Removal refusals carry typed source codes through wrapping layers. Only an
explicit allowlist of claim/in-use, cancellation/deadline, traversal/measurement,
missing-judgment and authority-unavailable codes is transient. Every other code,
including unknown or uncoded errors, is persistent. Credential and ignored-content
refusals, incomplete credential probes, patch/index/filter/salvage keepers and
non-force Git refusals persist for the retry window. A wrapper or path cannot change a code.
Pre-mutation transient refusals are skipped/deferred for the current run. Failures
after native deletion starts retain failed/uncertain mutation evidence even when
their code is transient.

Ledger schema 2 stores the source `code` independently of bounded diagnostic
`detail`. Reads classify by code only; truncation cannot affect persistence.
Schema 1 remains readable: its absent or generic Git code does not identify a
cause. Migration ignores only an unambiguously transient leading gate-code
prefix (after known wrapper prefixes) or a specific traversal-limit diagnostic
without any recognized persistent phrase. Unknown, ambiguous, credential and
content rows persist for the retry window. Ledger schema 3 is written by removers that discard
ignored disposable leaves before a whole-tree recovery transfer (§ ignored
disposal). Schema 1 and 2 rows recording the earlier remover's refusal of that
transfer (`ignored_content_not_allowlisted` with exactly its fixed detail) are
ignored on read, because that remover refused without attempting removal; the
same row in schema 3 still vetoes. Reading never rewrites the ledger; a later apply
write upgrades it. An unreadable or unknown-schema ledger withholds every judged
candidate (`removal_refusals_unreadable`), never an empty result.

`judgment-v1.schema.json` defines the document. It is an owned mode-0600 regular
file, atomically replaced and bounded to 4 MiB. Unknown/duplicate members,
duplicate paths, symlinks, invalid mode, mismatched policy/authority/model, future
timestamps beyond five minutes, and expired TTL fail closed. TTL is positive and
at most six hours, further narrowed by `max_age_seconds`. Exact-path decisions
are `reclaim`, `retain`, or `uncertain`; reclaim requires nonempty cited remote
evidence and a local state digest. Absent entries mean not evaluated. Expiry
never converts retain or uncertainty to reclaim.

Apply re-reads judgment under the storage lock immediately before the candidate
safety decision; stale or changed evidence produces `skip_gate`. Explicit apply
may consume judged worktree plans, subject to the same adapter assurances as
auto. For a class with no judgment policy it authorises an administrative
removal only for a candidate a current review acknowledgement admits, and
refuses any other administrative removal and every recovery action
(`plan_worktree_destroy_unsupported`); `storage auto` authorises those for an
`auto` class.
Registered removal still uses `git worktree remove --` without force.
Git refusing a dirty tree leaves both the tree and administrative state intact;
judged administrative paths are never separately unlinked, with the one
exception of submodule release below. Thus eligible is an admission decision,
not a promise that non-force Git removal will succeed.

**Submodule release.** Native Git refuses to remove or move any linked worktree
whose administrative directory holds per-worktree submodule repositories or
whose index names a populated submodule, however clean. Only when a delivered
removal is refused with exactly that refusal (matched on Git's untranslated
diagnostic and exit status) may the remover release the worktree's submodule
state and then retry the same non-force removal exactly once. Release MUST
first prove, for a linked worktree only and never for a primary checkout,
whose modules live in the shared repository:

- every module repository in the worktree's private store, nested and stale
  ones included, is a plain Git directory with no symlink or special file
  anywhere in it, no paused or in-progress operation, and no linked worktree of
  its own;
- every commit reachable from its HEAD, from any ref other than
  remote-tracking refs, or from the reflogs of HEAD and of those refs other
  than tags, is contained in a branch or tag its surviving remotes advertise in
  a live read. Remote-tracking refs are not evidence: the release deletes them.
  A remote is read by name at the URL Git resolves for it; a local repository
  inside the worktree or its administrative directory, which removal deletes,
  and a relative or unresolvable local path do not count.
  An annotated tag object must itself be advertised. With no remote, any
  reachable commit refuses. Reflog-only commits refuse because, unlike a
  superproject worktree's, nothing of a module repository survives and nothing
  can be pinned in it;
- every populated submodule checkout links to exactly one module in that store,
  resolves through Git to that pair, carries no index flags that hide content
  or tracked content filter, and has an empty status with untracked and
  ignored files listed and submodules not ignored. An ignored file inside a
  submodule refuses: the ignored-content and credential gates read only the
  superproject's ignored set and never examined it;
- every unpopulated module's index equals its HEAD, and its recorded work tree
  and every unpopulated submodule directory is absent or empty;
- the superproject's status is empty with submodules not ignored.

When the worktree has a per-worktree module store or declares submodules, the
proof, with its live remote reads, runs read-only before the host claim,
completion and activity gates, the HEAD pin and the final local content
checks, so all of them follow it and no remote IO separates them from
deletion. Release then re-runs the entire proof without
remote IO against the advertisements already read, requires the identical
module and checkout set, and removes only each checkout's Git link file and the
private module store, through descriptor-verified deletion that never follows
symlinks. It never runs `git submodule deinit`, which in a linked worktree
rewrites the configuration shared with every other worktree. A failed or
ambiguous proof changes nothing and the original refusal stands with its
original code. A release that stops part way reports
`submodule_release_incomplete`, and a retry Git still refuses reports
`git_worktree_remove_refused_after_submodule_release`; both keep the worktree,
state that its submodules were released, and persist like other non-force Git
refusals. Recovery removal and judged salvage's transfer into retained
recovery never release submodules; Git's refusal stands for both. The transfer
reclaims nothing and exists to keep the tree whole, and Git cannot move a
populated submodule into a recovery in the first place.

Supervisor desired state adds one hostctl-owned unscoped judge unit every twenty
minutes when any auto class declares judgment, including a judge-only schedule
when maintenance has no schedule. The unit invokes only hostctl. Native
supervisor environment must supply publisher PATH and credentials; hostctl does
not copy keys into plans or units, or consult a private secret store. Existing
platform installation and session constraints remain explicit, including
unavailable administrative installation. Headless user service managers need a
usable persistent user domain; no GUI approval is part of publication.

Storage doctor distinguishes missing, invalid, stale and model-mismatched
documents; unavailable publishers; missing/unloaded derived units; and waiting
candidates without fresh verdicts. Executable/key presence alone does not prove
publisher usability: a fresh verified run is required. Remediation names
`storage judge` and the supervisor plan/apply install and enable flow. Judge
exits 0 after verified publication (possibly capped), 2 on publication/selection
refusal, and 4 for a non-ready config. A failed model run never publishes a
model reclaim; host-decided reclaims are published as described above.
This is a new admission protocol, not a claim of parity with another tool; real
host comparison evidence remains governed by §3.

### 11.6 Authorised action and retained-recovery review

**The principle.** hostctl does not decide what is worth keeping. A decider
does: a person, a model, or a prescription for content that is never unique
work. hostctl's job is to make any decider's answer safe to act on, including
unattended. An answer authorises action when, and only while, it is:

- **attributable** — it names its decider, as recorded by the authority that
  carried it. It is never inferred from the account running hostctl, and a
  request cannot answer itself;
- **bound** — it names the exact thing it judged: path, device and inode, and a
  digest of the state the decider saw (§11.5's state digest). Any change voids
  it;
- **fresh** — it is younger than a prescribed bound, so a stale answer cannot
  become a standing order.

Before acting, hostctl re-derives every fact the answer depended on from live
state, probes open handles, refuses on anything it cannot establish, and
records in the frozen plan who authorised what. These four properties are the
invariant. Mechanisms that satisfy them may be added without new prohibitions;
mechanisms that do not are not authorisation. The review-sheet path (§11) is
the attended instance; this section is the first unattended one. §1 states the
same rule for the whole document: wherever a specific prohibition exists only
because hostctl cannot judge a case, a mechanism meeting these four properties
is the way to lift it.

**Retained recoveries.** Judged salvage (§11.5) moves a tree that held unique
work intact under the class salvage root and marks its bundle with
`.hostctl-retained-worktree`. The marker protects the recovery from every class;
without a `worktree/` child it protects a patch bundle from every class except
bundle expiry (§11.1).
Absent both `recovery_review` and `recovery_compaction` it is kept forever, and
on a busy agent host that is a leak:
recoveries are whole checkouts plus their build output.

A judged whole-worktree class with patch salvage MAY declare
`destroy.recovery_review`:

- `authority_id` — the shipped reader that carries questions and answers:
  `exchange` (the file contract below, needing no tool) or `anx` (an optional
  integration with that decision service).
- `exchange_dir` — `exchange` only, required: a canonical absolute directory,
  outside the salvage root, where questions and answers are exchanged.
- `workspace`, `subject_ref` — `anx` only, required: where it files the
  question (`card:<slug>`).
- `document` — where `storage judge` records requests and answers. It is
  evidence, not desired state, and MUST lie outside the salvage root and
  outside any `exchange_dir`.
- `regenerable_names` — 1 to 32 basenames of regenerable artifact directories.
- `max_items` (1–20, default 10) — new questions per judge run.
- `decision_max_age_hours` (1–168, default 24) — how long an answer authorises
  action.
- `compact_after_hours` (1–8760, omitted = off) — lets the prescription itself
  release a recovery whose salvage is at least this old and whose bundle
  provably holds everything the tree would lose (below).

**Two authorities, split by what is unique.** A directory inside a recovery
whose basename is in `regenerable_names`, that Git ignores and that holds no
tracked path, is not unique work. The prescription authorises removing it, and
plans do so without asking (`recovery_artifact` scope). Whether the rest of the
recovery may go is a question for the decider. `storage judge` asks it only
after the regenerable artifacts are gone, because removing them changes the
tree and would void an earlier answer. Until then it counts the recovery as
`awaiting_strip`. The question offers exactly **Reclaim** and **Keep**. It
states the recovery's branch (or detached HEAD), unique commits and size, and
lists every other ignored path, because those are the only content a reclaim
loses: commits stay reachable and untracked files stay in the bundle. An answer that is not
exactly one offered option is `unclear` and authorises nothing.

**Judge.** For each such class, `storage judge` binds every recovery to its
live state, carries forward a request only while the document's `authority_id`
is the one prescribed and that state is unchanged, reads answers to open
requests, and files new requests up to `max_items`. A document recorded by a
different authority is not carried: those answers were not given through the
prescribed authority, so the recoveries are asked again. A removal answer
that expired unused is asked again; Keep, unclear, and closed requests stand
until the tree changes. The pass is reported under
`recovery_reviews` with its counts. A document judge cannot read is never
overwritten, so recorded answers survive. Any incomplete pass emits
`recovery_review_incomplete` and marks the run limited. Judge removes nothing.

**The review exchange (`hostctl-review-exchange/1`).** With
`authority_id: exchange` the authority is a directory, not a tool, in the
shape of the claims protocol (§11.3): hostctl publishes a schema and a reader,
and any decider — a person with an editor, a script, a model behind the
host's own tooling — opts in by writing a document. hostctl names, discovers
and invokes nothing.

- **Asks.** `storage judge` writes `<exchange_dir>/asks.json`
  (`hostctl-review-asks/1`, bundled as `review-exchange-asks`) atomically,
  owner-only. It holds one open ask per recovery: `ask_id`
  (`exchange:` and 32 hex digits, unique to the recovery, its state digest and
  the time asked), the recovery path, state digest, HEAD and branch, and the
  same title, body, recommendation and two offered answers any authority
  receives. Filing replaces an earlier ask about the same recovery and drops
  asks whose recovery no longer exists. An asks file judge cannot read back is
  never overwritten; the ask fails and the pass is incomplete. `asker` is
  always `hostctl`.
- **Answers.** A decider writes `<exchange_dir>/answers.json`
  (`hostctl-review-answers/1`, bundled as `review-exchange-answers`):
  `{"schema", "answers": [{"ask_id", "outcome", "answer", "responder",
  "answered_at"}]}`. `outcome` is `answered` (with a non-blank `answer`) or
  `closed` (with none); `responder` is non-blank; `answered_at` is UTC
  RFC 3339. The list is required even when empty, at most 5000 entries, with
  no repeated `ask_id`. An answer whose text is not exactly an offered option
  is `unclear`, as for any authority.
- **Reading.** The answers file MUST be a regular file, not a symlink, owned
  by the user hostctl runs as, with no group or other permission bits, and at
  most 1 MiB; it is decoded strictly (unknown or duplicate fields refuse).
  Before every read and write the exchange directory is resolved through
  symlinks and refused when it resolves to or inside the resolved salvage
  root, which the lexical config check alone cannot establish.
  No file, or no entry for an ask, is pending: the decider has not answered.
  Any other failure is a read error that makes the pass incomplete and decides
  nothing; it is never read as an empty answer.
- **Assurance.** anx records who answered; an exchange responder is
  self-declared by whoever can write the answers file as the hostctl user.
  The judge result names each review's `authority_id` and
  `authority_assurance` (`authority_recorded_responder` or
  `self_declared_responder_file_owner`), so the two are distinguishable
  without reading source. Every answer, from either authority, still passes
  the same rule before anything acts: attributable to a responder other than
  the asker, bound to the unchanged device, inode and state digest, and fresh
  within `decision_max_age_hours`. Plan and apply also require the document's
  `authority_id` to be the one prescribed, so an answer cannot authorise
  removal under a different authority's assurance, including before the next
  judge run.

`docs/review-exchange-contract.md` is the decider-facing guide, with a worked
example in `docs/examples/review-exchange/`.

**Keep markers.** A recovery, or a regenerable artifact inside one, is pinned
when it or any directory between it and the salvage root carries one of the
class's protect markers (judged classes always include `DISK_SPACE_KEEP`).
Planning skips a pinned recovery or artifact and reports the complete counts
and the marker names in a `recovery_protected` warning. Judge files no
question for a pinned recovery, keeps a recorded answer from the prescribed
authority unchanged, and counts it as `protected`. An answer recorded by a
different authority is not kept.

Compaction deletes a recovery's regenerable artifacts with its tree, so a pin
on the recovery, on any ancestor within the salvage root, or on any of its
regenerable artifacts keeps the whole recovery from compaction. Its unpinned
artifacts are still stripped, and the withheld compaction is counted as
`compaction_withheld`. The probe covers exactly those paths. A marker
elsewhere inside the tree, below a directory that is not a regenerable
artifact, is content the bundle holds, so it does not veto compaction.

Apply re-checks the marker on the exact path before acting. For a compaction
it also re-probes every regenerable artifact, and the final pre-removal check
probes them again at their quarantined paths; a pin found there refuses and
moves the tree back. A marker probe that fails is neither a pin nor an
absence. Planning reports it as a planning gap and plans nothing for that
recovery when compaction is prescribed; judge counts it as
`protection_errors` and marks the pass incomplete. The salvage root may be a
symlink; a symlinked or unreadable directory below it fails closed.

A class with no decider MAY instead declare `destroy.recovery_compaction`,
for hosts whose owner has ruled salvage disposable. It excludes
`recovery_review` and has the same class requirement (judged whole-worktree
reclaim with patch salvage):

- `compact_after_hours` (1–8760, required) — as in `recovery_review`.
- `regenerable_names` (1–32 basenames, required) — as in `recovery_review`.

It authorises exactly what the prescription authorises under
`recovery_review`, namely regenerable-artifact strips and the compaction
below, and nothing a decider would. `storage judge` files nothing for such a
class and no review document is read or written. A recovery whose proof fails
keeps its tree; only its regenerable artifacts are planned, and plan projection
reports it in a `recovery_compaction_incomplete` warning (a complete count and
up to five named recoveries with their proof failures), because no judge will
surface it. A recovery that cannot be bound is counted the same way, with
nothing planned for it. A recovery refused only for being younger than
`compact_after_hours` clears by itself: it is counted as `too_new` and raises
no warning alone. Planning gaps for such a class use the same code. The compaction
authorization, its apply re-checks and its outcome reason are identical to
those of `recovery_review` with `compact_after_hours`, so journals do not
distinguish the two. Removing the block withdraws the authority: apply refuses
any planned action whose class no longer prescribes either form.

**Compaction.** With `compact_after_hours`, plan projection releases a
recovery without asking when all of the following hold, from live reads; a
recovery that fails any of them falls back to strip-then-ask unchanged when a
review is prescribed, and to strip only under `recovery_compaction`:

- the manifest's `created_at` is at least `compact_after_hours` old;
- no merge, rebase, cherry-pick, revert, sequencer or bisect state is in the
  worktree's admin directory, and it has no `refs/worktree/`, `refs/bisect/`
  or `refs/rewritten/` refs;
- the tree has no `.gitmodules` (`git worktree move` cannot relocate a tree
  with submodules), and no submodule is reported changed
  (`git status --porcelain=v2 --ignore-submodules=none`): salvage captures
  the superproject only;
- the worktree's own HEAD reflog reaches at most 256 commits that no branch,
  tag, remote or hostctl ref reaches;
- re-capturing the tree exactly as salvage does yields the manifest's HEAD,
  a byte-identical tracked patch, the same deleted paths, and the same
  untracked files with the same digests, compared as sets with no duplicate
  manifest paths; the bundle's `tracked.patch` and every `untracked/` copy
  read back with the manifest digests;
- no bundled untracked or ignored file is executable, because the bundle
  stores bytes, not modes;
- every ignored entry outside a regenerable artifact is a regular file listed
  in the manifest's `ignored` with the live file's digest, and its `ignored/`
  copy reads back. A symlink, socket, nested repository, or any ignored file
  salvage chose not to copy keeps the recovery.

The plan records a `recovery` action whose authorization has decision
`compact` and decider `prescription:compact_after_hours`, bound to the
recovery's state digest. No strip is planned beside it. Apply requires the
class to still prescribe `compact_after_hours`, the state digest to be
unchanged, the proof to hold again, and no open handle on the tree or its
registration. The removal proves losslessness once more and pins HEAD exactly
as a reclaim does. It then pins each reflog-only commit as
`refs/hostctl/recovered-reflog/<bundle>/<commit>`, and moves the tree with
`git worktree move` to `.compacting-worktree` inside its bundle, so a writer
that addresses it by path no longer reaches it. It proves losslessness again
there, requiring no unpinned reflog-only commit, and only then runs
`git worktree remove --force --force`. If that proof fails, the tree is moved
back. Immediately before removal, apply's open-handle probe runs again on the
quarantined tree and its registration; a refusal moves the tree back. The
remaining exposure is a descriptor opened in the instant between that probe
and removal. A bundle holding `.compacting-worktree` records an interrupted
compaction: bundle expiry refuses it and enumeration counts it as malformed. The proof, not a clean status, licenses discarding the local
changes: the patch, deletions and copies are in the bundle. The bundle keeps its
marker, as after a reclaim.

Successful recovery outcomes preserve `recovery_artifact:`,
`recovery_authorized:` or `recovery_compacted:` in their action reason and
journal detail.

**Plan and apply.** Plan projection, in `auto` and `plan` alike, turns
authorised recoveries into `recovery` actions and regenerable artifacts into
`recovery_artifact` actions. Each is a single directory removal that is its own
candidate, budgeted like any other, and backed by a `recovery_authorizations`
entry inside the plan digest. Bounded batches retain admitted recovery targets;
an unrelated class's backlog MUST NOT defer them. Per-class batch progress adds
`selected_recovery_targets` and `selected_recovery_bytes` (omitted when zero),
counted from complete authorized directory units. Evaluated candidate counts and
bytes exclude those targets; `class_counts.planned_candidates` includes both.
The digest-bound selected root order includes both kinds. Apply checks the
recovery counters against the actions as well as their authorizations; ordinary
candidate completeness, per-class budgets, and live recovery gates still apply.
That member is omitted when empty, so other plans
digest as before. Plan validation refuses a recovery action without a matching
entry or outside a destroy-authorised worktree class. Immediately before acting,
apply requires all of the following, or skips the candidate:

- the class still prescribes `recovery_review` or `recovery_compaction`, and a
  reclaim additionally still prescribes a review;
- the target is a recovery directly under its salvage root;
- for a reclaim, the review document's `authority_id` is the one prescribed,
  and the recorded answer is the one the plan was built from and is still
  attributable, bound and fresh;
- for an artifact, it is still an ignored, untracked, prescribed name, reached
  through real directories with no `.git` or prescribed name above it; this is
  re-proved for that one target, not by re-listing the recovery;
- nothing holds the target or the recovery's registration open.

The marker protection is narrowed only for that exact recovery. Workspace and
claim gates still apply to a recovery action, but the whole-worktree candidate
gates of its class (registration, judgment, sync) do not: a recovery target is
not a judged worktree candidate, and the checks above are its authority.

A reclaim never force-removes. It deletes an untracked file only where the
bundle holds a copy whose digest matches the manifest and the live file. If no
branch, tag, remote or hostctl ref contains HEAD, it first creates
`refs/hostctl/recovered/<bundle>`, so the commits outlive the worktree. It then
requires the tree to be clean. It removes the worktree with native
`git worktree remove` and keeps the bundle marker: with no `worktree/` left,
the manifest and patches are an ordinary patch bundle, protected from every
class except bundle expiry (§11.1). Any failure keeps the recovery and its
marker.

Both platforms run the same protocol. The authority reader is a bounded
subprocess with a closed result vocabulary, and no GUI approval is involved.

**Pin retention.** A whole-worktree class MAY declare `destroy.pin_retention`:

- `repositories` — 1 to 32 canonical absolute Git directories whose pins it
  prunes. Only a whole-worktree `worktree_reclaim` class may declare it.
- `remote` (default `origin`) — the remote whose `refs/remotes/<remote>/HEAD`
  names the default branch.
- `max_age_hours` (168–87600, omitted = off) — pin age past which a pin is
  pruned even when unmerged. Set it no shorter than the salvage bundle
  retention, because a bundle's restore names the pinned HEAD.

After a mutating `storage auto` apply that is neither refused nor uncertain,
under the same lock, each repository's refs under `refs/hostctl/reclaimed/`,
`refs/hostctl/recovered/` and `refs/hostctl/recovered-reflog/` are read. No
other ref is read or deleted. The default branch is the remote's live
advertisement (`git ls-remote --symref <remote> HEAD`), never the local
tracking ref, which a force-push can leave stale. It is read with stored
credentials only (no askpass, credential-manager UI or interactive SSH), and
every local read forbids a partial clone's lazy fetch. When that cannot be read or
its commit is not present locally, the merged rule is skipped. Otherwise a pin
whose commit that live commit contains is redundant and pruned. With
`max_age_hours`, a pin whose reflog's first entry is older is pruned. A pin
with no readable reflog is counted `undated` and kept unless redundant. Each
deletion is compare-and-swap on the commit read, in atomic batches of at most
500. The result's `pin_retention` reports, per repository, the pins found,
merged, expired, undated and pruned. A failure in one repository emits
`pin_retention_incomplete` and changes neither the apply outcome nor any other
repository.


## 12. Scheduling and self-management

`hostctl` owns the supervisor units that invoke `hostctl`, and nothing else.
This reverses the earlier draft position that it would only describe and verify
them. The reason is practical: a tool whose whole purpose is to stop
prescriptions from drifting silently cannot leave its own activation as a
hand-written unit file that no command asserts is still correct.

Storage classes MAY prescribe `evaluation_timeout_seconds`, an integer from
1 through 900, to bound the complete solo discovery and eligibility evaluation.
Scheduled shared staged-artifact discovery instead pools the per-root discovery
allowances before starting private class evaluation deadlines, as specified
below. Omission retains the 120-second default. A parent deadline remains authoritative;
this setting does not extend individual authority probes, filesystem traversal
limits, or destructive action budgets. Exhaustion makes the evaluation incomplete
and unplannable, even if some eligible candidates were found. Both desktop and
headless hosts use the same bound and failure semantics.

Prescriptions MAY set `automatic.planning_timeout_seconds` from 1 through 900
for the complete plan projection, including bounded directory-unit measurements.
The default remains 120 seconds. This does not extend parent cancellation,
per-walk entry/depth limits, plan byte/item limits, or apply-time safety probes.
A planning deadline failure returns no actionable partial artifact. The setting
has identical semantics on desktop and headless hosts. Automatic runs reuse their
completed class evaluation for projection; exact-target apply gates remain fresh.

Automatic selection defaults to `largest_candidate_bytes` at every pressure
tier. Admission chooses the largest eligible roots within each class; whole
worktree self-age roots use bounded tree measurements rather than directory
inode sizes. Item and byte admission budgets remain per class. Before execution,
complete candidate action groups are ordered across classes by their frozen
planned byte charge, descending, then by class and path. A cache class therefore
cannot spend the shared apply deadline on small files ahead of larger selected
worktrees merely because its name sorts first. Candidate expansions remain
contiguous, with their tree and administrative action order preserved.

New largest-first bounded batches declare
`candidate_planned_bytes_desc_class_path_lexicographic_v1`; apply validates the
global byte order and digest-bound per-class selected root sequence without
consulting mutable live sizes. Older class-first batches remain readable.
Explicit `candidate_path_lexicographic` retains class-name then path order.
Review candidates retain class/path ordering. No ordering extends deadlines,
slices candidates, changes eligibility or relaxes a safety gate.

Unattended class evaluation shares a parent deadline across a worker pool so
an hourly supervisor pass cannot hold the exclusive storage lock for the
product of per-class timeouts. `automatic.evaluation_timeout_seconds` (1
through 2700, default 900) sets that parent deadline and
`automatic.evaluation_workers` (1 through 8, default 2) sizes the pool. Several
classes walking one large root can exhaust the default before the last class
starts; raising either bound changes scheduling only, never a class's own
timeout, traversal limits or any gate. Exhaustion makes the evaluation
incomplete and unplannable. `doctor`, `storage plan`, and `storage inventory`
do not inherit this parent or `automatic.planning_timeout_seconds`; each class
keeps its own `evaluation_timeout_seconds` (default 120 seconds). The
workers overlap independent read-only class evaluation with scheduled shared
discovery jobs; results merge in sorted class-name order regardless of pool size.

Derived units append their output to logs under the owner's log directory.
`storage auto`, `storage judge`, `storage publish-claims` and `config source update` keep those logs
bounded: when the process's own stdout or stderr is a derived log path's exact
inode and that file exceeds 64 MiB, it is renamed to `<name>.1`, replacing the
previous generation. The run keeps writing to the renamed inode, and the
supervisor opens a fresh file for the next run. Nothing is truncated, no file
hostctl did not derive is touched, and a rotation failure never stops the
run.

**Model: scheduled one-shot.** The storage unit invokes `hostctl <class> auto`
(§5). The process starts, acquires its locks, does bounded work, journals it,
and exits. There is no resident process, no IPC surface, no socket, and no
supervisor-of-the-supervisor. `hostctl` MUST NOT ship a long-running daemon in
this design: the lock and journal contract of §6 assumes a process whose death
releases everything it held, and a resident process would need a separate
liveness, restart, and ownership story for no capability the schedule does not
already provide.

The enrolled config source has a separate derived one-shot whose argv is
`hostctl config source update`. It uses the same ownership marker, explicit
plan/apply install path, and native overlap behaviour as other hostctl units,
and it MUST NOT share the storage-auto unit identity or previous-authority
cutover. Cadence and timeout are binary-contract constants; they are not a
second desired-state document.

The daily `supervisor.schedule.hour` and `minute` may be supplemented by
`interval_minutes`, an integer from 5 through 1440. Omission preserves existing
unit bytes. The optional interval adds launchd `StartInterval` or systemd
`OnUnitActiveSec`; the daily calendar trigger remains. Native supervisors own
sleep, missed ticks, overlap and restart behavior. This is a bounded one-shot
cadence, not a cleanup loop or a guarantee of free-space recovery. Each invocation
still uses the exclusive storage lock and the same eligibility and action gates.

**The unit is derived, never authored.** A unit's schedule, arguments, and
identity are computed from the prescription and the binary's own contract, so
two hosts running the same version with the same prescription produce
byte-identical unit content modulo host-specific paths. A unit `hostctl` did not
derive is not a `hostctl` unit, and it MUST NOT be adopted, edited, or claimed.

**Self-repair is planned, bounded, and reported.** On install and on every run,
`hostctl` compares the units it owns against the units it would derive. The
comparison is a `supervisor` class observation and appears in `doctor`.
Repairing them is a mutation, and it obeys the same rules as any other: it is
planned before it is applied, it appears in the plan artifact as typed actions,
it is journaled, and it is refused when the prescription source is not `ready`.
"On every run" means every run *checks*; it does not mean every run silently
writes. A read-only command MUST NOT install, repair, load, or unload a unit —
it reports the drift and exits with a finding, and this is enforced by the same
before/after snapshot tests that cover every other read path.

**Ownership boundary.** `hostctl` writes, verifies, loads, unloads, and removes
only units whose identity it derives. Every other unit on the host is a fact it
reports and never touches. The single exception is a **cutover**: displacing an
incumbent authority requires disabling that incumbent's unit, and that step MUST
be an explicit, recorded, individually authorised action naming the exact unit,
never a side effect of installing or repairing `hostctl`'s own. "Individually
authorised" is §11.6's shape: a decider's answer attributable to that decider,
bound to the exact unit and the state observed when it was planned, fresh, and
re-verified by `supervisor apply` immediately before acting. The current binary
carries that answer as an explicitly applied, digest-bound supervisor plan.

**Two actors must never own one class.** A cutover is ordered: record the
incumbent's candidate set, disable and verify-inactive the incumbent unit, then
enable `hostctl`'s. Between those steps the class is unmanaged, which is safe;
overlapping them is not. `hostctl` MUST refuse to enable an `auto` unit for a
class while it can still observe an enabled incumbent unit prescribed as that
class's previous authority, and reversing a cutover MUST be a supported,
recorded operation rather than a manual repair.

The previous authority is a prescribed host fact, and it is optional. A
prescription that names none declares that this host has no earlier scheduler
for the class: install and enable are the whole path, and `cutover` and
`reverse` are refused at planning because there is nothing to displace or
restore. An absent previous authority is the prescription's statement, not
`hostctl`'s observation — `hostctl` does not scan the host for other schedulers
it might recognise, so a host that does run one MUST name it, or two actors can
own the class. A previous authority that is present MUST name both the unit and
its absolute unit path; a partial one is invalid rather than read as absent.

A reversal is the same ordering run backward: disable and verify-inactive
`hostctl`'s unit, then re-enable the incumbent's, so the never-two-owners
invariant holds in both directions and the unmanaged gap falls between the
same two steps. Reversal MUST NOT undo state the cutover materialised on the
host: protection markers written from an incumbent registry (§14.2) remain,
because a marker is an on-disk fact that travels with its directory, and
dropping protections is the one direction this class must never fail in.
Journals and recorded bundles from the ownership window likewise remain — a
reversal changes the acting authority, not the evidence.

**Capabilities.** The `supervisor` class reports, per §4 assurance rules,
whether a unit file exists, is loaded, is running, will survive reboot, and
whether `hostctl` can write to the domain at all. A host where units cannot be
managed — no supervisor, insufficient privilege, an immutable image — reports
`unavailable` with evidence, and `hostctl` remains fully usable there as a
manually invoked tool. Self-scheduling is a capability, not a requirement.
The launchd-user adapter observes the exact per-reference `gui/<uid>` domain;
an absent or unreadable domain is unavailable even when the installed plist
matches. GUI LaunchAgents require an interactive login session, so an installed
plist alone does not establish boot-time scheduling and `will_survive_reboot`
remains false. A healthy hostctl execution receipt does not establish that the
native unit is currently loaded.

**Explicit system scope (observation and artifact derivation).** Optional
`supervisor.scope` is `user` (the default) or `system`. System scope requires
`supervisor.owner`, a nonroot native account name; user scope forbids it.
The caller must be that account and use its native home. Scope never follows
privilege, login availability, environment variables, or a failed user-domain
probe. This selection also places the independently scheduled config-source
update unit in the system domain. Existing config-source scheduling without a
storage supervisor object retains its user scope. A ready host identity with
no storage document also retains user scope. An enrolled malformed, unreadable,
dirty or unapplied prescription refuses schedule planning and apply; the separate
config-source update command remains available to repair that source.

System artifacts have UID-specific identities and execute as the declared
nonroot account, with an explicit HOME. Darwin derives LaunchDaemons; Linux
derives system service/timer pairs. Owner resolution, exact artifact bytes,
root ownership and mode 0644, native load state, and execution failures are
reported separately. A historical successful maintenance receipt cannot mask
missing, mismatched, unloaded or failed native units. Read-only observation is
available without write access to the system directory.

In this increment, system scope supports derivation and observation only.
System `apply` refuses with exit 2 (`supervisor_apply_refused`); administrator installation
remains an external, explicitly recorded deployment action. No administrator
identity is inferred and no privilege acquisition is attempted. System
`will_survive_reboot` remains false with an evidence constraint until persistence
has been independently established. Config-source execution keeps its separate
receipt; observing that unit does not reuse the storage execution receipt.
System config-source scheduling requires the declared owner's standard,
synchronized enrollment and refuses custom enrollment roots rather than guessing.

**Command surface.** `capabilities supervisor` and the supervisor projection in
`storage doctor` are read-only. Mutation is two-step: `supervisor plan
--operation <install|enable|disable|remove|cutover|reverse|run>` emits the exact
derived artifacts and previous-authority identity, and `supervisor apply --plan
<path>` re-derives and verifies that artifact before acting. Cutover and reverse
are therefore individually reviewable operations rather than modes hidden in
installation or doctor.

`enable` is idempotent per derived unit, so adding a unit to desired state
beside one that is already enabled needs no disable step. Each unit's installed
artifact must first match the derivation byte for byte. A unit counts as
`already_enabled`, and is not mutated, only when the native supervisor
positively reports it loaded from the derived path with the derived program
arguments (launchd) or loaded from the derived path, enabled, active, and not
awaiting a daemon reload (systemd). On launchd, only the supervisor's explicit
not-found result permits `bootstrap`; a probe error, malformed output, or a
loaded unit with any other association refuses without bootstrapping or booting
out anything. On systemd, an unverifiable state runs the natively idempotent
`enable --now`, and it is never reported as enabled. Every newly enabled unit is
re-observed and must reach that same positive state. Apply results carry a
`units` array of `{unit, outcome, evidence}` records, where `outcome` is
`already_enabled`, `bootstrapped` (launchd), or `enabled` (systemd). A refusal
carries in its details the units that completed before it. `mutated` is false
only when every reported unit was already enabled.

The `run` operation submits the installed, unchanged derived storage one-shot
through the native user supervisor, so execution can outlive an agent tool call.
It never creates a new unit, starts an incumbent, restarts an active invocation,
or runs the judgment publisher. Native acceptance is not completion: apply
reports `native_request_accepted_completion_unverified`; callers must observe
`storage activity` for a newer matching execution receipt. Launchd uses
`kickstart` without the restart flag; systemd uses `start --no-block` and requires
an active timer. Unsupported or unavailable supervisor domains refuse, including
system-scope mutation, rather than falling back to a detached shell. Existing
incumbent wrappers remain under their native owner's execution interface.

## 12A. Class: managed-files (v1 mutation graduation)

The class owns only reviewed regular source documents and exact symbolic-link
targets. It MUST NOT template, copy content, synchronize directories, install
packages, deliver credentials, manage hooks, route workspaces, or touch
supervisor units.

A reference MAY instead name a `root_owned_copy` target with `owner: "root"`
and a four-digit octal `mode` that carries no special, group-write or
world-write bits. Such a target is verify-only. A privileged install authority
copies the reviewed source there, because a symlink into a user-writable source
would let an unprivileged writer change what root runs. Hostctl runs
unprivileged and MUST NOT write, chmod, chown or remove such a target, and MUST
NOT acquire privilege to do so. The read commands open every ancestor
directory without following symlinks, each relative to the last one checked,
and examine the target relative to its pinned parent. The target is `current`
only when all of these hold:

- it is a regular file owned by root, and its permission bits equal the
  prescribed mode;
- no ACL entry grants a principal other than the root user write, append,
  delete, attribute, extended-attribute, security or ownership rights;
- every ancestor is a real directory owned by root (or by the expected owner)
  with neither group nor world write, and with no such ACL grant (including
  add_file, add_subdirectory or delete_child);
- its bytes hash to the prescribed SHA-256.

On Darwin, where mode bits do not bound ACLs, the adapter reads each object's
extended security without following symlinks. On Linux, POSIX access ACLs are
bounded by the group mode bits the gate already checks. The bytes are read
through a no-follow open that must be the inode that was examined. After
hashing, every ancestor path and the target path MUST still name the inodes
that were checked, or the observation is `indeterminate`. The assurance is
point in time: a change after the observation returns is not seen.

Otherwise the state is `absent`, `collision` (not a regular file),
`wrong_owner`, `unsafe_acl`, `unsafe_parent`, `wrong_mode` or `stale_copy`, in
that order of precedence. `copy.mismatches` lists every drift observed,
including an unsafe ancestor behind an absent target. Unreadable bytes or an
unreadable ACL with no other drift are `indeterminate`, never `current`. Planning counts a drifted copy as
deferred, lists it in `privileged_install_required` and warns
`managed_file_privileged_install_required`. A plan never contains an action for
a verify-only target, and apply refuses one that does.

The read commands prove source confinement, bounded exact SHA-256, and target
`lstat` plus link text. For an absent symlink target, the adapter `lstat`s
the immediate parent. If that returns `ENOENT`, status and inventory report
the first unresolvable ancestor in `observation.parent_path`. Managed-files
doctor reports this as a critical `managed_file_parent_missing` finding with
`reference`, `target_path` and `parent_path` evidence. The host provisioning
authority must resolve the named ancestor and provision the immediate parent
before the link can be applied.

Planning additionally binds the host, config digest and commit, adapter,
capability digest, source digest, exact prior target state, and owner-controlled
non-group/world-writable parent identity. A collision with any non-symlink or
an `indeterminate` observation refuses only that reference, subject to the
parent safety check. If an absent symlink target's immediate parent returns
`ENOENT` from `lstat`, planning defers that reference with state
`parent_missing` and copies the observation's first unresolvable ancestor to
the refusal's `parent_path`. If planning detects the missing parent after an
observation without that evidence, it records the immediate parent. Readers
accept the immediate parent or any of its ancestors. The plan records each
refusal by reference name, exact target path and state in the additive optional
`refusals` member, counts it as deferred, emits
`managed_file_reference_refused`, and exits partial (`3`) with `ok: false`. The
member is omitted when empty, so plans without refusals retain their previous
canonical bytes and digest. Refused targets have no actions and MUST NOT be
touched. Safe sibling `absent` and `wrong_link` references still plan normally;
a `source_drift` or `source_missing` observation retains its existing deferred
semantics. For an indeterminate symlink target whose `lstat` failed, planning
checks the immediate parent. A symlink, another non-directory, an owner
different from the effective uid, or group or world write permission refuses
the whole plan. An `ENOTDIR` lookup error also refuses the whole plan because
it identifies a non-directory ancestor in the parent path. A parent inspection
failure such as `EACCES`, `ELOOP` or `EIO` leaves the refusal per-reference.
For an absent target, every parent failure except `ENOENT` refuses the whole
plan. An unsafe or uninspectable parent for a `wrong_link` target, unrecognized
states, and incomplete artifact-wide bindings also refuse the whole plan.

Apply and reverse require one explicit unmodified plan artifact and the
pre-provisioned `managed-files` class lock. Apply MUST revalidate source bytes,
parent identity, and exact prior target state immediately before each action,
then replace a link only by same-parent atomic rename. Forward apply, including
its dry run, exits partial (`3`) with `ok: false` and emits
`managed_file_reference_refused` when the frozen plan records refusals, after
executing or revalidating every safe action as applicable. Reverse is complete
when its own frozen reversal actions complete, without changing the recorded
refusals. Apply-time revalidation and refusal recording do not weaken the
plan's digest binding or per-action checks. Reverse MUST require a
durable applied receipt and restore exact prior absence or link text in reverse
order. Intent is durable before the target syscall; an intent without outcome is
uncertain and MUST block retry. Neither a current-looking link nor a digest
alone substitutes for the receipt. Dry runs create nothing.

## 12B. Class: packages (v1 retained authority)

The class owns the reviewed package reference set and its health projection;
the selected platform package manager remains the installation, dependency,
repository, transaction, prompt, and removal authority. Hostctl MUST NOT add a
second package transaction engine or invoke package mutation from read commands.

A reference expects either `present` or `catalog_current`. The latter means
current according to the authority's already-installed local catalog with
network refresh disabled. It is not a version pin and MUST NOT be reported as
global freshness. An adapter that cannot prove candidate state reports
`package_catalog_state` unavailable, and a prescription requiring it refuses
with `package_catalog_indeterminate`; presence never implies currency.

The Homebrew adapter obtains complete bounded formula, cask, and outdated JSON
snapshots with auto-update and analytics disabled. The dpkg status adapter can
prove installed presence but has no candidate catalog, so catalog currency is
unavailable there. Any future Linux catalog adapter must define its catalog
freshness and privilege boundary rather than inferring either from dpkg status.

Homebrew's installed rack names and catalog names are different identity
surfaces. A catalog join MUST use the authority's installed metadata, including
explicit full names, aliases and old names, and agree on installed versions.
Suffix matching and guessed rename tables are not evidence. An installed rack
omitted by catalog metadata retains observed presence with unavailable catalog
state; it must never become current merely because it is absent from an outdated
list. Ambiguous identities, conflicting versions and malformed or incomplete
authority documents refuse the observation.

After recorded declaration, presence, and catalog-state comparisons, cutover
parks the incumbent aggregate package workflow. Native package-manager commands
remain the explicit convergence path. Ownership reversal restores the prior
reviewed declaration as acting input; it MUST NOT uninstall packages installed
during the forward window, because package removal cannot reconstruct the prior
dependency graph.

## 12C. Class: services (v1 retained authority)

The class owns a reviewed projection of exact native service identities and
their required `loaded` or `running` state. Launchd or systemd remains the sole
lifecycle authority. Hostctl MUST NOT write a unit declaration or load, unload,
start, stop, enable, or disable a unit through this class. The separate
`supervisor` class continues to mutate only units that invoke hostctl itself.

The independent services prescription names one manager (`launchd_user` or
`systemd_user`), exact unit references, conjunctive expectations, and a current
coverage floor. Unit names are data; prescriptions cannot name executable hooks.
Every reference MUST receive one direct authority observation. A timeout,
permission failure, unknown native state, malformed or oversized response, or
omitted reference makes the complete observation indeterminate; none becomes
absent or healthy.

The Darwin adapter uses exact `launchctl print` queries against the
per-reference `gui` or `user` domain after proving the user's bootstrap
namespace is reachable. It MUST NOT search multiple domains or treat a unit in
an unprescribed namespace as the named authority. A missing domain in a v1
prescription means `gui` solely for compatibility with evidence recorded before
domain selection existed. A launchd reference of kind `daemon` MUST name the
`system` domain, and only a daemon may. The adapter observes it with an
unprivileged exact `launchctl print system/<label>`. For every domain the
adapter parses only the top-level job block, which MUST begin with
`<target> = {` and close at depth zero. `state` MUST appear exactly once in
that block, and `pid`, `last exit code`, `path`, `spawn type`, `type` and
`domain` at most once; values in nested blocks never count. A system daemon's
block MUST report `type = LaunchDaemon` and `domain = system`, or the
observation is indeterminate. State, activity, satisfaction and findings follow the agent
rules exactly. Hostctl MUST NOT start, stop, load or kickstart a system daemon.
Its orientation recovery argv names `sudo`, with `recovery_privilege: "root"`,
and is never executed. The `system_service_state` capability states that this
observation is unprivileged and read-only, and that it does not verify the
daemon's plist or program bytes (`program_integrity_verified: false`). A
`root_owned_copy` managed-files target (§12A) carries that assurance. The
Linux adapter does not observe the system manager and declares
`system_service_state` unavailable; a `systemd_user` reference MUST NOT select
a domain. The Linux adapter uses exact `systemctl --user show`
queries after proving the user manager is reachable. Both report no network
access, no prompt risk, and no mutation. `status` and `inventory` are read-only;
`doctor` refuses on absence, an unmet loaded/running expectation, or an unmet
`min_satisfied` floor.

Process or unit state MUST NOT be presented as application readiness. An
optional prescription may name one application-owned receipt by absolute path,
a maximum age, and optional identity or revision expectations. The receipt
schema is `hostctl.application_readiness/v1`. Hostctl reads that bounded
regular file and compares the claimed pid with the kernel start time. It does
not execute receipt contents, follow a final-component symlink, or treat a
FIFO, directory, oversized file, malformed document, missing file, stale
timestamp, future timestamp, dead pid, or reused pid as ready. A fresh
`stopped` receipt whose pid has exited is stopped, not ready. Supervisor
satisfaction stays independent: a loaded wrapper can be satisfied while the
application receipt is missing. Authenticated protocol probes and external
effect checks remain outside this class. The class MUST NOT acquire a CLI
secret-delivery, templating, environment, or exec-with-secret surface.
Orientation MAY report prescribed non-secret file paths and the native
inspect and recovery argv derived from the typed unit. Recovery argv is not
executed. See `docs/design-services-class.md`.

## 13. Class: secrets (v1)

The secrets class is a reference-and-assurance contract, not a general
credential broker. Desired state names references and their required backing;
values remain in the platform authority. `hostctl` never templates a value into
a file, emits it in an envelope, places it in argv or an environment, or execs a
consumer with it. `secret_get` exists only for compiled in-process consumers and
has no CLI verb.

The independent `secrets-config` schema is version 1.0. It is not coupled to a
storage schema version. A prescription names `host_id`, validity, mandatory
access auditing, references, and `coverage.min_present`. A reference names one
of `os_keychain`, `hardware_sealed`, or `file`; its authority item; minimum
length; receipt policy (`none`, `length_only`, or `salted_digest`); verification
policy (`never` or `non_interactive`); and conjunctive assurance requirements.
No value or value-derived byte is desired state. Rotation changes the authority
and receipt, never the prescription digest.

### 13.1 Capabilities and states

Every adapter reports five capabilities with the assurance baselines in the
bundled capability contract:

- `secret_list` enumerates prescribed references and attributes only.
- `secret_presence` performs an attribute-only query that cannot prompt, never
  reads a value, and is not an access-journal event.
- `secret_verify` performs an explicit audited read-and-discard, checks the
  configured minimum and the latest receipt, and reports only typed facts.
- `secret_get` supplies a value only to a compiled in-process consumer.
- `secret_set` is attended, overwrite-gated, audited, capacity-bounded, and
  same-invocation roundtrip verified.

Presence and retrievability are distinct. The states are `present_unread`,
`retrievable_now`, `present_locked`, `absent`, and `indeterminate`. An error,
timeout, denied authority, or ambiguous probe is `indeterminate`, never
`absent`. Verification that would prompt refuses as `present_locked` /
`secret_would_prompt`; it never manufactures a human gate or hangs waiting for
one.

### 13.2 Headed and headless adapters

`secrets/darwin-keychain` uses promptless attribute queries against the login
Keychain. Value retrieval is permitted only from a local graphical, non-remote
security session and is transported from the platform authority through a
bounded anonymous pipe; the value is never a command argument. Writes use the
native Security framework so the value never enters a child process. A write
from SSH or another non-graphical session fails before Keychain mutation with
`secret_interaction_not_allowed`; "User interaction is not allowed" is a
constraint, not an error to bypass. Headed Keychain get, verify, and set remain
`degraded` because session and per-item ACLs are material constraints.

A newly created login-Keychain item begins with caller-scoped access, and an
incumbent-created item may retain that narrower policy during rotation. To meet
the adapter's declared `any_same_user_process` assurance, attended create and
overwrite inspect the live decrypt ACL, broaden it only when required, and
install it through the native framework before reporting success. An
already-correct ACL is a no-op. Installation may present one platform
authorization prompt. Denial is not retried or translated into success; an
unsuccessful create rolls back its exact new item where the authority permits,
and a refused overwrite does not replace the old value.

`secrets/linux-file-sealed` supports two honest headless shapes. `file` requires
an owner-only regular file under an owner-only directory and is permanently
`degraded`: same-user processes can read it and hardware backing is false.
`hardware_sealed` uses the platform credential authority with TPM2-only sealing
when its live probe succeeds; otherwise that backing is unavailable, never
quietly replaced by a plain file. Secret bytes enter the sealing authority on
stdin and return on a bounded anonymous pipe, never through argv or the child
environment. Both shapes are non-interactive and enforce identical write
roundtrip obligations.

### 13.3 Commands and mutation

The CLI surface is `capabilities secrets`, `secrets status`, `secrets
inventory`, `secrets doctor`, `secrets set --ref NAME --attended
[--overwrite]`, and `install check`. There is no CLI get, delete, plan, apply,
auto, template, or exec-with-environment surface.

`install check` is read-only metadata admission. It reports whether this
binary's per-reference capability projection can support each prescribed secret
backing. It MUST NOT read secret bytes, call presence or get, doctor, journal,
take a class lock, prompt, fetch or update config, or consult aggregate secrets
discovery or `native_keychain` alone. An unenrolled host, or a ready host with
no secrets prescription, is compatible. A configured but unreadable,
malformed, dirty, stale, or host-mismatched source is a refusal, not an
unenrolled host. A host with a managed source but no prescription of its own is
compatible. Absent or locked credentials do not fail this check.

The installer stages a candidate at an immutable path, runs that candidate's
`install check`, and atomically activates the candidate only after a proven
compatible result. Darwin installs a regular executable at the stable launcher
path for path-based privacy permissions. Linux activates a symlink to the
immutable candidate. `--plan` runs the same check read-only and creates nothing.
A candidate that lacks the command cannot prove compatibility and MUST NOT be
activated. There is no latest-pull or bypass flag. A refused candidate leaves
the current executable, previous-binary evidence, and every lock inode
unchanged.

`status` and `inventory` are read-only and attributes-only. `doctor` is
`local_operational_write` because references configured for non-interactive
verification append access records. `set` reads one exact non-empty value from
an inherited pipe or descriptor; a terminal input is refused. Existing items
are refused unless `--overwrite` is explicit. There is no delete verb in v1.

Every mutation and audited verification takes the pre-provisioned secrets class
lock without waiting. The installer owns that lock inode; an absent, insecure,
or held inode is a refusal. No command repairs it in passing.

### 13.4 Integrity and audit

Every adapter write path MUST read the stored value back and byte-compare it in
the same invocation. A channel whose capacity or encoding has not been verified
MUST refuse its input. `secret_write_mismatch` means the authority now holds a
value that is not trusted; success is impossible after truncation or any other
byte change.

Before get, verify, or set touches the value, hostctl durably appends an
owner-only access-intent record containing timestamp, reference, capability,
command, request id, and no content. Failure of that append prevents the
access. It appends the outcome afterward; outcome failure is loud. Presence is
not journaled. Receipts record only length or an optional salted digest. The
salted-digest brute-force risk for low-entropy values is why `length_only`
exists and why an incumbent-written item may begin with `none` until rotated.

The value type has no exported serializable fields and redacts every formatter.
Buffers are best-effort zeroed after use; a garbage-collected runtime cannot
prove every transient copy was erased, so the never-serialized and
never-persisted boundary is the load-bearing guarantee.

### 13.5 Graduation and cutover

The interface was derived from one headed incumbent plus independent headless
platform authorities, rather than pretending a second incumbent exists. Both
adapters and their conformance fixtures land together. No class cutover occurs
until a recipe committed before the run produces a real-host comparison bundle
covering names, attribute-only presence, prompt behavior, verified reads,
output hygiene, the measured truncation boundary, and an independent native
consumer read where a hostctl-written access policy claims one is possible.
Cutover is reversible and class-by-class. The incumbent remains installed and
re-enableable during the ownership window.

An outside consumer reads its platform credential authority directly; it does
not obtain a value from hostctl. On Darwin, an attended rotation MAY install an
item policy that permits a same-user background process to read the login
Keychain without interaction, but that boundary is graduated only by a recorded
exact-byte comparison in the Background supervisor domain. Existing items do
not inherit that assurance. Until each required item has been rotated and its
consumer has passed the recorded check, its incumbent loader or rollback bridge
remains in place. Hostctl still has no external loader, broker, template, or
exec-with-environment surface.

Per-item assurance distinguishes current observation from post-write
guarantees. An incumbent-created Keychain item whose decrypt ACL has not been
verified reports `access_control` with an `unknown` basis even when the adapter
can install a stronger policy. `secret_set` evaluates requirements against the
adapter's post-write assurance; after a successful roundtrip it records those
non-secret constraints in the durable receipt. Later inventory and doctor may
overlay only that recorded strong assurance. Presence alone never upgrades an
existing item's ACL claim.

## 14. Open questions

1. **Publishing recorded evidence.** *Resolved for the tree and for the
   history; the scan below binds publication.* Comparison bundles are
   deliberately raw — real command lines, real absolute paths, real incumbent
   tool names — because that rawness is what makes their digests independently
   checkable by someone who was not present. Redaction would weaken that, so
   real-host evidence is not redacted, and none is added to this repository's
   tree: each new bundle, the recipe it was recorded from and its raw sidecar
   live in the host owner's private config repository, next to the
   prescriptions they exercised. Recordings made before this rule remain in
   this repository's history, and the paragraphs below say on what condition
   that history is published. The
   evidence requirement is unchanged. No class claims parity with an incumbent
   or platform authority without such a bundle, recorded with this repository's
   public tooling (`make bundle`) from a recipe committed before the run, and
   re-verified with the same checker (`make check-bundles BUNDLES=<dir>`). This
   repository carries that tooling and one synthetic worked example recorded at
   role paths in a disposable container, so the rule stays demonstrable and its
   tests stay meaningful with no real host's layout in the tree.

   Removing the recordings from the tree does not remove them from history.
   Commits before the removal still hold them, with one host's names, paths
   and command lines, and some early recordings captured credentials in
   process listings. The owner decided on 2026-12-10 to publish this
   repository with its history rather than start a new one: every captured
   credential was revoked, each was offered to its issuing service that day
   and refused, and what remains is layout, not access.

   That decision rests on a scan, not on memory. Before the repository is first
   made public, every commit reachable from every ref that becomes public MUST
   be scanned (`make check-publishable`, in a clone that holds every branch,
   tag and pull-request ref), and the scan MUST pass. A finding that is not a
   live credential (a revoked key, a test fixture, a scanner's own sample) is
   recorded in `scripts/history-exceptions.txt` with its reason, and an entry
   without one is refused. An exception names one rule, one path and the digest
   of one line, so a different value at that path, or the same line elsewhere,
   is still a finding; commit and tag messages have no exceptions. A credential
   that is still live MUST be revoked before publication, and a history that
   holds one that cannot be revoked MUST NOT be published: the public copy then
   starts from a commit without it.

   This repository's history is the only copy of the recordings. Any
   recording still relied on as evidence MUST be copied into the private
   config repository, and re-verified there with `make check-bundles
   BUNDLES=<dir>`, before this history is rewritten or the repository is
   deleted.

2. **Protection provenance on cutover.** §11 states the two compatible shapes —
   a `protect` verb that writes a marker carrying reason and owner, or a
   migration that materialises incumbent registry entries as markers and refuses
   on any it cannot place. Choosing neither is not an option, because the default
   behaviour of a cutover that ignores an incumbent registry is to silently drop
   deliberate human protections.

3. **`network_reads` in the command contract.** §10.4 requires an
   external-fact gate to be evaluated only by commands whose contract declares
   the network read, and §11.2 depends on that. The command contract has no
   such declaration today. Its shape — per command, or per class per command —
   and its CI enforcement belong to the contract table rather than to a class
   design.

4. **Timing of storage schema v3.** §11.4 states why the major is required and
   what it pays down. When it ships, and whether the `sub_actions` migration
   machinery lands with it or ahead of it, is unresolved.

5. **Whether `gate_indeterminate_saturation` generalises.** It is specified in
   §11.1 as a rule for one candidate kind. It plausibly belongs in §7 as a rule
   for any class declaring external gates. It is proposed narrowly to avoid
   amending §7 from a class design; the generalisation should be decided
   deliberately.

6. **Where authorised decisions reach next.** §1 and §11.6 admit a decider's
   answer wherever hostctl refuses only because it cannot judge. The binary
   implements that for retained recoveries. The cases this document names as
   admissible but not yet implemented: unattended action on a `review` class's
   candidates under a per-candidate, state-bound, authority-carried answer
   (§5, §11); a decider path for work not shown concluded, after preservation
   (§11.5); attended file apply of a fresh bounded-progress batch (§6.1); and a
   prescribable freshness bound for review acknowledgements (§11). Each is an
   additive mechanism under §11.6 and a change to a named code gate, never a
   relaxation of a gate in place.

7. **A file exchange for judgment's model step.** Retained-recovery review has
   a tool-neutral file authority (§11.6); judgment's model step does not. It
   reaches any model through the agent supervisor's selector, or runs none
   (`adapter: host`). An asynchronous request/response exchange for judgment
   would need a second publication path through per-batch cursors,
   output-limit splitting, the one-shot retry of omitted or stale rows and
   batch-failing reconcile rules (§11.5). Whether that is worth it, and how a
   partial response is published, is undecided.

Resolved, recorded here so a reversal or a decision is visible rather than
silent:

- *Prescription expressiveness* — formerly the load-bearing open question here:
  how much policy a prescription may state before it is a programming language
  with a JSON syntax, and how little before every new host shape is a Go
  change. **Resolved by §10**: a closed, conjunctive gate vocabulary shipped by
  the binary plus typed parameters to compiled handlers, with no executable
  escape hatch. `docs/schema-gaps.md` and the later pull-request-state gap are
  the evidence the decision was made against; §10.6 records the rejected
  alternatives.

- *Language.* Go, matching the surrounding tools and the "Go for the trusted
  kernel" decision, at the cost of slower iteration than a scripting language.
  The zero-third-party-dependency rule is what makes that choice auditable.
  Recorded as resolved because nothing remains open about it.

- *Does `hostctl` own scheduling, or only describe and verify it?* The earlier
  draft answered "describes and verifies; the host's own supervisor remains the
  authority". That is now **superseded**: `hostctl` owns the units that invoke
  `hostctl`, and only those, as a scheduled one-shot (§12). The earlier answer
  was right about the danger — a tool that rewrites arbitrary units is a
  configuration-management system — and wrong about the remedy, which is an
  ownership boundary rather than abstinence.


## Agent lifecycle extension (2026-09-04)

The command-contract table and bundled result schemas add `workspace.status`,
`workspace.acquire`, `workspace.renew`, `workspace.release`, and `secrets.resolve`.
The operational details and migration requirements are specified in
[Agent host lifecycle](docs/agent-host-lifecycle.md) and
[Claims coordination](docs/claims-authority-contract.md#coordinated-admission-and-reclamation).
This extension is an implementation candidate: compatibility/regression evidence
is recorded separately from the native comparison evidence required by §3. It
must not be represented as an accepted live-platform parity result.

Desired state remains in the reviewed host configuration repository. Workspace
ownership and maintenance outcomes are local operational ledgers, not a second
desired-state store. Read-only commands never initialize these ledgers. Workspace
admission and reclaim share the existing storage lock. Expiry never releases
ownership; explicit release starts retention without deleting data. Reservations
are cooperative accounting, with `hard_quota:false`; they do not constrain arbitrary
writes. Same-user caller IDs and attendance flags are not authenticated approvals:
they are not attributable in §11.6's sense, because the request names itself.

Destructive external-claim admission requires the exact held lock-inode attestation,
in addition to existing freshness and coverage checks. This supersedes any reading
of §11.3 that a fresh observation alone permits concurrent reclamation. Candidate
atomicity and all existing destructive safety gates remain in force.

Secret metadata resolution never reads a value. It returns provider-native selectors
and explicitly declares that native consumption bypasses hostctl access journaling.
The default write policy remains attended; an exact file/sealed reference may allow
unattended creation only while absent. Atomic publication cannot clobber a racing
writer. Replacement remains explicit. No new secret vault or recovery authority
is introduced. In-process bounded reads do not automatically bound an external
native consumer's I/O.

Unscoped storage auto persists started/completed maintenance evidence under its
lock. Doctor distinguishes unavailable, unfinished, stale, blocked, failed,
partial, no-progress and healthy states; installed supervisor state alone is not
maintenance success. Current freshness is 26 hours. Bounds on subprocess output,
time and directory measurement fail closed, but no universal hard wall-clock or
kernel-I/O-preemption guarantee is made.

A bounded-progress `partial` run with at least one applied action and a positive
observed free-space delta is healthy for maintenance scheduling while its known
backlog remains. It stays visibly `partial` and retains the backlog evidence;
only a partial run without observed progress reaches the no-progress health gate.

### Explicit headless file backing on Darwin

Darwin supports an explicit `file` prescription through the same bounded POSIX
store used by the headless Linux adapter. Native Keychain session restrictions
remain unchanged. No backing substitution is permitted; `hardware_sealed` is
unsupported on Darwin. Aggregate capabilities scope their claims to files,
while reference resolution admits only the selected backing's capabilities.
Install admission uses that per-reference projection, never aggregate discovery.
Plain files claim same-account access and volume-dependent encryption only.
Existing absent-only publication, ownership/mode checks, audited access,
roundtrip verification and explicit overwrite requirements apply unchanged.

`supervisor.resource_priority` optionally selects `background` (the default)
or `normal` for hostctl's own scheduled process. Omission preserves previously
derived artifact bytes. `normal` maps to launchd `ProcessType=Standard` with
`LowPriorityIO=false`, and to systemd `Nice=0`,
`IOSchedulingClass=best-effort`, `IOSchedulingPriority=4`. Background preserves
launchd Background/low-priority I/O and systemd nice 10/idle I/O. The operator
may select normal when background throttling prevents maintenance from keeping
pace with producers. Neither setting guarantees bandwidth or a completion
deadline; the native supervisor and kernel retain scheduling authority. The
option changes no candidate safety gate, cleanup budget or other service.
Invalid types, null and unknown values are configuration errors (exit 4).

For an exact generated directory, the apply adapter may prove its whole contents
without emitting an ignored-filename transcript: the tracked set and the
unignored/untracked set must both be empty, and the bounded shallow
credential inspection defined above must pass. This is a conjunction, not an inference from an
empty ignored listing. Non-generated parent targets establish the allowlist from
compact ignored entries. Output overflow, incomplete required inspection,
ambiguous Git results, and credential markers within the declared probe scope
still refuse mutation. The capability reports the depth and bundle exemption.

Whole-worktree `worktree_reclaim` with `age.source: self` evaluates age from the
candidate directory's own mtime, without inspecting descendant mtimes or ctime.
Candidate size at this admission stage is the directory inode's apparent size,
a lower bound, not a recursively measured reclaim estimate. Plan and apply retain
their bounded directory-unit accounting; entry-count overflow remains accounting
incompleteness and does not veto deletion. With any other `age.source` the age
of a whole worktree comes from a walk of its contents, and that walk MUST reach
every entry (§11.0): a worktree with more than 5,000,000 entries is withheld
as indeterminate in planning and refused at apply. Registered linked worktrees
still use
`git worktree remove --` without force. Verified unregistered leftovers bypass
origin containment and use one directory-unit removal; all other gates remain.

### Storage operational receipt reads

Eligible `storage auto` invocations publish a separate latest-attempt admission
receipt after ready-config and required-claim gates, before attempting the
storage lock. This bounded evidence distinguishes a lock refusal from no
observed invocation; it is not execution health or a history of every attempt.
Writers serialize only the short admission transaction under a distinct bounded
receipt lock and release it before acquiring the unchanged storage lock. They
never replace or synthesize the storage lock. Newer attempts supersede older
ones; an older completion cannot overwrite a newer attempt. Until terminal
publication, `attempted` does not establish whether storage admission succeeded;
correlate the execution receipt by request identity. Recording failure refuses
cleanup before mutation, or reports incomplete evidence after mutation.
Read-only activity neither acquires this lock nor creates receipt directories.
Invalid config, ineligible classes and missing claim gates remain outside this
admission receipt's explicitly reported coverage. Dry-run does not publish it.

`hostctl storage activity [--class NAME]` is a read-only, bounded inspection of
atomically published automatic-maintenance receipts. It does not acquire the
storage lock, probe capacity, traverse candidates, or verify process liveness.
An unfinished receipt means running **or** interrupted; it never authorizes a
retry or reclamation. Each row is read independently and the response is not a
cross-scope transaction. Missing or corrupt receipts remain unavailable or
indeterminate. Exit 0 means inspection returned, not that maintenance is healthy.
Unknown explicitly selected classes exit 4. At most 128 auto-class rows plus
the whole-host row are returned; omitted classes set the envelope limit and
remain selectable explicitly. Config digest correspondence is reported separately
from historical health; a different digest does not prove policy incompatibility.

Automatic runs publish observe/evaluate/plan/apply phase boundaries and a final
completion under their existing storage lock. Phase timestamps are durable
observations, not heartbeats. Scoped runs write separate class-hashed receipts
and cannot refresh the whole-host receipt. All receipt reads use the same bounded
owner-only file validation on native macOS and headless Linux. Existing locked
storage status, inventory and deep doctor retain their consistency contract.

Maintenance receipts retain execution counts, skipped-gate reason counts and
error codes independently of the numeric exit. Health reports completion,
observed physical progress, execution faults and safety retention separately.
A fresh partial run can reset its failure streak only with known backlog,
observed reclaim, a verified summary with no failed or uncertain actions, and
only recognized safety retention or bounded-apply codes. Unknown evidence,
unknown gates and other errors remain non-healthy. Historical receipts without
these details cannot prove fault-free partial progress. Exit 3 remains partial;
partial progress never updates the last-success timestamp.

Directory-unit sizing and whole-worktree safety traversals permit up to five
million descendants per walk, with the existing hard depth limit and caller's
cooperative deadline. Traversal streams bounded directory batches rather than
retaining all entries. Per-entry action expansion and diagnostic census retain
their smaller independent bounds. Generated dependency descendants pruned by the
ignored-content policy are outside that probe's required scope and do not consume
its entry budget; no required safety scope may return success after overflow,
I/O error or deadline expiry. Retained-recovery marker detection still walks the
complete tree and fails closed, including inside generated stores.

Directory-unit admission requires complete apparent-byte sizing. An entry-limit
overflow defers the whole candidate as `candidate_measurement_overflow`; a measured
lower bound must never be charged as its complete size under `max_bytes_gib`.
A measurement that exhausts its own budget is the same unknown size and is
deferred the same way. Each directory unit gets at most 60 seconds, or half
the remaining planning time if that is less. Ranking measurements together
spend at most a third of it, and a candidate too slow to rank keeps its
evaluation's lower bound for ordering. One slow tree therefore defers itself
and never fails the plan for every sibling. Only the planning deadline itself
remains a whole-plan failure.
Measurement overflow does not prevent promotion of a bounded batch containing
complete smaller siblings. Its reason remains in batch stop reasons, per-class
`deferred_reasons` counts and maintenance receipt gate counts. This is bounded
budget deferral, distinct from `candidate_exceeds_limit`, which still refuses
promotion for candidates that cannot fit the configured action budget.
This tightens the earlier directory-unit partial-sizing behavior. Ranking may
use a partial size because it grants no removal authority. Apply-time accounting
may use a partial count after entry overflow without vetoing an already admitted
removal: the action receipt sets `measurement_estimated:true` and its reason and
durable journal detail label `measured_bytes` as an estimated lower bound.
Apply and auto summaries expose `estimated_measurements`, counting applied
estimated actions; a positive count labels `measured_reclaimed_bytes` as a lower
bound. Divergence and ineffective-reclaim details carry this count too. A
lower-bound divergence warning explicitly names that basis and is emitted only
when the lower bound exceeds observed reclaim beyond tolerance, never merely
because observed reclaim exceeds the lower bound. The accounting estimate
never replaces the complete plan byte charge. Accounting I/O errors,
depth overflow and deadline expiry retain their explicit skip behavior. Every
final identity, liveness, content, credential and preservation gate still runs
immediately before mutation; inability to finish retains the candidate for a
fresh run. These traversal rules apply on headed macOS and headless Linux.

Discovery budget failures identify phase, limit kind, configured limit,
consumed count, traversal unit and exact stopped path, with `complete:false`.
An entry count includes the first entry refused beyond the limit. The stopped
path is a cumulative traversal boundary, not a measurement of that subtree.
Root reports distinguish completed discovery from partial or absent observation.
Excluded-entry counts cover only visited entries; pruned descendants are not
measured and cannot be represented as zero bytes or complete exclusion coverage.
These diagnostics perform no second walk and do not change eligibility or caps.

`help` accepts the words of any command, or any leading part of one, including
command families such as `help config source`. `help --topic config.source`
selects the same family. Conflicting topic forms fail parsing. `help --json`
lists the command names; with a topic it prints that topic's contract entries,
and with `--all` the whole catalog. Help never performs the command it describes.

`version` prints the version, target and short revision. `version --verbose` and
install-admission results expose build revision and tracked-source
modification state when stamped by the release build or Go build information.
Unknown provenance stays unknown; the current checkout is never substituted for
compiled identity. The artifact digest observes the regular file at the reported
executable path, with a 64 MiB limit and explicit unavailability reasons. It does
not attest loaded memory, signature validity or trust. The envelope separately
identifies the effective prescription. The existing installer's `--check` mode
runs the candidate's metadata-only admission and emits its structured result
before provisioning or activation. It preserves native installation authority.

`storage census --class NAME` is an explicit read-only diagnostic walk, never a
status prerequisite. It counts visited descendants by first-level subtree under
the prescribed root depth and exclusions, with no candidate safety verdict or
reclaim estimate. Each root has the existing entry budget; the command has a
30-second cooperative deadline and 128-root limit. Up to 64 named buckets are
reported per root; excess entries are counted explicitly as unbucketed. Missing
or partial observations return exit 3 with incomplete coverage and error/budget
evidence. Pruned descendants are not counted. Neither a partial count nor an
exclusion grants cleanup permission. No class lock or storage-adapter probe is
needed; native filesystem changes can still invalidate this diagnostic snapshot.

Deferred actions caused solely by a known apply budget carry the existing
`apply_budget_limited` reason. Receipt retention distinguishes budget deferral,
safety retention and their combination. Missing or null outcome-detail members
are invalid evidence; they cannot be decoded as zero failures.

### Resumable unattended reclaim, cleanup goal and target headroom

`headroom.target_free_gib` remains the storage SLO/paging threshold. It is
optional, bounded to 8388607 GiB, and when nonzero exceeds
`critical_free_gib`; its existing relationship to warning thresholds is unchanged.
`headroom.goal_free_gib` is an optional cleanup goal, with the same numeric bound,
and MUST be at least `target_free_gib`. Omission defaults the goal to the target;
an effective zero disables threshold-based cleanup cadence. Explicit null is
invalid. Cross-field goal/target ordering is enforced by Go config lint and
recorded as a known JSON Schema limitation.

At or above the effective goal, automatic runs skip class evaluation and emit a
complete digested plan with no evaluated policy classes, actions or class counts.
Eligibility remains `not_evaluated`, and backlog coverage remains unknown; this
is not evidence of an empty matched set. Only an action-free plan may name zero
policy classes. Admission and execution receipts are still recorded under the
usual locks. An explicit class is checked for existence and automatic eligibility
before this no-op. Evaluation cursors are preserved for a later below-goal tick. A successful
completion with verified free space at goal clears an obsolete no-progress
streak without claiming backlog coverage; below-goal and failed completions
retain the existing no-progress brake.

Between target and goal, cleanup uses the existing normal-pressure age gates
and `automatic.max_items`/`automatic.max_bytes_gib` limits. The goal neither
changes pressure tier nor expands per-tick budgets. Under target, the existing
automatic byte ceiling remains the larger of `automatic.max_bytes_gib` and the
observed **target** deficit. Item limits, final gates, and candidate atomicity
still apply. The prescribed critical threshold alone selects critical age policy.

Unattended candidate-local evaluation uses a persisted rotating order without
a fixed path-count cutoff. Pinned, live and otherwise ineligible entries cannot
consume an item window ahead of reclaimable entries; the phase deadline remains
the evaluation bound. Largest-first planning ranks all admitted candidates.
The class pool also rotates from its persisted last
started class, so a whole-run deadline cannot starve later classes behind an
expensive prefix. Tracked-state prefetch gets at most a third of a class budget,
reserving time for candidate gates. Starting a prefetch advances scheduling even
if that probe times out; cancelled probe results never authorize admission. The cursor advances past started candidates, including
ones whose probes time out, rather than past jobs never started. It wraps, is
invalidated by a config digest change, and contains names, never gate verdicts.
Retention policies and retained-candidate sub-actions continue to require their
complete set evaluation. Deferred evaluation is explicit in envelope limits and
withheld reasons and cannot establish whole-host backlog completeness.

Unattended discovery uses an operational directory queue, with at most a
third of each class deadline divided across its roots. Discovery reads markers;
registry and preservation checks remain fresh candidate/final gates. An unfinished
queue is persisted, is not plannable, and resumes on the next invocation. A
completed scan starts anew on the following invocation. This queue is scheduling
evidence and is not a desired-state store. Bounded and staged-artifact discovery
use the same queue with their existing selectors, exclusions, depth limits, and
pruning policies. Non-directory children are selected directly from the directory
reader's name and type; they MUST NOT be queued or re-statted merely for discovery.
Metadata-dependent selection and safety gates still read live metadata. A directory
and its inline children commit atomically; interruption leaves the directory pending,
without committing partial found names or exclusion counts. Worktree attribution is
retained only for pending directories and found candidates, never processed entries.

The cursor's version 2 discovery payload is compact JSON compressed with gzip, split
into parts of at most 1 MiB before base64 encoding. Expanded JSON is bounded at
128 MiB and compressed bytes at 32 MiB. Exceeding a bound refuses checkpoint
publication or resume; no name is silently dropped. Owner-only part reads, gzip
integrity, manifest sizes, duplicate-member rejection and unknown-field rejection
are required. Parts are published before the atomic manifest; failure preserves
the previous complete checkpoint. Valid legacy payloads are discarded once and
reported as `discarded_legacy`, restarting discovery rather than promoting file
frontiers to the new format. Malformed or incomplete legacy state fails closed.
Automatic output exposes `discovery_checkpoint` with format, actual JSON and stored
bytes, both limits and the legacy-discard indicator. This describes scheduling names,
never safety evidence; no exit code or permission is added.

Operational timing is projected explicitly for CLI reporting; the core evaluation
and evidence serialization remains deterministic and excludes live timings.
Class reports and automatic eligibility expose `evaluation_started_at`,
`evaluation_ended_at`, `evaluation_duration_seconds`, `discovery_duration_seconds`,
`discovery_entries_visited` and `discovery_directories_visited`. These measure this
invocation, including failures, rather than cumulative resumed work. Non-evaluated
classes omit timing fields. Evaluation time includes the earliest dependent shared
group's execution through completion of class gates without consuming its private
gate deadline. Discovery time sums that class's root scans, including shared group
time once per root declaration. Entry counts include inspected queue entries and
inline non-directory children; directory counts include directory transactions.
Repeated probes on retry count again. Shared physical work appears on every member
and MUST NOT be summed across members. Shared root reports additionally expose
`discovery_directories_processed` (committed transactions) and
`discovery_pending_directories` (the remaining frontier). Envelope `limits.reason`
distinguishes whole-run evaluation exhaustion from class discovery exhaustion and
other class evaluation or candidate-window limits.

Within one scheduled invocation, staged-artifact classes MUST share one traversal
for an identical root path, worktree marker, and worktree maximum depth.
Different markers or worktree depth limits MUST NOT share. Root-level name,
glob, and marker exclusions remain per class in both phases; differing exclusions
MUST NOT prevent sharing. Identical exclusion sets share one live exclusion probe
per item. A class excluded from a subtree drops out only for that subtree, and
only classes that pass exclusions, depth and directory checks and match the
worktree marker enter phase two for that worktree. Phase two shares filesystem
traversal only: each class retains its own artifact names, artifact depth,
seeding exclusions, pruning and selection.
A class that prunes a subtree MUST NOT see its descendants merely because another
class needs them; traversal stops only when no participating class needs that
subtree. Candidate names and enclosing-worktree attribution MUST equal solo
discovery. Entry type, minimum size, age, gates, verdicts and candidate-atomic
planning remain per class. This does not relax cross-class root-overlap validation.

Shared discovery runs within the whole-run deadline, concurrently with independent
class evaluations. Each group occupies one class worker slot; member classes
become runnable only after every group they depend on finishes. Waiting MUST NOT
consume a class worker slot or a member's private evaluation deadline. The judgment
publisher uses this same discovery pool before sequential evidence publication.
The configured group budget is the sum of each participant's usual allowance: class evaluation timeout divided by three and by that class's
root count. Each class then retains its private evaluation deadline for gates;
sharing MUST NOT consume one class's gate deadline while it waits for the group.
Per-class root reports expose `discovery_group_id` and
`discovery_budget_seconds` (the configured sum, which the whole-run deadline may
shorten), and `discovery_readers`. Optional `automatic.shared_discovery_readers`
(1 through 16, default 4) bounds concurrent directory transactions within each
shared group independently of the class worker pool. Automatic eligibility output
includes these root reports even when all participating classes complete. No new status or exit code is introduced.
A shared deadline failure MUST report `discovery: deadline_exhausted` for every
participant, expose no partial candidates, and retain the unfinished queue.

The versioned shared checkpoint key binds the root and phase-one parameters,
and the sorted set of participating class names and selector digests. It also
binds each complete class prescription, conservatively invalidating changes to
root exclusions, age, pins, other policy and budgets as well as traversal
selectors. Repeated root declarations with differing policies retain independent
participant identities and results within the group. Changed membership or
selectors MUST discard the old queue and start anew. Pending subtrees retain the
set of classes that have not pruned them; malformed shared state fails closed. Directory progress commits atomically so a failed directory
read cannot duplicate candidates on retry. Readers produce private transactions;
a single coordinator commits completed directories in queue order, including all
names, attribution, exclusions and newly pending children together. On interruption,
uncommitted entries remain pending and every reader joins before state persistence.
Completed names are sorted before publication, independently of reader completion
order. The reader count does not change checkpoint identity or traversal policy.
Completed group results exist only for the current invocation; the next invocation scans anew. Neither completed
nor partial scheduling names authorize a gate or a deletion. The implementation
uses the same directory-only, no-follow traversal on macOS and headless Linux.

Automatic cursor writes hold the existing storage lock;
the non-destructive judge uses the short admission-receipt lock for cursor I/O.
Discovery checkpoints split scheduling names into owner-only parts below the
unchanged 4 MiB state-file limit. Parts are durable before their manifest is
atomically published; an interrupted write leaves the previous checkpoint
readable. Missing or malformed referenced parts refuse admission.

The judge performs a discovery-only evaluation before its independent host
collector, without repeating admission preservation or ignored-content probes.
Fresh carried decisions require unchanged local state to skip re-judging and preserve
their original expiry. Host verdicts for contained/delivered work and exact-head
merged-PR proof do not consume model slots. Host collection has a seven-minute
phase budget, 45 seconds per candidate, and a separate two-minute publication
budget. Completed host observations survive a later collection timeout. Missing
or ambiguous observations remain closed to admission.
Model prompts contain at most four candidates and 64 KiB of encoded evidence
(unless a single candidate exceeds that input size). Each transcript retains
the 4 MiB output bound; output overflow halves only the unfinished batch down
to individual candidates. Every completed sub-batch is durably published with
verified model provenance. A partial checkpoint advances the cursor only through
completed model work; interruption cannot skip unpublished model candidates. Later transport/output failure retains those rows
and reports partial progress (exit 3); no completed verdict is re-attested as a
host decision. Missing, malformed and substituted output remains fail-closed.

The CLI repeats automatic ticks serially while below the effective goal only when the last
tick verified increased free bytes and applied at least one action, with no
uncertain mutation. Each tick finishes and releases the same storage lock before
the next acquires it and recomputes all gates. No progress or refusal stops the
cleanup loop. At or above goal the next action is `hourly`; the prescribed
supervisor cadence remains unchanged.
An expired-only, unmutated automatic plan may trigger one fresh invocation; its
artifact is never renewed. Every other refusal stops. A storage lock still held
when that bounded wait ends yields exit 0, `outcome: skipped`, `reason: already
running`, `limits.limited` with reason `storage_lock_wait_deadline`, a
`storage_auto_lock_contended` warning, and `lock_wait` evidence (time waited,
deadline, attempts, holder mode from one non-blocking shared probe, and holder
identity always `unknown`: flock exposes none and hostctl never guesses one).
Its admission receipt completes as `skipped` with code
`storage_auto_lock_contended`. The receipt's on-disk shape is unchanged, so a
rolled-back release still decodes it; a present receipt this build cannot decode
is replaced as no readable latest evidence, while I/O, ownership and permission
faults stay fatal. Contention is aggregated per scope in a sibling lock-skip
streak file, written only under the short admission lock and independent of
which attempt owns the latest receipt: an attempt that acquires the storage lock
resets `consecutive_lock_skips` and sets `last_admitted_at` at that moment, before
any cleanup (failure to record it refuses with exit 5); a contention skip
increments it, records its `lock_wait`, and is not counted when an admission was
recorded at or after that skip's own attempt began. Interruptions and other
refusals leave it unchanged; an undecodable streak is replaced and marked
`replaced_unreadable_at`. Observers (`storage activity`) see the streak overlaid
on the admission row. A skip cannot refresh the maintenance execution receipt,
so it never refreshes freshness or clears begun-but-unfinished evidence. Storage
doctor reports `storage_auto_lock_starved` once the unscoped streak reaches
three: critical while an unattended unit is prescribed and the newest skip is
inside the freshness window, information otherwise; a present but unreadable
streak is the warning `storage_auto_lock_streak_unreadable`. A missing admitted
run within the freshness window remains `storage_maintenance_unhealthy`. A
signal during the wait exits 5 with `storage_lock_wait_interrupted` and a
`refused` admission.

Each automatic invocation appends a durable loop-standard JSONL receipt
alongside its scoped maintenance receipt (`<receipt>.receipts.jsonl`). It records
both `target_free_bytes` (SLO) and effective `goal_free_bytes` (cleanup),
including numeric zero on every ready-config path, even an already-running
lock skip or early refusal. Without a ready prescription these members are
explicit null, never omitted. It also records
free bytes before/after (null if not observed), observed reclaimed bytes, applied
items, numeric exit, outcome, next action, and per-class eligibility counts.
Eligibility counts group the full withheld set by stable blocking reason, with
the top twenty reasons and an explicit remainder, independently of evidence
sampling. Claim blockers distinguish a positive `active_claim_claimed` verdict
from `active_claim_indeterminate` or the specific authority failure code, such
as `active_claim_document_stale`. `eligible` remains the count passing evaluation
before planning; `blocking_reasons` also counts eligible candidates deferred by
planning, under `max_action_items`, `max_action_bytes`,
`candidate_exceeds_limit`, or `candidate_measurement_overflow`, separately from
safety refusals. These counts describe evaluation and planning, not successful
removals; per-action results describe execution. Unknown or unfinished
evaluation is explicit. Configuration and eligibility refusals carry unknown
capacity and cannot create execution freshness. Native maintenance completions also carry measured capacity
and next action. Scoped receipts never refresh
whole-host freshness. The `storage_slo_met` receipt metric requires configured
target headroom, a successful whole-scope run within two hours, and no more than
two consecutive failed/refused runs. Unknown measurements fail that SLO. An
external monitor must detect absent/old receipts independently of this process;
formerly green receipts cannot suppress a prescribed health-SLO page.

Preview has a two-minute total deadline, reserving half for evaluation and half
for predicted verdicts. It streams discovery events and completed rows on stderr,
ahead of any error line; stdout remains one final envelope. Partial evaluation sets `limits.limited` and
undecided matched paths remain withheld. Preview creates no cursor, fetch, ledger,
or other filesystem mutation. Kernel filesystem I/O retains the platform's
cooperative deadline limitations.

On Darwin, the installer re-bootstraps enrolled user launchd units bearing the
hostctl derivation marker and exact installed binary path. It never adopts an
incumbent or overrides a disabled unit. An owned, marked plist remains its
enrollment record when launchd has no loaded unit, including after interrupted
bootout. Installation bootstraps that unit directly and retries a transient
bootstrap failure once, so an idempotent retry can recover it. It takes the existing storage lock
before reload and refuses active jobs. A verification kickstart of storage-auto
therefore waits, bounded, while the installer holds that lock; it runs once the
installer releases it, or records a contention skip at its deadline. `launchctl print` must show
a running process or a completed successful spawn, with no spawn/LWCR failure,
before installation reports success. Failure is loud; an idempotent retry also
performs this verification. System-owned units still require their incumbent
administrative installation authority.
