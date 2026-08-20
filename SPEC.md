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
design failure. So is a prescription that has grown into a program. §13 records
the open question of exactly where that line falls.

## 2. Non-goals and the scope hard-stop

`hostctl` MUST NOT:

- act on more than one host per invocation,
- express ordering or dependencies between classes,
- template, loop, or conditionally compose its own configuration,
- observe or report on a fleet.

**Hard-stop rule.** The day a real requirement needs cross-class ordering,
`when:`/`depends_on`, or multi-host application, `hostctl` is being asked to be a
configuration-management system. Stop and use one. This rule exists to be
enforced, not admired; it mirrors the schema hard-stop already adopted for
`fleetctl`.

Division of labour with existing tools:

| Tool | Role | Acts? |
|---|---|---|
| `fleetctl` | observes hosts, reports drift fleet-wide | no, by design |
| `hostctl` | answers about and acts on **one** host | yes, bounded |
| `agentctl` | delegates and observes agent work | yes, on agents |
| `machine-config-<host>` | this host's desired state | data only |

`fleetctl` SHOULD consume `hostctl <class> status --output json` instead of
grepping host config files. Replacing inference with a typed read is the main reason
`hostctl` earns its existence beyond any single host.

## 3. Model

**Host.** One machine. Its canonical id is live-read from an adapter-declared OS
identity authority (for example IOPlatformUUID or `/etc/machine-id`) with an
evidence basis. It is never supplied by config or inferred from ComputerName,
hostname, GUI state, or a network lookup. If no stable authority can be verified,
factual reads report `host.id: null`; plan and apply are unavailable.

**Class.** A domain of host state with its own prescription, its own adapters,
and its own verbs. Classes are independent by construction (§2): no class may
order, gate, or depend on another.

The intended v1+ class set, in the order the plan admits them: `storage`,
`supervisor` (units this host runs, including `hostctl`'s own — §11),
`packages`, `services`, `secrets` (§12), `runtimes` (locally served models and
their pinned artifacts), `containers`, `machines` (local virtual machines), and
`network`. Naming a class here is intent, not a promise of an interface: a class
is specified only once **two independent implementations exist to derive its
interface from**. An interface derived from a single implementation is that
implementation's shape wearing a costume, and the cost of discovering this after
adoption is a schema that cannot be changed.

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
Global read-only commands: `context`, `capabilities`, `schema`, `version`.

| Verb | Mutates | Meaning |
|---|---|---|
| `status` | no | what is true on this host now |
| `plan` | no | what `apply` would do, frozen and addressable |
| `apply` | yes | execute a specific, fresh, frozen plan |
| `auto` | yes | the unattended one-shot: plan and apply in one process (§11) |
| `doctor` | no | assert host and prescription agree (§7) |
| `inventory` | no | reproducibility facts for this class |
| `context` | no | paths, config repo state, host summary, human gates |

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

- `auto` MUST consider only `eligibility: auto` policy classes. A `review` class
  is never actionable unattended, whatever else is true.
- `auto` MUST refuse a truncated plan, exactly as `apply` does. A budget ceiling
  reached without a human present is a reason to do less, never to do part of
  something.
- `auto` MUST emit its plan artifact and its outcomes in the result envelope, so
  an unattended run is as auditable after the fact as an attended one.
- `auto` MUST NOT prompt, wait, or read a TTY, and MUST refuse any class whose
  human gates are unsatisfied rather than treating absence of a human as
  approval.
- An `auto` run that reclaims nothing while its prescription says it should is
  `ineffective_reclaim` and exits nonzero. Reporting success on every run while
  matching nothing is the exact failure this project exists to prevent, and it
  is most dangerous precisely where nobody is watching.

## 6. Plan and apply

A plan MUST be:

- **frozen** — a literal list of resolved targets, never a predicate re-evaluated
  at apply time,
- **addressable** — identified by a digest over its own content,
- **perishable** — invalid after `plans.max_age_minutes` (default 30),
- **bounded** — subject to per-class `automatic.max_items` and
  `automatic.max_bytes_gib`. Those ceilings apply independently to each storage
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
  would describe emptying a directory while retaining it. A target whose own
  expansion exceeds a ceiling can never be admitted, and MUST be reported with
  the distinct truncation reason `candidate_exceeds_limit` and skipped rather
  than stopping the class, so that it does not block every later target for as
  long as it exists. The permitted truncation reasons are `max_action_items`,
  `max_action_bytes`, and `candidate_exceeds_limit`.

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

A recursive reclaim is expanded at plan time into literal leaf and directory
actions in safe post-order. Every filesystem entry that a destructive syscall
may remove counts toward `limits.max_action_items`; an adapter MUST NOT pass a planned parent
path to an unbounded recursive-delete primitive. Apply never follows symlinks.
An unplanned child appearing later is left intact and causes its parent removal
to fail partial rather than being swept into the approved action.

`apply` MUST reject the whole plan before acting when its digest is wrong; its
host, class, adapter major version, or config digest differs; its timestamps are
expired or implausibly in the future; it was truncated; required capabilities
are no longer satisfactory; or the current config source is not `ready` (§9).
There is no override. A bounded but truncated plan is useful for review but is
not authorisation to mutate.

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
`skipped_gate`, `uncertain`, or `failed`. Any `failed`, `skipped_gate`, or
`uncertain` result makes the run partial; a replay can safely finish remaining
actions while the plan is fresh.

Apply maintains an owner-only operational journal, not desired state. Before a
destructive syscall it durably records the plan/action digest and `started`;
afterward it durably records the outcome and measured bytes. On restart, a
`started` action without an outcome is reported as `uncertain` and is resolved
only by the same exact-target re-check; it is never assumed applied. Journal
write or sync failure prevents the destructive syscall and is an operational
failure.

Any command that combines config with a host probe reads and hashes the config
before and after the probe. A change produces no plan and no prescription-health
claim. This detects non-hostctl edits that advisory locking cannot prevent.

Status, capabilities, plans, inventory, and doctor take a shared
per-host/per-class advisory lock; apply takes it exclusively from preflight
through its final journal record. Locks use a fixed, owner-only, pre-provisioned
runtime inode reported by `context`, work without a GUI on Darwin and Linux, and
are released by the kernel on process death. A read-only command never creates
the inode; if it is absent, consistency-sensitive commands fail and context
reports the installation defect. The default is no waiting. Lock contention or
a lock timeout is a reported refusal, including holder metadata when safely
available. This lock only coordinates hostctl; applying while an incumbent
actor can mutate the same class is forbidden unless that actor participates in
the same lock protocol.

## 7. Doctor, and the two directions of drift

`doctor` MUST check drift in both directions:

1. **Host drifted from prescription.** The ordinary case. The prescription says
   a reaper is loaded; it is not.
2. **Prescription drifted from host.** The case that actually bites. The
   prescription is running happily and no longer describes reality — a scope
   that matches nothing, a path that no longer exists, a rule whose selector has
   silently stopped selecting.

Direction 2 is the failure mode this project was created by. It cannot be
derived from "zero eligible deletions": an empty class may be healthy. Every
automatic storage class therefore MUST declare a measurable coverage contract:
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
`parent_has_file` sentinel is a prescription bug: config validation MUST reject
it. The same basename, if it still reaches evaluation, is `unselectable`: it is
visible in evidence and MUST NOT count toward `matched_candidates`. Matches that
can never pass a required sentinel must not satisfy a coverage floor.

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

An apply that reclaims nothing while headroom is below the prescribed reserve,
or whose measured reclaimed bytes materially disagree with successful action
records, is a named `ineffective_reclaim` finding and a partial failure, not a
quiet success.

## 8. Output and failure contract

Stdout contains exactly one JSON document by default, including on failure.
Diagnostics that cannot be represented because argument parsing failed go to
stderr; otherwise stderr is empty. `--output text` changes presentation, not
meaning or exit status. The normative envelope is:

```json
{"schema_version":"1.0","command":"storage.status","request_id":"...",
 "generated_at":"...","host":{"id":"..."},
 "config":{"state":"ready","source":"...","digest":"..."},
 "side_effect_class":"read_only","ok":true,"result":{},
 "warnings":[],"errors":[],"next_actions":[],
 "limits":{"limited":false,"reason":null}}
```

`warnings`, `errors`, and `next_actions` are arrays of objects with stable
`code`, human-readable `message`, and structured `details`; consumers MUST use
codes, not messages. `result` is a command-specific object or `null` on failure.
`limits.limited` is true for any item, byte, time, or probe budget that stopped
work, and says which budget was hit. Unknown fields may be ignored; missing
required fields are a schema violation. Paths and secret values are redacted
according to the command schema, never opportunistically.

`request_id` is a UUID generated in memory for the invocation, and all envelope
timestamps are UTC RFC 3339. Command schemas state which result fields may be
`null`; JSON `null`, an absent field, and an empty collection are not
interchangeable.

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

`hostctl schema` lists bundled normative JSON schemas and their digests. All
examples in this document are illustrative subsets unless labelled normative.

## 9. Configuration

One implementation, many config repos — the `agentctl` / `agentctl-config`
split.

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
  records the applied commit atomically. A clean checkout at a different commit
  is not called dirty, but it is unapplied and cannot authorise planning.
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
  exactly one of `ready`, `absent`, `malformed`, `host_mismatch`, `dirty`, or
  `stale`. `stale` means `valid_until` has passed; lack of network knowledge is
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

## 10. Class: storage (schema v2)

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

Named sentinels are composed as a fail-closed conjunction by
`require_sentinels`. `parent_has_file` rules are keyed by the candidate's exact
basename and carry `all_of` and `any_of` file sets. Exact pins are equality-only
identifiers. Retention ranks by the configured age source. Staged worktree
walking and retained-item sub-actions remain typed handler parameters because
they define algorithms rather than deletion safety. `eligibility` is `auto` or
`review`. A `review` class is evaluated for coverage and appears in doctor and
plan counts, but it is never auto-eligible: candidates that pass every other
gate are retained with reason `eligibility_review`, and the class contributes
no plan actions.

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

Non-negotiable gates for any storage handler: never remove tracked files, never
force-remove a registered worktree, never tolerate ignored content that could be
a credential, and re-verify open handles immediately before deletion. In v1,
ignored content blocks deletion unless every ignored path matches a closed,
adapter-versioned allowlist of known generated artifacts and no credential
marker or secret-pattern probe matches. The allowlist is executable behavior,
not per-host desired state. An unavailable, partial, timed-out, or
permission-denied Git, credential, or open-handle probe rejects the target.

Protection remains an existing on-disk authority. Adapters recognize configured
protect and disposable marker polarities, report their evidence, and refuse
protect-marked targets. `hostctl` MUST NOT relocate protection into config: a
marker inside a directory travels with that directory, survives a rename, and
cannot go stale relative to a registry that has forgotten the path was deleted
and recreated.

This has one unresolved consequence for replacing an incumbent. An incumbent may
hold protection in a **registry** carrying provenance a bare marker lacks — a
reason, an owner, a date. Cutting over by ignoring that registry silently drops
protections a human deliberately recorded, which is the worst possible direction
for this class to fail in. Two shapes are compatible with the rule above: a
`protect` verb that writes a marker *file* and encodes reason and owner inside
it, or a migration step that materialises every incumbent registry entry as a
marker and refuses to proceed on any entry it cannot place. §13 records the
choice; until it is made, a cutover MUST enumerate incumbent protections and
refuse rather than assume there are none.

## 11. Scheduling and self-management

`hostctl` owns the supervisor units that invoke `hostctl`, and nothing else.
This reverses the earlier draft position that it would only describe and verify
them. The reason is practical: a tool whose whole purpose is to stop
prescriptions from drifting silently cannot leave its own activation as a
hand-written unit file that no command asserts is still correct.

**Model: scheduled one-shot.** The unit invokes `hostctl <class> auto` (§5).
The process starts, acquires its locks, does bounded work, journals it, and
exits. There is no resident process, no IPC surface, no socket, and no
supervisor-of-the-supervisor. `hostctl` MUST NOT ship a long-running daemon in
this design: the lock and journal contract of §6 assumes a process whose death
releases everything it held, and a resident process would need a separate
liveness, restart, and ownership story for no capability the schedule does not
already provide.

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
be an explicit, recorded, individually approved action naming the exact unit,
never a side effect of installing or repairing `hostctl`'s own.

**Two actors must never own one class.** A cutover is ordered: record the
incumbent's candidate set, disable and verify-inactive the incumbent unit, then
enable `hostctl`'s. Between those steps the class is unmanaged, which is safe;
overlapping them is not. `hostctl` MUST refuse to enable an `auto` unit for a
class while it can still observe an enabled incumbent unit prescribed as that
class's previous authority, and reversing a cutover MUST be a supported,
recorded operation rather than a manual repair.

**Capabilities.** The `supervisor` class reports, per §4 assurance rules,
whether a unit file exists, is loaded, is running, will survive reboot, and
whether `hostctl` can write to the domain at all. A host where units cannot be
managed — no supervisor, insufficient privilege, an immutable image — reports
`unavailable` with evidence, and `hostctl` remains fully usable there as a
manually invoked tool. Self-scheduling is a capability, not a requirement.

## 12. Class: secrets (v2, sketch)

Not in v1, deliberately: its m5 implementation depends on an interactive
Keychain session that cannot run over SSH, so a first cut derived from it would
encode "a human is logged in" as an assumption. It is specified only when both a
headed and a headless adapter are written together.

Capabilities: `secret_list`, `secret_get`, `secret_set`, `secret_probe`.
`secret_set` on a headed macOS host is `degraded` with
`requires_interactive_session: true`; it MUST NOT be reported as `supported`
merely because the CLI accepts the verb.

## 13. Open questions

1. **Prescription expressiveness — the load-bearing question.** How much policy
   should a prescription be able to state before it is a programming language
   with a JSON syntax, and how little before every new host shape needs a change
   to this binary? `docs/schema-gaps.md` is the evidence: attempting to express
   one real host's five reapers found eight distinct policy shapes the v1 schema
   cannot state — inverted marker polarity between hosts, composable safety
   sentinels, three different meanings of "age", retention by rank, exact pins,
   sub-actions on items the class deliberately keeps, staged pruning discovery,
   and escalation state across runs. A ninth appeared later: gating on the state
   of a pull request in a code-hosting service. Its verdict was that nearly every
   safety-relevant policy fell through into the handler, leaving the config
   carrying roots and decoration while the real prescription lived in code —
   which defeats the thesis of §1.

   Three candidate answers, none yet chosen. **(a) Typed predicate vocabulary**:
   this binary ships primitive gates and the prescription composes them, giving
   the highest fidelity to "behaviour here, facts there" at the cost of designing
   a composition language that cannot become Turing-complete by accident. **(b)
   Closed handler set**: today's model, simplest to audit, but a new host shape
   is a code change and the gaps above are already unexpressible. **(c) Escape
   hatch**: a prescription may name an executable for exotic gates, which covers
   everything immediately and puts safety-critical policy back into unreviewed
   prose — the exact failure mode §1 describes.

   Whichever is chosen must answer: can a reviewer reading only the prescription
   tell what will be deleted and why it is safe? If not, the prescription is
   decoration.

2. **Publishing recorded evidence.** Comparison bundles are deliberately raw —
   real command lines, real absolute paths, real incumbent tool names — because
   that rawness is what makes their digests independently checkable by someone
   who was not present. Redaction weakens the evidence; publication exposes a
   private home-directory layout and the names of private tools. Options: keep
   evidence in a private sibling repository and publish only findings and
   digests; publish redacted bundles using the schema's existing `redactions`
   field and accept weaker checkability; or publish in full. This must be decided
   before the repository is made public, not after.

3. **Protection provenance on cutover.** §10 states the two compatible shapes —
   a `protect` verb that writes a marker carrying reason and owner, or a
   migration that materialises incumbent registry entries as markers and refuses
   on any it cannot place. Choosing neither is not an option, because the default
   behaviour of a cutover that ignores an incumbent registry is to silently drop
   deliberate human protections.

4. **Language.** Go matches the surrounding tools and the "Go for the trusted
   kernel" decision, at the cost of slower iteration than a scripting language.
   Draft assumes Go, and the zero-third-party-dependency rule is what makes that
   choice auditable.

Resolved, recorded here so the reversal is visible rather than silent:

- *Does `hostctl` own scheduling, or only describe and verify it?* The earlier
  draft answered "describes and verifies; the host's own supervisor remains the
  authority". That is now **superseded**: `hostctl` owns the units that invoke
  `hostctl`, and only those, as a scheduled one-shot (§11). The earlier answer
  was right about the danger — a tool that rewrites arbitrary units is a
  configuration-management system — and wrong about the remedy, which is an
  ownership boundary rather than abstinence.
