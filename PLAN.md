# hostctl — build plan

Sequenced so that every stage is dogfoodable and no stage can damage a host
before the stage that proves it reads the host correctly.

The ordering principle: **earn the right to mutate**. `hostctl` does not write
to any host until it has demonstrated, on a real machine, that its read of that
host agrees with the tool already in charge there.

## M0 — read-only parity slice

Scope: `context`, `capabilities`, `storage status`, `storage inventory`,
`schema`, `version`. No verb in M0 may write anything, anywhere.

Adapters: `storage/darwin-apfs`.

**Acceptance is parity on m5-mbp, not passing tests.** m5 is chosen as the first
dogfood target because it is the host with an incumbent (`macctl`) to disagree
with. A green test suite proves we agree with ourselves.

M0 is accepted when, on m5-mbp:

1. `hostctl storage status` agrees with `macctl cleanup status` on container
   free, used, per-volume split, warn/critical thresholds, and growth rate.
   Disagreement is a defect in `hostctl` until proven otherwise — `macctl` is the
   incumbent and the reference.
2. `hostctl capabilities storage` reports `shared_free_pool: true` for APFS
   sibling volumes, and does not claim `clonefile` without a same-device check.
3. `hostctl doctor storage` reports no finding that `macctl doctor` does not,
   and explains any it adds.
4. **Nothing on m5 changed.** Verified by `git -C ~/machine-config status` being
   unchanged, no new files under `$EPHEMERAL`, and no launchd unit added or
   modified. This is the real success criterion: parity with zero regression.

M0 explicitly does not touch `macctl`. Both tools coexist; `macctl` remains the
authority on m5 for the whole of M0 and M1.

## M1 — planning, still no mutation

Scope: `storage plan`, `storage doctor` with the direction-2 drift assertion
(SPEC §7).

Accepted when:

1. `hostctl storage plan` on m5 produces a plan whose targets are a subset of
   what `macctl cleanup plan` proposes, with every difference explained. A
   superset is a blocker: proposing to delete something the incumbent would not
   is the exact failure this project must never ship.
2. A plan is frozen, digest-addressed, and expires per `plans.max_age_minutes`.
3. The direction-2 assertion fires on a deliberately vacuous class — a class
   whose roots exist but whose selectors match nothing. This is regression cover
   for the m4-air tier-1 defect and MUST have a test.

## M2 — bounded mutation, m4-air first

Scope: `storage apply`.

First mutating dogfood is **m4-air, not m5** — m4-air's storage classes are ones
this project already built, measured, and has a rollback story for, and its
incumbent reapers can be compared against directly. m5 gets `apply` only after
m4-air has run it without incident.

Accepted when:

1. `apply` refuses without a fresh frozen plan, and refuses an expired one.
2. Every target is re-verified immediately before action; re-check rejections are
   counted and reported.
3. On m4-air, `hostctl storage apply` reclaims what the existing tier-1 reaper
   would reclaim, and nothing else, measured by `df` before and after.
4. Truncation by `max_items`/`max_bytes` is stated in output. No silent caps.

## M3 — make fleetctl stop guessing

Scope: `--output json` consumed by `fleetctl` collectors in place of grep-based
probes for storage.

Accepted when a `fleetctl` storage check reads `hostctl storage status --json`
rather than pattern-matching a config file, and the "surfaces unreadable" class
of finding drops for the hosts that have `hostctl`.

This is the stage that justifies `hostctl` beyond any single machine, so it is
planned from the start rather than hoped for later.

## Deferred

- `secrets` class. Specified only when a headed and a headless adapter are
  written together (SPEC §11).
- `network`, `services`. No second implementation exists yet to define the
  interface against.
- Retiring `macctl`. Not a goal of this plan. `macctl` is the incumbent and the
  reference; any conversation about retiring it happens after M2 and is a
  separate decision.

## Risks

| Risk | Mitigation |
|---|---|
| Interface born Mac-shaped | Every v1 capability defined against two existing implementations (m5 macctl, m4-air reapers) before it is frozen |
| Scope creep into config management | Hard-stop rule in SPEC §2, enforced at review |
| Silent no-op, the defect that motivated this | Direction-2 drift assertion is a required test, not a guideline |
| Two owners for one resource | `hostctl` never takes over a class on a host until the incumbent is explicitly removed in the same change |
| Damage during dogfood | Read-only through M1; first mutation on the host we control best, not the one we care most about |
