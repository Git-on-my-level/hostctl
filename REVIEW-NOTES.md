# Review notes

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
