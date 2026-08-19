# What m4-air's prescription cannot say

Attempting to express m4-air's five reapers in the v1 storage schema. The schema
was derived from macctl's `storage/ephemeral.yaml`, and this is the test of
whether it is a schema or macctl's config file with a new name.

Result: **nearly every safety-relevant policy on m4-air falls through to
`handler:`.** The config would carry roots and decoration while the actual
prescription lived in Go. That defeats the project's thesis — a prescription
that lives in code is prose again, just less readable.

## The gaps

**1. Marker polarity is inverted between hosts.** macctl's `marker_names` means
*this marker makes an item disposable* (`.macctl-disposable`). m4-air's
`DISK_SPACE_KEEP` means *this marker protects an item*. One field name, opposite
meanings. Needs separate `protect_markers` and `disposable_markers`.

**2. Safety sentinels are inexpressible.** The tier-1 artifact reaper's entire
safety argument is three predicates: `git check-ignore` says the path is
ignored, `git ls-files` on it is empty, and a per-name parent sentinel holds
(`.build` requires `Package.swift`; `node_modules` requires `package.json` plus
a recognised lockfile). None can be stated. If these live in a handler, the
config no longer describes what is safe to delete — which is the one thing it
exists to describe.

**3. `min_age_hours` has three different meanings.** Tier 1 uses the artifact
directory's own mtime/ctime. Tier 3 needs the newest mtime *anywhere inside*,
because a directory's own mtime only moves when direct children change and a
container can look dormant while files deep inside it are active. Tier 4 needs
recursive newest mtime *excluding a contaminated glob* (`*.db-shm`, whose mtime
is identical across every identity from one system-wide read sweep and would
make every item look active). The schema needs an explicit age source.

**4. No notion of retention by rank.** Tier 4 keeps the N most recent identities
above a size floor, and ages sub-floor stubs out on a separate 60-day window.
The schema has neither ranking nor two rules selected by size.

**5. Pins are exact ids, not markers or globs.** Tier 4 pins specific bundle ids
from a file and deliberately refuses substring matching, because
`com.omi.omi-beta156-deadzone` is a QA scenario named after a beta bug and a
`beta` wildcard would freeze GiBs forever. The schema offers only on-disk
markers and globs.

**6. No sub-action on survivors.** Tier 4 prunes crash-recovery snapshots inside
identities the class deliberately *keeps* — 11.1 GiB of the pool, independent of
which identities are retired. There is no slot for an action on items the class
did not select.

**7. Discovery is single-stage.** Tier 1 finds worktrees (directories carrying
`.git`, depth ≤ 2), then finds artifacts by name at depth ≤ 6 *within* each,
pruning at every match so a nested `node_modules` is never double-counted.
`roots` plus `max_depth` cannot express staged, pruning discovery.

**8. Escalation policy has no home.** Tier 0 alarms after N consecutive
escalations that reclaim nothing. `coverage` captures the vacuous-selector case
but not consecutive-tick state.

## The design question this raises

Two honest responses:

- **Enrich the schema** with typed selectors, sentinel predicates, an age
  source, retention-by-rank, marker polarity, and exact pins.
- **Admit handlers are the unit** and let config parameterise named handlers
  with per-handler schemas, instead of pretending to be declarative.

The answer should be a deliberate split rather than a compromise: **safety gates
belong in config, algorithms belong in handlers.** What is safe to delete must
be auditable without reading Go — that is the thesis. How a class walks a tree,
ranks candidates, or stages discovery is implementation, and parameterising it
is honest.

Applying that split to the eight gaps: 1, 2, 3, 4, 5 are safety or retention
policy and MUST become declarative. 6 and 7 are algorithmic and belong to a
handler with typed parameters. 8 belongs to doctor state, not class config.
