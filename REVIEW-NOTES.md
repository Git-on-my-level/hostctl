# Review notes

## 2026-08-19 adversarial review (validated, then fixed)

Independent confirmation of six findings. None were refuted. Fix directions
that were wrong are noted under the finding.

### F1 — coverage blind spot (confirmed)

`matched_candidates` was counted from discovery before sentinels. A required
`parent_has_file` sentinel returns `false, "candidate has no parent-file rule"`
for any basename absent from `parent_files_by_candidate`. Live m4
`worktree-artifacts` listed `build`, `DerivedData`, and `Pods` in
`artifact_names` with no such rule. They matched, always failed the gate,
counted toward `min_matched_items`, and could never be eligible. A floor of 1
could be satisfied entirely by structurally undeletable directories.

**Fix:** config validation rejects an `artifact_names` entry with no rule in a
required `parent_has_file` sentinel (`config_artifact_sentinel_unmapped`).
Eval treats the same basename as `unselectable`: visible in evidence, not
counted as matched. That second path exists because bounded-tree globs cannot
be enumerated at config time.

**Disagreement:** did not add `allow_no_eligible`. SPEC's "zero eligible can be
healthy" is the age/retention case, not the unmapped-name case. A required
eligible floor plus an expiring exception would force rubber-stamped 2027
expiry onto every age-gated class. `min_eligible_items` is optional and
asserted only when prescribed (>= 1). Unmapped names are a prescription bug,
not a floor problem.

### F2 — decorative floors (confirmed)

Live m4 floors were `min_discovered_items: 1, min_matched_items: 1`. A floor of
1 detects only zero. The incident was two. Floors belong in the scratch
prescriptions after measurement, not in this repo.

Could not run `hostctl storage doctor` in this session (shell invocations were
rejected), so measured floors were not written. Scratch `m4cfg` was edited to
drop `build`, `DerivedData`, and `Pods` from `artifact_names` — they had no
parent-file rule, so F1 validation would reject the prescription, and a
directory listing of `/Volumes/scratch/worktrees/omi` found none of those
three names. `reviewed_at` was updated. Floors left at 1/1 until a real
eval. `scratch-tmp` listing timed out (thousands of entries). Dev-bundles
showed 23 `com.omi.*` identities in a file listing, which is not an eval.

### F3 — plan expand was not race-tolerant (confirmed)

`eval` classifies ENOENT as `vanished`. `plan.expand` returned the walk error
and failed the whole plan (exit 5). `retainedSubActions` already ignored
ENOENT. Expand now drops the vanished candidate, records it on
`class_counts.vanished_candidates`, and the plan envelope warns
`storage_plan_vanished_candidates`. Permission and identity probe failures
still fail closed.

### F4 — global order-dependent truncation (confirmed)

Classes are sorted, and the class loop broke on truncation. `dev-bundles`
could consume the 500-action budget before `scratch-tmp` was reached. The
three-class projection test encoded a later class receiving zero actions as
success.

**Fix:** `automatic.max_items` / `max_bytes_gib` are per-class ceilings.
Truncation is recorded on that class (`class_counts.truncated`,
`truncation_reasons`) and never skips a later class. `--class` restricts
`storage plan` and `storage doctor` to one policy class.

**Schema:** `class` stays `{"const": "storage"}`. That is the hostctl class.
`--class` does not promote a policy class to that field. Added
`storage_classes` (sorted included policy class names). Schema version remains
2.0; it is not frozen.

### F5 — capability TTL vs plan TTL (confirmed; documented, not applied)

Both adapters set capability `ValidUntil` to now+30s. Plans live 30 minutes.
The bound `capability_digest` hashes the whole capability set, including
`probed_at`/`valid_until`, so a later probe would disagree even one second
later. Stretching `ValidUntil` to 30 minutes would overclaim free-space
freshness. The contract: digest stable assurance only; probe freshness stays
short; apply re-probes. Apply is not implemented, so the digest function is
unchanged. SPEC §6 records the rule.

### F6 — `eligibility` was dead (confirmed)

Parsed and schema-validated; never read by eval or plan. Implemented: `review`
matches for coverage, never auto-admits (`eligibility_review`), contributes
no plan actions including retained sub-actions. Not removed: m5 `xcode-derived`
and pve1 `var-tmp-aged` already express the intent.

### Also found

- `retainedSubActions` treated ENOENT as silent success without recording
  vanished; folded into F3.
- Capability digest timestamps are a stronger apply-staleness bug than the
  30s/30min ratio. F5.
- The doctor/plan projection regression treated starving `gamma` as the
  correct global-budget behavior. That test was the bug's unit test.

## Live dogfood fixes


- Corrected staged-worktree `discovered` accounting to count only artifact
  directories yielded by configured artifact-name discovery, not worktree and
  artifact traversal entries. The regression now builds 76 artifact-shaped
  directories, configures two discovery names, and proves the resulting
  `discovered: 2` fails a floor of 60 independently of the matched floor.
- Treats `ENOENT` for an entry that disappears after its root was opened as a
  normal traversal race: doctor increments and reports `vanished`, samples the
  evidence, and continues. Root failures, permission failures, selector probe
  failures, and all other ambiguous errors retain their drift or indeterminate
  fail-closed behavior.
- Short, noise-sensitive growth windows always produce an informational finding,
  including when the extrapolated rate crosses the configured threshold. The
  finding explicitly says the window was too short to evaluate that threshold
  and does not make doctor unhealthy.

## Config diagnostics

- Extended `config` identity with bounded structured diagnostics: stable code,
  human-readable message, JSON pointer, and a scalar offending value when it is
  safe to echo. Validation now accumulates deterministic errors across classes
  and fields, emits at most 50 diagnostics, and uses the final entry to state
  that bound if additional errors were truncated. The same diagnostics appear
  in `context`, every non-ready config warning on factual storage verbs, and
  every `config_not_ready` error on prescription-dependent storage verbs.
- The supplied m4-air prescription failed because all three classes set
  `coverage.min_matched_items` to `0` without an `allow_no_matches` exception.
  The positive matched-floor rule is an intentional fail-closed safety rule, so
  it was not loosened. The new output reports
  `config_matched_floor_invalid` separately at each class's
  `/classes/<name>/coverage/min_matched_items` pointer, including the offending
  value `0`; the exact prescription shape is retained as a regression fixture.

## Schema v2

- Replaced the macctl-shaped class fields with a closed v2 policy: independent
  protect/disposable markers, named fail-closed Git and parent-file sentinels,
  explicit self/recursive/recursive-excluding age, rank retention with a size
  floor and separate stub age, and equality-only exact pins. Typed handler
  parameters now carry staged worktree discovery and survivor sub-actions.
- Added one shared read-only evaluator for doctor and plan. Direction-2 doctor
  reports per-class discovered, matched, eligible, and planned counts, roots,
  selector digest, assertions, and evidence; missing roots, expired exceptions,
  coverage shortfalls, invalid selectors, and probe errors fail closed. The
  regression suite includes the live motivating shape: an existing tree with
  76 discovered artifacts but only 2 selector matches fails 60/60 coverage.
- Added `storage plan` without `apply`. It emits a caller-saved v2 artifact with
  literal post-order actions, lstat device/inode metadata, UTC lifetime, config
  content and capability bindings, selector digests, an RFC 8785 content
  digest, and explicit max-item/max-byte truncation. Production paths still
  contain no filesystem write primitive.
- Added evaluable m5 and m4-air fixtures. The m5 fixture uses simple bounded
  roots, globs, and disposable markers; the five-class m4-air fixture exercises
  Git sentinels, protect markers, all age modes, rank retention, exact pins,
  staged discovery, survivor sub-actions, and an expiring no-match exception.
- Could not evaluate gap 8's consecutive ineffective-reclaim streak: this pass
  deliberately has no `apply` or durable operational journal, and inventing a
  count or a second state store would violate the host-authority and no-write
  constraints. Doctor exposes that state as `unavailable` with a reason instead
  of presenting it as healthy. The config/handler split otherwise held: safety
  and retention decisions stayed declarative; only traversal and survivor
  action mechanics remained in typed handler parameters.

## Applied

- Made `hostctl <class> <verb>` the canonical grammar and reconciled the
  documents to it.
- Defined a complete success/error envelope, structured error codes, stdout and
  stderr behavior, stable exit meanings, limit reporting, and side-effect
  classification. Error paths now have a machine-readable contract.
- Kept planning read-only by making the plan artifact part of stdout and
  requiring the caller to save and pass an explicit file. Defined canonical
  digesting and bound plans to host, config content, adapter, capabilities,
  timestamps, targets, and limits.
- Defined apply idempotency and per-action outcomes. Replays distinguish an
  already absent target from a path that was replaced, and partial completion
  cannot present as success.
- Bound host identity to a probed OS authority rather than config, hostname, or
  GUI state, and added a durable write-ahead apply journal for crash ambiguity.
- Added shared/exclusive per-class locking, fail-closed contention behavior, and
  the important limitation that hostctl's lock does not coordinate an incumbent
  script. The mutating dogfood plan now requires a verified sole-owner window.
- Defined absent, malformed, host-mismatched, dirty, and stale config states;
  which commands still work in each state; and that read-only commands never
  fetch or repair config. Config content, not Git HEAD alone, is bound into a
  plan.
- Strengthened capability assurance with typed values, evidence bases, expiry,
  closed baseline constraints, and exact requirement matching. Extended the
  rule beyond secrets to filesystem identity, open-handle coverage, tracked and
  ignored content, reclaim semantics, allocation facts, and supervisor claims.
- Replaced the direction-2 wish with a measurable coverage contract. The design
  now distinguishes discovered, selector-matched, eligible, and planned items;
  makes deliberate no-match exceptions expire; treats unknown probes as
  indeterminate; and includes a 76/2/0 regression criterion for the motivating
  failure.
- Added real headless-Linux read-only and mutation gates. Platform differences
  must appear as capabilities rather than leak into command or envelope shape.
- Rewrote milestone criteria as captured comparisons, exact set/identity checks,
  fault injection, before/after snapshots, and explicit tolerances. Removed
  criteria that could pass on a skipped comparison, a quiet no-op, or `df`
  movement caused by unrelated activity.
- Prevented an m5-only interface freeze by requiring a field-by-field reference
  matrix against both macctl and all five m4 reapers before v1 schema freeze.
- Preserved the v1 storage-only boundary, dry-run default, explicit fresh plan,
  single-host/no-dependency hard-stop, existing host authorities, and the
  fleetctl/hostctl/agentctl division of labor.

## Proposed, not applied

These may be useful later, but each changes direction or adds enough policy that
it should be a separate decision.

- **Signed plans or human approval attestations.** A signature could prove who
  reviewed a frozen plan and resist local tampering. It adds key lifecycle and
  identity policy, and risks making headless operation depend on an interactive
  credential, so v1 keeps content-addressed plans only.
- **Durable observation history and adaptive drift baselines.** Persisting
  discovered counts could catch slow selector decay without hand-set floors.
  It introduces an operational database, retention rules, poisoning risks, and
  possible read-only writes. V1 uses explicit prescription-owned coverage
  assertions instead.
- **Trash, snapshots, or transactional rollback as a universal delete
  contract.** Recoverability would reduce dogfood risk, but APFS snapshots,
  desktop Trash, and Linux filesystems provide materially different guarantees.
  Pretending they are one portable primitive would violate the assurance rule.
- **Coordination with arbitrary incumbent reapers.** Teaching hostctl to stop,
  start, or lock third-party launchd/systemd jobs would blur adapter and
  supervisor authority. The plan instead requires an externally established and
  verified ownership window.
- **Implicit network freshness checks for config.** Fetching before status or
  doctor could detect a locally behind branch. It would violate read-only/no
  hidden network behavior and make offline hosts nondeterministic. V1 reports
  remote freshness as unknown unless an explicit activation workflow supplied
  evidence.
- **Hostctl-owned config activation.** A `config source` command could fetch or
  materialise reviewed commits conveniently, but it would make hostctl a second
  participant in the host config authority and was not represented in the build
  plan. V1 reads the source activated by the host's existing config workflow.
- **Cross-class pressure ordering.** Storage pressure might eventually motivate
  ordering artifact, worktree, tmp, and bundle cleanup. Those are storage
  classes in the current model and can be planned independently; adding
  dependencies or orchestration would cross the SPEC §2 hard-stop and should
  trigger selection of a configuration-management system, not schema growth.
- **Secrets in v1.** A file adapter would make headless Linux easy to demo, but
  pairing it later with interactive Keychain would bake the weaker first
  abstraction into the interface. Secrets remain deferred until both are
  designed together.

## M0 implementation

- Built the Go M0 command surface: `context`, `capabilities storage`, `storage
  status`, `storage inventory`, direction-1 `storage doctor`, `schema`, and
  `version`. `plan`, `apply`, secrets, and Linux adapters are absent from the
  grammar and implementation.
- Added the v1 envelope and exit table, bundled closed JSON schemas with
  SHA-256 listing, strict config-source resolution for all six states, exact
  capability requirements, and adversarial assurance validation. Config reads
  use Git's no-optional-lock mode with fsmonitor and untracked-cache refreshes
  disabled; production code contains no filesystem-writing call.
- Added `storage/darwin-apfs` with XML plist fixture parsing for `diskutil apfs
  list -plist`, root-container selection, container capacity and volume
  membership, `statfs` allocation units, directly evidenced APFS shared-pool
  assurance, and implementation-evidenced clonefile same-device constraints.
- Growth is two explicit free-space samples one second apart. The result always
  includes the window and sample endpoints; windows below 300 seconds are
  labelled `short_noisy`, and doctor never presents a threshold crossing from
  such a window as an unqualified measured fact.
- M0 shared reads flock the already-existing executable inode. This creates no
  lock artifact and is sufficient while M0 has no mutator. A future apply
  milestone must switch to the specification's pre-provisioned per-class inode
  before adding an exclusive lock; the choice and limitation are also recorded
  in code and capability output.
- Judgment calls: the host-local config pointer is `/etc/hostctl/config-source`;
  JSON and a deliberately closed YAML subset are accepted without a third-party
  dependency; non-Git explicit sources use a content digest with nullable Git
  identity, while Git-backed sources fail closed if commit or cleanliness
  cannot be read.
- Could not verify m5 parity, its config checkout, incumbent finding equality,
  codesigning/shipping, or the required m5 before/after snapshot from this
  host. This sandbox also denies DiskManagement and process-list access, so the
  live adapter correctly returned `storage_probe_failed`; plist fixtures cover
  the adapter facts, and a local real-binary repository snapshot showed no path
  creation, removal, metadata change, or content change. Process-state parity
  remains for the external m5 acceptance harness.

## M0 defect fix

- Fixed `storage/darwin-apfs` root-container selection to read the root mount
  source with `statfs("/")`, reduce snapshot devices such as
  `/dev/disk3s1s1` to their `disk3` container reference, and match that exact
  reference in the APFS plist. Plist `MountPoint` remains optional reporting
  data and is no longer used for selection.
- Root-device lookup is injectable for deterministic tests and fails closed
  with distinct errors when the mount source cannot be read or is not an APFS
  volume device. No fallback container is selected.
- Added regression coverage for the observed seven-volume disk3 layout with no
  plist mount points, sealed-system snapshot identity, complete sibling-volume
  membership, and unresolved root devices. `shared_free_pool` remains a direct
  probe constraint backed by the selected container's plist membership.
- Verification: `make ci` passes, as do a fresh focused adapter test and a
  Linux/amd64 compile check for the platform-gated root-device lookup.

## Linux adapter

- Added the headless `storage/linux-fs` adapter and selected it at compile time
  with build tags. Linux host identity is `linux:<machine-id>`, read from the
  exact `/etc/machine-id` OS authority with evidence
  `etc-machine-id-v1`; malformed, missing, or unreadable identity remains null.
  Darwin keeps its existing `ioreg-IOPlatformUUID-v1` authority.
- Removed the Darwin-only result shape before schema freeze. Shared storage
  observations now describe a typed `capacity` domain, optional typed
  `backing_pool`, and devices. APFS still reports its container and sibling
  volumes; Linux reports root filesystem `statfs` capacity separately from an
  LVM VG, LVM thin pool, ZFS pool, or Btrfs filesystem. Adapter ids are the only
  platform-specific command selection; command grammar, envelope, exits,
  config states, doctor evaluation, coverage, and frozen plan machinery remain
  shared.
- The Linux root authority is an exact, uniquely parsed `/proc/self/mountinfo`
  `/` record bound to its major:minor device identity. Available capacity and
  allocation unit come from `statfs`. A changed device identity between growth
  samples, ambiguous root record, invalid capacity, permission failure, or a
  disappearing mount fails closed.
- Linux allocation probes are filesystem-specific and bounded by a timeout.
  Block roots use exact major:minor matching in `lsblk`; LVM then uses `lvs` and
  `vgs` JSON. The LVM commands use their read-only/no-lock mode, disable hints
  and journal reporting through command configuration, and never run an LVM
  mutation. ZFS requires a matching root dataset plus `zpool list`; Btrfs
  requires `btrfs filesystem show`. Merely finding `/usr/sbin/zfs` is never
  evidence that an ext4 root uses ZFS.
- Added Linux fixtures for the pilot ext4-on-LVM shape, plain partition ext4,
  LVM thin provisioning, ZFS, Btrfs, `mountinfo`, `lsblk`, `lvs`, `vgs`, XFS
  reflink output, permission denial, ambiguous and disappearing mounts, probe
  timeout, and device replacement. A `storage-linux-v2.json` prescription
  exercises bounded discovery, exclusions, disposable markers, coverage, and
  a symlink whose target is outside the configured root; the shared evaluator
  proves it never traverses that target.
- Capability choices where evidence mattered:
  - Plain ext4 is `shared_free_pool: false` only when the exact root device is
    directly observed by `lsblk` as a partition or disk. Unknown device-mapper,
    overlay, encrypted, or other topology is degraded rather than classified.
  - A normal LVM root is `shared_free_pool: true` only after `lvs` maps the root
    source to one VG and `vgs` reports that exact VG's size and free bytes. A
    missing, timed-out, malformed, or permission-denied tool degrades the
    capability. Thin LVs are reported as `lvm_thin_pool`, not flattened into
    VG free extents; thin-pool free allocation is currently degraded because it
    is not yet directly probed.
  - ZFS and Btrfs sharing are supported only after their own filesystem tools
    identify the root's pool/filesystem. Tool presence or filesystem-name
    inference alone is insufficient.
  - ext2/3/4 report `clone_backed_copy` unavailable. Btrfs reports FICLONE
    copy-on-write support only after its filesystem identity probe; XFS requires
    an unambiguous `xfs_info reflink=1`. Every other filesystem remains
    unavailable with an explicit unverified-reflink reason.
  - Open-handle assurance is still unknown in this read-only milestone, so
    `class_plan` remains degraded and `class_apply`/`worktree_reclaim` remain
    unavailable. No Linux command claims apply-time safety that was not built.
- Production Linux adapter and identity paths contain no filesystem write
  primitive, cache, receipt, lock-file creation, or network operation. The
  existing shared advisory lock continues to use the already-open executable
  inode and creates no artifact. `make ci` now cross-compiles
  `linux/amd64` with cgo disabled in addition to the Darwin build.
- Could not run the binary or the before/after acceptance snapshot on the pilot
  host from this sandbox: SSH attempts to the configured Proxmox/Linux aliases
  were denied locally with `Operation not permitted`. The real Debian 13
  command paths, LVM output, machine id, read-only snapshot, and runtime command
  envelopes therefore remain unverified here. Cross-compilation and all
  parser, assurance, config-state, doctor, plan, no-mutation, and platform-shape
  fixtures pass locally; they do not substitute for the required real-host
  acceptance run.
## Doctor/plan divergence

- Root cause: `storageplan.Build` bounded the artifact in literal filesystem
  actions, but the former per-class counter incremented once per eligible candidate root
  that contributed at least one action. Recursive directory candidates expand
  into multiple leaf/directory actions, so doctor reported 80 candidate roots
  while the artifact correctly reached the global 500-action `max_items`
  limit. There was no separate class set or per-class limit budget.
- The evaluator also initialized the former ambiguous plan count to the eligible
  candidate count before any global budget was applied; doctor happened to
  overwrite it after planning. That second semantic path has been removed.
- Both verbs now use one projection function: it performs one class evaluation,
  calls the frozen-plan builder once with the configured global limits, and
  copies the artifact's per-class literal-action counts into doctor's reports.
  The digested artifact carries the same per-class `matched_candidates`,
  `eligible_candidates`, `planned_candidates`, and `planned_actions` counts,
  and doctor exposes the artifact's exact limit/truncation projection.
  `planned_actions` therefore sums to `limits.planned_action_items` by
  construction.
- The matched and eligible candidate counts did not have the
  action-versus-candidate unit bug,
  but plan previously exposed only selector digests, making equality
  unverifiable. They now come from the same evaluation object in both outputs
  and are recorded in the artifact's digested `class_counts`.
- Added a read-only three-class regression with eight eligible directory
  candidates, recursive expansion, and `max_items: 7`. It asserts exact doctor
  versus artifact equality for all three counts and limits, including a 4/3
  cross-class allocation, a zero-action class after the global cutoff, and
  `max_items` truncation.

## Count unit naming

- Doctor class rows now name every count unit explicitly:
  `discovered_candidates`, `matched_candidates`, `eligible_candidates`,
  `planned_candidates`, `planned_actions`, and `vanished_candidates`.
- Plan `class_counts` uses the same candidate/action names. A candidate counts
  as planned when at least one of its expanded actions survives the global
  budget; this companion count does not change action selection or ordering.
- Plan limits now expose `max_action_items`, `max_action_bytes`,
  `planned_action_items`, and `planned_action_bytes`; truncation reasons use the
  corresponding max-field names. The embedded schema content and therefore the
  digests reported by `hostctl schema` change with those renamed properties.
- The doctor/plan projection regression asserts equality for both planned-unit
  fields. The post-order fixture separately pins that one recursive directory
  candidate yields one `planned_candidates` count and two `planned_actions`.

## F5 applied (2026-08-19, apply substrate)

F5's fix direction is now applied, not merely documented: `storageplan.Build`
binds `CapabilitySet.StableDigest()` — status, executability, and constraint
values/bases/evidence only, never `probed_at`/`valid_until` — as SPEC §6
requires. The old whole-set digest could never have matched a re-probe at
apply time. No recorded plan artifact existed to invalidate; the plan-digest
golden is unaffected because capability digests are an input binding, not part
of the canonicalization rule.
