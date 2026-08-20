# hostctl — build plan

Sequenced so that every stage is dogfoodable and no stage can damage a host
before the stage that proves it reads the host correctly.

The ordering principle is **earn the right to mutate**. `hostctl` does not write
to a host until a recorded comparison on that host shows that its observations
and candidate set agree with the incumbent authority. Passing unit tests is
necessary but is not parity.

Every milestone leaves a comparison bundle containing host id, UTC interval,
hostctl binary digest and version, adapter id/version, config path/commit/content
digest and state, command lines, exit codes, raw JSON outputs, normalized
comparison, and before/after evidence. A bundle with redacted or missing fields
states that explicitly. "Agrees", "unchanged", and "without incident" below
mean a checked assertion in that bundle, not reviewer judgment from a terminal
transcript.

That bundle is now a produced artifact, not a description: `make bundle
RECIPE=... OUT=...` records one from a recipe committed beforehand, and
`docs/comparison/` holds the recipes, the bundles, and the raw output their
digests are taken over. `docs/comparison/README.md` explains the run procedure
and why quiescence is gated structurally and per class rather than by demanding
a byte-for-byte unchanged inventory, which no window on this host could satisfy.

## M0 — contract kernel and read-only Darwin parity

Scope: the normative schemas and exit table; `context`, `capabilities`,
`storage status`, `storage inventory`, direction-1 `storage doctor`, `schema`,
and `version`; shared locking; config-source state handling. No M0 command may
create a cache, receipt, lock file, plan file, or observation record. The
Darwin adapter is `storage/darwin-apfs`.

M0 is accepted when all of the following are recorded on m5-mbp:

1. Against one captured observation window, normalized `hostctl storage status`
   and `macctl cleanup status` have equal container identity, free and used
   bytes within a tolerance fixed before the run and no larger than the measured
   intervening allocation delta plus one filesystem allocation unit, volume membership,
   warn/critical thresholds, and growth-rate window and value. Every unequal or
   unavailable field has a stable finding code and evidence; omission is not
   agreement.
2. Capability-schema tests reject an adapter that omits a baseline assurance,
   labels an inferred/configured value as probed, uses expired evidence, or
   reports `supported` after a probe timeout. On m5, `shared_free_pool` is
   directly evidenced for APFS siblings and `clonefile` states the same-device
   constraint and its basis.
3. A checked translation table maps each overlapping `macctl doctor` finding to
   a hostctl code. On the same fixture and then on m5, the sets are equal after
   translation. Added hostctl findings are enumerated and justified; an empty
   hostctl result cannot pass merely because comparison was skipped.
4. For each config state `ready`, `absent`, `malformed`, `host_mismatch`,
   `dirty`, and `stale`, table tests assert the allowed fields, exit code, and
   absence of mutation. Factual status/inventory remain available without
   prescription defaults; plan/apply/doctor prescription agreement fail as
   specified.
5. A filesystem and process snapshot taken before and after proves no created,
   removed, or content/metadata-changed path in the config repo, configured
   storage roots, hostctl state/runtime paths, or launchd domains. The allowlist
   contains only artifacts created by the external test harness.

### M0 recorded so far (2026-08-20)

Criterion 1 is now recorded as a bundle:
`docs/comparison/m5-mbp-m0-20260820T052808Z.bundle.json`, `complete: true`,
findings in `m5-mbp-m0-findings.md`. It supersedes `docs/M0-dogfood-m5.md`,
which was a prose account of a real run and therefore not evidence by this
document's own definition.

Container identity, total capacity, and volume count agree; free and used bytes
differ by 16 384 bytes — four allocation units — against a tolerance fixed
beforehand from a ten-sample calibration. Two clauses of criterion 1 are not
satisfied and the bundle says so rather than omitting them: growth rate is a
recorded, explained disagreement (hostctl labels a 1.28-second window
`short_noisy`; macctl differences two close samples and reports the result as
fact), and the warn/critical thresholds cannot be machine-compared because
`macctl cleanup status --json` does not publish them. They do agree by hand
against macctl's human output, which the bundle captures as digested evidence.

Criteria 2 through 5 remain unrecorded in bundle form.

### M0 delivery constraint (m5 has no Go toolchain)

m5-mbp has no `go`, and both hosts are `darwin/arm64`, so the M0 binary is built
on m4-air and shipped. Shipping it MUST follow the sequence: copy to a temporary
path, remove the old file, move the new one into place, then
`codesign --force -s -`. macOS caches code signatures per inode and sends
`SIGKILL`/`OS_REASON_CODESIGNING` to processes spawned from a binary that was
overwritten in place -- this already cost a debugging cycle on `com.fleet.serve`.
Overwriting in place is not a valid deploy step.

M0 does not modify `macctl`; it remains m5's acting authority.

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

### M0L recorded so far

`docs/m0l-pve1.md`, 2026-08-20, on pve1: Debian 13, kernel 7.0.2-6-pve, root
ext4 on a linear LVM volume, headless, no incumbent.

Criterion 1 is met and now gated rather than asserted: `make test-linux` runs
the whole suite inside a Linux container and `make ci` includes it. Running it
the first time is what found a fixture that committed using whatever git
identity the developer's `~/.gitconfig` supplied — green here, impossible
anywhere else. Envelope shape and command grammar are identical across the two
platforms; the whole read-only surface returned exit 0 with empty stderr.

Criterion 2 is met for a mount with independent free space and a shared
allocation pool. The adapter reports the filesystem (73 GiB free) and the volume
group behind it (7.9 GiB free) as separate measured facts, and reports
`open_handle_probe` and the thin-pool allocation as unknown with evidence rather
than inferring them. Two defects were fixed off the back of it: a stale LVM
`--config` control that current LVM rejects on stderr while still exiting 0, and
a `doctor` verdict that did not state when a pool behind the capacity went
unmeasured.

Criterion 3 is **not** met. Permission failure, symlink traversal, disappearing
mounts, and probe timeout have unit fixtures but were not provoked against pve1.

Open, and blocking any move of a Linux class to `auto`: on pve1 every candidate
`var-tmp-aged` matches is a `systemd-private-*` directory belonging to a running
service, including `corosync`. They pass the 168-hour age gate because the
services have been up for 47 days, and the only gate that retains them is
`eligibility: review`. hostctl cannot currently tell that a candidate is in use
on Linux and correctly says so — `open_handle_probe` is `unknown`, `class_plan`
is `degraded`, `class_apply` is `unavailable`. Age is the wrong question for a
directory whose lifetime is a service's lifetime.

## M1 — planning and direction-2 drift, still read-only

Scope: `storage plan`, complete plan schema/digest validation, and `storage
doctor` coverage assertions from SPEC §7. `plan` emits its artifact on stdout;
only the external harness writes comparison bundles or plan files.

Accepted when:

1. In a verified quiescent window on m5, with equal pre/post inventory digests,
   the normalized hostctl target identity/path set is a subset of `macctl
   cleanup plan`. In an equivalent window on m4, each of the five incumbent
   reapers' discovery, selector, eligibility, and safety-gate behavior maps to a
   hostctl field or an explicit unsupported constraint. Differences are
   machine-readable by target and reason. Any hostctl-only target blocks
   acceptance; a window whose inventory digest changed is discarded rather
   than explained after the fact.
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
4. Two simultaneous planners obtain shared locks and deterministic snapshots;
   an exclusive-lock fixture causes a reported refusal with no partial plan and
   no silent wait. Process death releases the lock on both supported platforms.
5. A reference matrix names the m5 macctl and m4 reaper evidence for every v1
   storage field, capability, gate, and outcome. A shape present in only one
   implementation is either generalized with evidence from the other or marked
   adapter-specific; it cannot silently become the common interface.

The v1 storage schemas freeze only after all five criteria pass.

### M1 recorded so far (2026-08-20)

The m4 half of criterion 1 has been recorded once:
`docs/comparison/m4-air-m1-20260820T050806Z.bundle.json`, findings in
`m4-air-m1-findings.md`. It does not accept M1, and the reasons are worth
stating here because two of them are about the criteria rather than the run.

- `dev-bundles` agrees exactly, 23 discovered and 0 eligible on both sides.
- `worktree-artifacts` disagrees by one discovered artifact, and the cause is a
  prescription defect rather than a hostctl defect: `artifact_names` declares
  three of the incumbent's six artifact directory names, so hostctl is blind to
  `desktop/macos/build` — the exact path shape behind the 2-of-76 incident. The
  coverage floors do not catch it. Acceptance is blocked until the prescription
  is corrected and the comparison re-recorded.
- `scratch-tmp` is indeterminate: it moved between the plan taken before the
  incumbent ran and the plan taken after. This is a measurement of the class,
  and it corroborates the revised M2 decision that `scratch-tmp` is the wrong
  first mutating class.

Criterion 1's m5 half is not recorded as a *class* comparison: `macctl cleanup
plan` takes around twenty-five minutes, which is not a window this harness can
bracket twice per class. What is recorded on m5 is the M0 status comparison
below.

## M2 — bounded Darwin mutation, m4-air first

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
a symlink to `/etc/passwd`, a rewritten action path, a foreign host, an expired
plan, and a truncated plan were all refused or skipped correctly, and every
refusal arrives as a set rather than one per run. What it does not cover is the
half that matters most for M2 — that these paths perform zero *action callbacks*
— because no action callback exists yet.

Scope: `storage apply` using an explicit plan file. First mutating dogfood is
m4-air, not m5: its five-tier reapers are the second reference implementation
and have measured rollback procedures. The incumbent and hostctl MUST NOT act
concurrently. The comparison bundle first records the incumbent candidate set,
then the incumbent schedule is disabled and verified inactive for a bounded
hostctl ownership window; restoration or continued cutover is an explicit
operator decision after the run.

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
   the lock holder permits a later run. The m4 comparison additionally proves
   all incumbent launch agents are inactive throughout the ownership window.
4. In a disposable m4 fixture, exact successful target identities equal the
   recorded tier-1 candidate identities and no path outside the frozen plan
   changes. Reclaimed bytes are reconciled against per-action measurements and
   filesystem free-space delta with a stated tolerance; `df` improvement alone
   is not proof of correct deletion.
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

m5 does not gain `apply` in this milestone. Its incumbent remains authoritative.

### M2 decisions (David, 2026-08-19) — frozen as written; superseded below

The original M2 block chose `scratch-tmp` as the first mutating class and
graduation-on-N-consecutive-matches as the unattended gate. That block is
kept for history. It is not the current plan.

### M2 decisions (revised 2026-08-19)

M2 as written is frozen. Do not execute it.

`scratch-tmp` is the wrong first class. It is this host's `TMPDIR`, measured in
thousands of candidates, hot, and the class most likely to vanish mid-walk or
to consume (or, before per-class budgets, starve) the action budget. First
mutating dogfood should be a colder class with a closed selector — likely
`worktree-artifacts` after its sentinel mapping is complete — not the tmp
directory of a machine that is currently building software.

Graduation-on-N-consecutive-matches is dropped. A frozen plan whose actions are
all `already_absent`, vanished, or `skipped_gate` satisfies "no unplanned
target was acted on" while deleting nothing. That is the original 2-of-76
incident wearing better JSON. The match predicate needs an effectiveness
clause: a graduating run MUST reclaim at least one planned target that was
present at apply time, or it is `ineffective_reclaim`, not evidence that plan
and apply agree.

The single-owner rule stands. Hostctl still does not take over a class while
its incumbent runs. The first mutating step still disables exactly one
incumbent, but that incumbent is not `com.user.scratch-tmp-reaper` until the
class is the right first class.

Neither decision changes the rule that apply is out of scope until a recorded
comparison on a real host shows the candidate set is honest.

## M2L — bounded headless Linux mutation

Mutation is not portable until it is exercised without a login session or GUI.
On a disposable headless Linux host, run the M2 plan validation, target-race,
locking, idempotency, limit, and outside-plan snapshot suites against
`storage/linux-fs`. Platform-specific unsupported assurances must cause
degradation or refusal, not skipped tests or Darwin-shaped fallback behavior.

M2L is accepted only with a real-host comparison bundle. It does not claim
parity with macctl or the m4 reapers; it proves the frozen interface and safety
semantics survive the second platform.

## M3 — make fleetctl stop guessing

Scope: a fleetctl collector consumes `hostctl storage status --output json` in
place of config-file pattern matching. `fleetctl` remains read-only and never
invokes plan or apply.

Accepted when contract fixtures for ready, absent, stale, degraded,
unavailable, timeout, malformed JSON, newer compatible fields, and unsupported
schema versions map to the expected fleetctl finding codes. A recorded run on
each available host proves the collector invoked the typed status command and
did not read the host config file. The old probe is removed only for hosts whose
capability/config state makes the typed result authoritative; other hosts retain
an explicit unsupported finding, never a false healthy result.

## Deferred

- Managed root directory. Config-source state currently lives entirely in the
  platform local-share cache area: on macOS under
  `~/Library/Application Support/hostctl/config-source/{checkout,state.json}`
  and on Linux under
  `${XDG_DATA_HOME:-~/.local/share}/hostctl/config-source/{checkout,state.json}`.
  `state.json` is operational provenance (remote, ref, applied commit and time),
  not desired state. A future managed root can absorb the whole `config-source/`
  directory as one unit; its checkout and state paths plus the context schema
  are the migration seam. This milestone does not choose a root for locks,
  notes, scratch, journals, or any other tool state.
- `secrets` class. It is specified only when headed and headless adapters are
  designed together (SPEC §11).
- `network`, `services`. No second implementation exists yet to define either
  interface against.
- Scheduling ownership. Host supervisors remain authoritative in v1.
- Retiring `macctl`. It remains the m5 incumbent and reference through this
  plan; replacement is a separate decision after M2/M2L.

## Risks

| Risk | Enforced mitigation |
|---|---|
| Interface born Mac-shaped | M0L gates schema freeze; M2L gates portable mutation on a real headless Linux host |
| Scope creep into config management | SPEC §2 hard-stop plus schema rejection of composition fields |
| Silent no-op or selector drift | Required coverage floors, 76/2/0 regression fixture, and `ineffective_reclaim` failure |
| An adapter overstates assurance | Closed constraint schemas, evidence bases, expiry, and adversarial capability tests |
| Two actors own one resource | Exclusive hostctl lock plus verified incumbent-inactive ownership window |
| A plan authorises changed state | Bound host/config/capability/target identities and immediate per-target re-checks |
| Read-only commands mutate indirectly | Before/after filesystem, process, supervisor, and runtime-path snapshots |
