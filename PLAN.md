# hostctl — build plan

`VISION.md` states where this is going. `SPEC.md` is the contract. This document
records the order in which the contract is earned, where each milestone stands,
and what is still owed.

The ordering principle is **earn the right to mutate**. `hostctl` does not write
to a host until a recorded comparison on that host shows that its observations
and candidate set agree with the incumbent authority. Passing unit tests is
necessary but is not parity.

**The parity bar applies to every class, without exception.** A read-only class
still has to prove it reads correctly on a real host before anything is
permitted to depend on it. Where a class has no incumbent to compare against,
the bar is met by comparing against the platform's own authoritative tooling;
where even that does not exist, the class is not ready to be specified
(SPEC §3).

Every milestone leaves a comparison bundle containing host id, UTC interval,
hostctl binary digest and version, adapter id/version, config path/commit/content
digest and state, command lines, exit codes, raw JSON outputs, normalized
comparison, and before/after evidence. A bundle with redacted or missing fields
states that explicitly. "Agrees", "unchanged", and "without incident" below
mean a checked assertion in that bundle, not reviewer judgment from a terminal
transcript.

That bundle is a produced artifact: `make bundle RECIPE=... OUT=...` records one
from a recipe committed beforehand. Real-host recipes and bundles live in the
host owner's private config repository and are re-checked there with
`make check-bundles BUNDLES=<dir>` (SPEC §14.1). `docs/comparison/` holds the
tooling's documentation and one synthetic worked example.

## Host roles

This document names roles, not machines.

| Role | Platform | Incumbent authority |
|---|---|---|
| **Host A** | macOS, APFS | a set of five independently written, scheduled single-purpose reapers |
| **Host B** | macOS, APFS | one config-driven reclaim tool with its own prescription file |
| **Host L** | headless Linux, ext4 on LVM | none |

The two Mac incumbents are structurally different on purpose: deriving the
interface from both stops it from taking either one's shape. Host L stops the
contract from being Darwin-shaped.

## Status at a glance

| Milestone | State |
|---|---|
| M0 — contract kernel, read-only Darwin parity | criterion 1 recorded with two clauses explicitly unmet; 2, 4, and 5 tested but not recorded as bundles; 3 untested in this tree |
| M0L — headless Linux contract check | criteria 1 and 2 met and CI-gated; 3 not met |
| M1 — planning and direction-2 drift | Host A half recorded and not accepted; Host B class comparison owed |
| M2 — bounded Darwin mutation | implemented and dogfooded; criteria are tested, not all recorded as bundles |
| M2L — bounded headless Linux mutation | implemented and exercised in a Linux container; real-host comparison bundle owed |
| M3 — typed fleet collection | not started |
| M4 — supervisor class and self-scheduling | accepted on Host B |
| M5 — first cutover | accepted on Host B for storage, secrets, packages, managed-files, and services |
| M6 — secrets class | accepted on headed Darwin and headless Linux |
| M7 — packages read contract | accepted on headed Darwin and headless Linux |
| M8/M9 — managed-files read, mutation, and reversal | accepted on headed Darwin and headless Linux |
| M10 — retained native services read contract | accepted on launchd and systemd-user |
| M11 — toolchains read-only projection | candidate design only |

## Still owed

- **M2L real-host recording.** The Linux adapter runs the shared apply gates and
  passes the container suite. No bundle from a real headless Linux host exists
  yet, so no Linux class may become `auto`.
- **M0L criterion 3.** Permission failure, symlink traversal, disappearing
  mounts, and probe timeout have unit fixtures but have not been provoked on a
  real host.
- **M0 criteria 2–5 and M2 criteria as bundles.** M0 criteria 2, 4, and 5 and
  the M2 criteria are covered by tests in `make ci`; none is yet a recorded
  real-host bundle. M0 criterion 3 has no check in this tree (see M0 below).
- **M1.** The Host A recording disagrees on one artifact class (a prescription
  defect, see M1 below), and the Host B class comparison is not recorded. The v1
  storage schemas are not frozen until M1 is accepted.
- **M3.** Not started.
- **System-scope supervisor graduation.** See the section of that name below.

## M0 — contract kernel and read-only Darwin parity

Scope: the normative schemas and exit table; `context`, `capabilities`,
`storage status`, `storage inventory`, direction-1 `storage doctor`, `schema`,
and `version`; shared locking; config-source state handling. No M0 command may
create a cache, receipt, lock file, plan file, or observation record.

Accepted when, on Host B:

1. Normalized `hostctl storage status` and the incumbent's status command agree
   on container identity, free and used bytes within a pre-fixed tolerance,
   volume membership, warn/critical thresholds, and growth-rate window and
   value. Every unequal or unavailable field has a stable finding code.
2. Capability-schema tests reject an adapter that omits a baseline assurance,
   labels an inferred value as probed, uses expired evidence, or reports
   `supported` after a probe timeout.
3. A checked translation table maps each overlapping incumbent doctor finding to
   a hostctl code, and the sets are equal after translation.
4. Table tests cover every config state (`ready`, `absent`, `malformed`,
   `host_mismatch`, `dirty`, `stale`) for allowed fields, exit code, and absence
   of mutation.
5. A before/after filesystem and process snapshot proves read-only commands
   change nothing.

Status: criterion 1 is recorded. Container identity, capacity, and volume count
agree; free and used bytes agree within tolerance. Two clauses are unmet and the
bundle says so: growth rate is an explained disagreement (hostctl labels a short
window `short_noisy`; the incumbent reports it as fact), and thresholds were
compared by hand because the incumbent's JSON does not publish them.
Criteria 2, 4, and 5 are enforced by tests and not recorded as bundles.
Criterion 3 is unrecorded and untested here: its translation table named the
private incumbent's findings and left this tree with the rest of the incumbent
material.

## M0L — headless Linux contract check

The same read-only slice runs with `storage/linux-fs` on a real headless Linux
host with no GUI session. It does not claim parity with either Mac incumbent.

Accepted when:

1. The same command/envelope/exit/config-state tests pass unchanged on Darwin
   and Linux.
2. Tests cover a mount with independent free space and a shared or
   thin-provisioned filesystem. Unknown allocation, reflink, open-handle,
   privilege, or durability properties are degraded or unavailable with
   evidence.
3. Paths, device identity, advisory locking, permission failure, symlink
   traversal, disappearing mounts, and probe timeout have Linux fixtures, every
   ambiguous probe fails closed, and the M0 snapshot check passes.

Status: criterion 1 is met and gated by `make test-linux`, which `make ci`
includes. Criterion 2 is met for independent and shared allocation pools.
Criterion 3 is not met on a real host.

**Open finding.** On Host L, every candidate the aged-temp class matched was a
per-service private temporary directory belonging to a running service. Those
directories pass an age gate because the services have been up for weeks. Age
is the wrong question for a directory whose lifetime is a service's lifetime.
The Linux adapter now scans process `cwd`, `root`, and file-descriptor links and
refuses apply when any live process cannot be inspected. That closes the
false-safe implementation gap; it does not qualify a Linux class for `auto`.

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
   Zero *eligible* items can be healthy, expired `allow_no_matches` fails, and a
   permission/probe error is `indeterminate` and nonzero.
4. Two simultaneous planners obtain shared locks and deterministic snapshots; an
   exclusive lock causes a reported refusal with no partial plan and no silent
   wait. Process death releases the lock on both platforms.
5. A reference matrix names the evidence from both incumbents for every v1
   storage field, capability, gate, and outcome. A shape present in only one
   implementation is generalized with evidence from the other or marked
   adapter-specific.

The v1 storage schemas freeze only after all five criteria pass.

Status: criteria 2–4 are enforced by tests. The Host A half of criterion 1 is
recorded and does not accept M1. One class agrees exactly. The worktree-artifact
class disagrees by one artifact because the prescription's artifact-name list
covers three of the incumbent's six real shapes; that is a prescription defect,
and the comparison must be re-recorded after it is corrected. The temp-directory
class moved between the plans taken before and after the incumbent ran and is
indeterminate. The Host B half is a recording task: scoped to the classes both
implementations share, the incumbent's plan completes in under a minute.

## M2 — bounded Darwin mutation, Host A first

Scope: `storage apply` using an explicit plan file. The incumbent and hostctl
MUST NOT act concurrently. Matched and eligible populations are compared
separately: coverage from matched counts, exact target parity from eligible
paths.

Accepted when:

1. Absent, malformed, wrong-host, dirty, stale, digest-mismatched, expired,
   future-dated, capability-invalid, and truncated plans perform zero action
   callbacks and exit with the specified code.
2. Fault-injection tests that change path, device, inode, parent, worktree
   registration, Git state, credential marker, or open-handle result after
   planning cause the immediate re-check to skip that action, and every planned
   action is accounted for.
3. At most one mutator enters an action callback; contention is a refusal.
4. In a disposable fixture, successful target identities equal the recorded
   incumbent candidate identities and no path outside the frozen plan changes.
   Reclaimed bytes reconcile with per-action measurements and free-space delta.
5. Replaying a fresh plan reports prior targets `already_absent` and changes no
   unrelated path. Mixed outcomes produce the specified partial result.
6. Item, byte, time, and probe budgets each name the binding limit.
7. A run with no effective reclaim below the protected reserve emits
   `ineffective_reclaim` and exits partial.

Status: implemented and dogfooded. Safety gating is candidate-atomic: a gate is
evaluated once per candidate and the whole expansion runs or none of it does.
The apply journal rotates per plan. Both behaviours were added after a mutating
dogfood found that per-action gating could remove a `.gitignore` before the
credential it protected, and that a single-plan journal refused every run after
the first.

**Revised M2 decisions.** Graduation on N consecutive matching runs is dropped:
a run whose every action is `already_absent` deletes nothing and proves nothing,
so a graduating run must reclaim at least one present target or it is
`ineffective_reclaim`. The temp-directory class is the wrong first mutating
class; a colder class with a closed selector goes first. **A cold class still
needs a liveness gate:** a worktree an agent is using now can look, by
modification time, exactly like one abandoned last week. Before a worktree class
becomes `auto` it needs the `active_claim_absent` gate (SPEC §10.4, §11.1).
Attended `apply` may proceed without it; unattended `auto` may not.

## M2L — bounded headless Linux mutation

On a headless Linux host, run the M2 plan validation, target-race, locking,
idempotency, limit, and outside-plan snapshot suites against `storage/linux-fs`.
Unsupported assurances cause degradation or refusal, not skipped tests or
Darwin-shaped fallbacks. M2L is accepted only with a real-host comparison
bundle.

Status: the Linux adapter supplies its `/proc` scan (cwd, root, descriptors,
memory mappings, argv, and build environment) as the open-handle probe of the
shared gate implementation, so plain trees, build output inside a worktree, and
whole linked worktrees are gated identically on both platforms. This is
exercised in a Linux container. **The real-host recording is owed**, and no
Linux class becomes `auto` until it exists.

## M3 — make fleet observation stop guessing

Scope: a fleet collector consumes `hostctl storage status --output json` in
place of config-file pattern matching, read-only.

Accepted when contract fixtures for ready, absent, stale, degraded, unavailable,
timeout, malformed JSON, newer compatible fields, and unsupported schema
versions map to the expected collector finding codes, and a recorded run on each
host proves the collector used the typed command and did not read the host
config file.

Status: not started.

## M4 — supervisor class and self-scheduling

Scope: the `supervisor` class, unit derivation, the `<class> auto` verb, and
install-time and run-time drift detection (SPEC §12). Unit derivation is a pure,
golden-tested function of prescription, binary contract, and host paths.
Read-only commands never install, load, or unload a unit. `auto` refuses
truncated file plans, `review` classes, non-`ready` sources, and unsatisfied
capabilities, and never treats the absence of a human as approval. A unit
hostctl did not derive is never adopted or touched.

Status: accepted on Host B. Golden and lifecycle tests cover the derived Darwin
LaunchAgent and Linux systemd user timer/service, and the field-by-field
comparison against the incumbent's unit is recorded. `auto` promotes a
deterministic whole-candidate prefix to a digest-bound batch when the full
projection exceeds one run's ceiling (`docs/design-bounded-auto-batches.md`).

## M5 — first cutover

Scope: displacing an incumbent unit for a class, ordered and reversible. The
incumbent candidate set is recorded, the incumbent is disabled and verified
inactive, and only then is hostctl's unit enabled. hostctl refuses to enable its
own unit while an enabled incumbent for the class is observable. Reversal is
exercised before the forward step is trusted. The incumbent stays installed and
re-enableable; removing it is a separate decision.

Status: accepted on Host B for storage, secrets, packages, managed-files, and
services. Each class has recorded evidence and an explicit statement of which
responsibilities stay with the incumbent or the platform.

## M6 — secrets class

Scope: headed Darwin Keychain and headless Linux file/TPM2-sealed adapters,
attribute-only inventory, audited verification, and attended overwrite-gated
write. There is no value broker, delete, plan, apply, auto, or supervisor
surface in v1. Design: `docs/design-secrets-class.md`.

Status: accepted on headed Darwin and headless Linux. Login-Keychain delivery to
background processes remains outside v1.

## M7 — packages read contract

Scope: read-only adapters for a headed Darwin Homebrew authority and a headless
Linux dpkg authority. The package manager stays authoritative for installation,
upgrades, and removal. Design: `docs/design-packages-class.md`.

Status: accepted on headed Darwin and headless Linux.

## M8/M9 — managed-files read, mutation, and reversal

Scope: reviewed regular source documents and the exact symbolic links through
which they are consumed. Mutation installs only an exact link by same-parent
atomic rename, records a durable receipt, and supports exact reversal. There is
no copy, templating, or directory synchronization. Design:
`docs/design-managed-files-class.md`.

Status: accepted on headed Darwin and headless Linux.

## M10 — retained native services read contract

Scope: exact reviewed launchd-user and systemd-user units, with the native
supervisor retained as lifecycle authority and no mutation surface. Design:
`docs/design-services-class.md`.

Status: accepted on launchd and systemd-user.

## System supervisor scope: staged native graduation

Explicit nonroot owner selection, system artifact derivation, and read-only
native observation are implemented. Administrative install is not implemented
in the binary; system apply refuses. Still owed: a bounded external installer
and reversal, exact incumbent retirement, native owner execution, independent
execution freshness, and a post-boot comparison.

## Judgment-v1 admission

Opt-in storage classes consume externally published remote-evidence judgments
(`docs/judgment-v1.md`). Evaluation and destructive execution remain
deterministic; active claims and every local gate still apply. Tests cover the
document contract, caps, expiry, and both supervisor derivations. Real-host
parity is not established.

## Deferred

- **M11, toolchains.** A read-only projection of installed toolchains, pins, and
  activation. Candidate design only (`docs/design-toolchains-class.md`); it is
  not a command or a graduated class.
- **Managed root directory.** Config-source state lives in the platform
  local-share cache area. A future managed root could absorb it; no root is
  chosen here.
- **External secret delivery.** Secrets v1 has no value-delivery surface for
  outside tools.
- **`network`**, and any class for which a second implementation does not yet
  exist.
- **Removing an incumbent entirely.** A later, separate decision per host and
  per class.

## Risks

| Risk | Enforced mitigation |
|---|---|
| Interface born Mac-shaped | M0L gates schema freeze; M2L gates portable mutation on a real headless Linux host |
| Interface born storage-shaped | M4 runs the kernel for a non-storage class; M6 proves it on a class with an outside incumbent |
| Scope creep into config management | SPEC §2 hard-stop plus schema rejection of composition fields |
| Silent no-op or selector drift | Required coverage floors, the 76/2/0 regression fixture, and `ineffective_reclaim` failure |
| An adapter overstates assurance | Closed constraint schemas, evidence bases, expiry, and adversarial capability tests |
| Two actors own one resource | Exclusive hostctl lock, verified incumbent-inactive window, and M5's refusal to enable against a live incumbent |
| A plan authorises changed state | Bound host/config/capability/target identities and immediate per-target re-checks |
| Read-only commands mutate indirectly | Before/after filesystem, process, supervisor, and runtime-path snapshots |
| Unattended runs hide failure | `auto` emits its plan and outcomes, and reports `ineffective_reclaim` rather than success |
| Self-scheduling becomes unit management | A unit hostctl did not derive is never touched |
| Prescriptions grow into programs | SPEC §10: conjunction-only gate vocabulary, no executable escape hatch |
