# m4-air dogfood, 2026-08-26

A live reclaim session on m4-air (container 926 GiB, 84.4 GiB free at start,
warn floor 120 GiB), run to exercise the whole pipeline and mine it for
defects. Every code change this session shipped was forced by something this
host actually did. Binary: 0.3.0-dev at `d924138..d295eea`; prescription:
hostctl-config `04337b8..f3c71ee`.

## What the host did to the tool

1. **The largest trees were unreclaimable by construction.** scratch-tmp
   discovered 5791 candidates and planned 3: any tree with more entries than
   `automatic.max_items` was skipped `candidate_exceeds_limit` forever. Fixed
   by collapsing item-overflow directory candidates to directory units
   (`d924138`); the same prescription then planned 40 candidates, 20.5 GB,
   untruncated.

2. **A real reclaim reported failure.** 93 removals, 7.8 GB observed freed,
   exit partial `ineffective_reclaim`: journaled bytes (15 GB apparent) can
   never equal a free-space delta on APFS within one allocation unit per
   action — clones share extents, purgeable release is lazy, and this host's
   own growth (~9 GB/h measured) moves the baseline mid-run. The disagreement
   is now the `reclaim_measurement_divergence` warning with both numbers
   (`d2a749c`); `ineffective_reclaim` keeps the two verdicts that mean what
   they say. This was the false alarm that would have paged on every honest
   unattended `auto` run, fleet-wide.

3. **True verdicts, useless words.** Doctor's drift error had empty details
   (the failing finding was `storage_warn_free_space`; the caller had to
   re-derive that). A 1.1 GB venv timed out the 5-second `lsof +D` deadline
   sized for point probes. A repo-root target was refused as "repository root
   did not contain the exact target" — it did, as its root. All three fixed
   in `e201434` (`details.findings`, `DirectoryProbeTimeout` 60 s,
   `git_repository_root_target`).

4. **v2 could destroy unpushed work.** Validation accepts destroy-scope
   `worktree_reclaim`, but eligibility gated on `vcs_clean` alone — and
   `Inspect` ignored untracked files. `vcs_synced` (design §5.3) landed in v2
   (`7b94b88`): live advertised-ref containment, no fetch, indeterminate when
   the remote is ahead; untracked files always block destroy scope. Proven
   immediately on this host: of 33 staged worktrees under `tmp/worktrees`,
   **14 had heads no remote serves** — clean-status worktrees the old gate
   would have destroyed. 8 passed every gate and wait on review eligibility.

5. **"Matched 33, eligible 0" was a riddle.** Doctor's evidence sample (8
   entries, shared across finding kinds) was fully occupied by
   `worktree_outside_scope`. `storage inventory --matched-set` now lists
   every retained candidate with its gate's reason (`6d3fcd8`).

6. **The secret scanner cried wolf on vendored SDKs.** Every node_modules
   reclaim was blocked by `ignored_secret_pattern`, tripped by example keys
   in an `@anthropic-ai` package's docs. node_modules joined the
   dependency-tree carve-out — name-based credential markers still apply
   (`d295eea`).

## What the tool did to the host

Three apply rounds, all journaled: 268 actions applied, ~50 GB of file bytes
removed (much of it APFS-cloned, hence divergence warnings). XCTestDevices
emptied (20 GB apparent, 6 orphaned simulator clones), scratch tmp 50→37 GB,
scratch worktrees 146→132 GB. Container free 84.4 → ~97 GiB and rising as
purgeable space releases. Prescription now also covers scratch caches and all
scratch worktree roots, with coverage floors raised to match.

## Open findings, in dependency order

- **Standalone disposable clones have no reclaim path.** 31 aged-in
  scratch-tmp candidates are throwaway git clones (temp test checkouts);
  bounded_tree correctly refuses repo roots, and linked-worktree discovery
  cannot see them (they are clones, not worktrees). The honest path is the
  recoverability gate set (`vcs_clean` + `vcs_synced`) applied to a
  destroy-capable class for standalone repositories — design work, not a
  carve-out.
- **Review-eligibility worktree destruction has no apply path** (plan skips
  review classes entirely), and auto requires a claims-v1 document no
  authority publishes yet. Wiring agentctl to publish claims is the unlock
  for the ~55 GB of concluded scratch worktrees.
- **Rollout order matters.** m5-mbp's `worktrees` class must gain
  `vcs_synced.remote` in the same motion its binary updates past `7b94b88`;
  the new binary refuses its current prescription (by design), and the old
  binary refuses the new member (unknown field). Same for pve1 if it ever
  prescribes destroy scope.
- The `xctest-devices` class needed `allow_no_matches` — a reclaim class
  whose success state is an empty root fails its own matched floor the
  morning after it works. The expiring exception aligned to `valid_until` is
  the sanctioned mechanism; fleet prescriptions for self-emptying roots
  should start that way.
- `config_source_checkout_untrusted` reproduces the empty-details defect
  class (its details repeat its message); the config-source surfaces deserve
  the same treatment doctor got in `e201434`.
