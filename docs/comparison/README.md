# Comparison bundles

PLAN.md gates every milestone on a *recorded comparison on a real host*, and it
is explicit about what that means: "'Agrees', 'unchanged', and 'without
incident' mean a checked assertion in that bundle, not reviewer judgment from a
terminal transcript."

This directory holds those bundles, and the recipes they were recorded from.

## How a run works

```bash
go run ./scripts/bundle record --recipe docs/comparison/m4-air-m1.recipe.json --out docs/comparison/m4-air-m1-<UTC>.bundle.json
go run ./scripts/check-bundle docs/comparison/m4-air-m1-<UTC>.bundle.json
```

Exit 0 means a complete bundle was recorded. Exit 1 means the bundle was
written but is **not** acceptance evidence — the window was discarded, a command
failed, or an observation could not be made. Exit 2 means the harness itself
broke, which is a different thing from the run not qualifying.

## Why the recipe is a separate, committed file

The bundle schema lets a comparison claim `within_tolerance`, and requires the
tolerance to carry `fixed_before_run: true`. That claim is only worth anything
if the tolerance existed before anyone saw the result. The recipe is that
evidence: it is committed first, the recorder digests it and records whether it
was clean in git at record time, and the bundle carries both.

A tolerance also has to come from somewhere. `m4-air-free-space-calibration.tsv`
is the measurement the m4 tolerance was derived from, recorded before the recipe
was written.

Evidence normally runs before and after the comparison window. A committed
evidence item with `"capture": "after"` is the narrow exception for an
attended or mutating fixture: it executes exactly once, after the read-only
comparison, so recording evidence cannot multiply a platform authorization
prompt or repeat a disposable mutation. At least one ordinary evidence item
must still bracket the window on both sides.

## Why quiescence is structural, not byte-for-byte

M1 asks for "a verified quiescent window ... with equal pre/post inventory
digests". Taken literally on this host that criterion can never be met: one of
the classes under test *is* the machine's `TMPDIR`, and free space moves by
hundreds of megabytes a minute while software builds. A gate nobody can pass is
a gate someone will eventually explain away.

So the window is gated in two halves, both stricter than a hand-wave:

- **Structurally**, the inventory digest must be unchanged with the recipe's
  declared volatile pointers removed — adapter, container identity, total size,
  allocation unit, and volume membership. Those cannot move without the host
  being a different host.
- **Per class**, `storage plan` runs before *and* after the incumbent, and a
  class whose candidate set moved between the two is `indeterminate` for every
  field. It is not quietly reported from the first run.

Byte counters are compared as measurements with a pre-fixed tolerance, which is
what they are.

## Reading a bundle

`comparison[]` is one entry per compared field. Only `equal` and
`within_tolerance` are agreeing outcomes. A field that could not be compared
appears with `not_compared`, `unavailable_incumbent`, or `indeterminate` and an
evidence string saying why — omission is not agreement, which is why the schema
has no way to leave a field out silently.

`complete: false` means every required observation could *not* be recorded — a
discarded window, a command that would not run, a class that moved mid-window.
It does not mean the two implementations disagreed. A clean, well-observed
`unequal` finding leaves `complete: true` and is still not acceptance: the
bundle records what was seen, and PLAN.md's criteria are the judgment applied to
it. `complete: true` is a precondition for acceptance, never a verdict of it.

Storage-class comparisons record two path populations explicitly:

- `matched_count` and `matched_paths` describe the pre-eligibility population
  and therefore measure discovery coverage. A source that reports only a count
  or prints only eligible names marks its matched path enumeration incomplete.
  Storage inventory 1.0 also retains its original `paths` member as a
  deprecated exact alias of `matched_paths`; the recorder rejects a mismatch.
- `eligible_count` and `eligible_paths` describe the post-gate population each
  implementation would mutate. `incumbent_eligible_paths_covered` and
  `hostctl_only_eligible_paths` are computed only from this population.

These populations are deliberately not interchangeable. A hostctl-only
matched path is a discovery difference; it is not a hostctl-only mutation
target. Conversely, any hostctl-only eligible path remains blocking even when
the broader matched counts happen to agree.

Bundles that did not qualify are kept. A discarded window is evidence; deleting
it and re-running until the numbers look good is the failure mode the whole
apparatus exists to prevent.

## What is committed

The bundle, its recipe, and the `.raw/` sidecar of every digested output. The
sidecar is what makes the digests checkable by someone who was not at the
keyboard, so it is committed with the bundle rather than left on the host that
recorded it. Committed recipes are held to the loader by
`TestCommittedRecipesLoad`, and every committed bundle is re-validated against
the schema by `make check-bundles`, which `make ci` runs: a schema change that
invalidates recorded evidence should fail loudly rather than quietly.

## Recorded runs

- `m4-air-package-identities-20260908T1350` — complete native Homebrew
  identity comparison: all eight fields agree across five exact references,
  including renamed, tap-qualified and orphaned installed packages. Three
  references remain correctly outdated. The refused `1348` source-isolation
  run is retained. See `m4-air-package-identities-findings.md`.

- `m4-air-worktree-reclaim-v1-20260831T033850Z` — complete read-only
  whole-worktree comparison from the clean detached `review` prescription.
  Eligible mutation targets agree exactly at zero with no hostctl-only eligible
  path. Discovery remains unequal at 139 hostctl matches versus 138 incumbent
  in-scope matches after 19 explicitly out-of-scope registry entries are
  excluded, and the incumbent does not enumerate its 138 withheld paths. This
  bundle therefore records target parity but does not accept discovery coverage
  or activate the class.
- `m4-air-m1-20260820T050806Z` — first real comparison against the m4-air
  reapers. Findings in `m4-air-m1-findings.md`; the short version is that the
  prescription's `artifact_names` is narrower than the incumbent's selector and
  misses a `build` directory, `dev-bundles` agrees exactly, and `scratch-tmp`
  is indeterminate because it moved while being measured.
- `m5-mbp-m0-20260820T052808Z` — M0 status parity against `macctl cleanup
  status --json`. Findings in `m5-mbp-m0-findings.md`. Container identity,
  capacity, and volume count agree; free and used differ by 16 384 bytes against
  a pre-fixed tolerance; growth disagrees deliberately; macctl publishes no
  thresholds in `--json`, which is recorded as an omission rather than skipped.
- `m5-mbp-m6-20260824T045700Z` — M6 secrets inventory and promptless presence
  comparison against the incumbent. All 12 prescribed reference names and all
  12 presence states agree. The evidence window also records a healthy audited
  read-and-discard doctor result for all 12 references; no value is embedded in
  the bundle.
- `m5-mbp-m6-write-20260824T211217Z` — complete promptless Darwin write
  boundary. A generated disposable Keychain records create, overwrite refusal,
  approved overwrite, Background-domain exact read after explicit unlock,
  unchanged user search list, exact cleanup, and no emitted value. It does not
  claim that Background can unlock the login Keychain; findings are in
  `m5-mbp-m6-write-findings.md`.
- `m5-mbp-packages-v1-20260824T182300Z` — M7 headed-Darwin packages comparison
  against the incumbent Brewfile plus direct local Homebrew observations. All
  42 prescribed names, authority kinds, and presence states agree across 129
  predeclared fields; findings are in `m5-mbp-packages-v1-findings.md`.
- `m5-mbp-packages-catalog-v1-pre-20260824T194600Z` — complete pre-convergence
  local-catalog comparison. Hostctl and direct Homebrew observations agree on
  the exact 42-reference projection: 39 current and three outdated. Findings
  and the required post-convergence condition are in
  `m5-mbp-packages-catalog-v1-findings.md`.
- `m5-mbp-packages-catalog-v1-post-20260824T195000Z` — complete
  post-convergence run from the same precommitted recipe. The exact projection
  agrees at 42 present/current and zero absent/outdated.
- `m5-mbp-packages-ownership-v1-20260824T195500Z` — complete ownership-window
  run. It records hostctl -> retained Homebrew declaration -> hostctl with both
  projections healthy and an unchanged complete package inventory.
- `m5-mbp-services-v1-20260824T202000Z` — retained pre-hardening services
  observation.
- `m5-mbp-services-v1-20260824T203000Z` — acceptance comparison of five exact
  reviewed launchd units against direct `launchctl print` authority. All 19
  fields agree: five loaded, zero absent, five satisfied, with equal per-unit
  state and activity. Lifecycle ownership remains with launchd.
- `m5-mbp-services-domains-v1-20260831T004710Z` — exact-domain follow-up after
  the services 1.1 result shape made each launchd namespace explicit. All 24
  predeclared fields agree, including the `user` reference and four `gui`
  references; the structural observation window remained quiescent. Findings
  are in `m5-mbp-services-domains-v1-findings.md`.
- `m5-mbp-services-hermes-gui-v1-20261008T172210Z` — complete read-only
  comparison of the worktree m5 prescription after `hermes-gateway` selects
  `gui`. All 24 predeclared supervisor fields agree, including that reference
  loaded and running. It does not apply the prescription or compare an
  application readiness receipt. Findings are in
  `m5-mbp-services-hermes-gui-v1-findings.md`.
- `m5-mbp-services-ownership-v1-20260824T212007Z` — complete ownership window:
  exact aggregate incumbent park, exercised plist reversal, second park, and an
  unchanged healthy five-unit native projection throughout. The incumbent
  remains installed and re-loadable.
- `linux-services-v1-20260824T202300Z` — retained pre-hardening systemd-user
  observation.
- `linux-services-v1-20260824T203100Z` — acceptance comparison against a real
  systemd user manager in a disposable headless-Linux container. All 13 fields
  agree for running, dormant, and authoritatively absent units. Findings are in
  `linux-services-v1-findings.md`.
- `linux-packages-v1-20260824T183000Z` — M7 disposable headless-Linux packages
  comparison against direct dpkg installed-status records. All three fixture
  names, `deb` kinds, and presence states agree across 12 predeclared fields;
  findings are in `linux-packages-v1-findings.md`.
- `m5-mbp-managed-files-v1-20260824T185600Z` — M8 headed-Darwin managed-files
  comparison against direct incumbent filesystem observations. All 11 names,
  source digests, and exact link states agree across 39 predeclared fields;
  findings are in `m5-mbp-managed-files-v1-findings.md`.
- `linux-managed-files-v1-20260824T190100Z` — M8 disposable headless-Linux
  managed-files comparison against direct filesystem observations. The current,
  absent, and collision fixture states agree across 15 predeclared fields;
  findings are in `linux-managed-files-v1-findings.md`.
- `m5-mbp-managed-files-mutation-v1-20260824T200000Z` — first complete M9
  synthetic-link dry-run/forward/reverse/forward/cleanup window. It is retained
  as the earlier qualifying observation; the v2 run below carries stronger raw
  per-command detail.
- `m5-mbp-managed-files-mutation-v2-20260824T201500Z` — acceptance M9 window on
  the headed reference host. Five selected command results record dry run,
  forward, exact reversal, second forward, and cleanup reversal; all nine final
  status fields agree and the target ends absent. Findings are in
  `m5-mbp-managed-files-mutation-v2-findings.md`.
- `linux-headless-m6-20260824T172059Z` — retained incomplete headless secrets
  run. The direct TPM2 probe truthfully returned its nonzero partial-support
  status, which the first evidence recipe could not record.
- `linux-headless-m6-20260824T172213Z` — complete headless secrets comparison.
  Owner-only file create/overwrite/receipt and exact cleanup pass without a
  value leak; the platform's partial TPM2 result is recorded as unavailable and
  the sealed reference fails closed without a plaintext fallback. Findings are
  in `linux-headless-m6-findings.md`.

## Running on a host with no Go toolchain

m5 has no `go`. Both binaries are built on m4 and shipped, following PLAN.md's
M0 delivery constraint: copy to a temp path, move into place, `codesign --force
-s -`, never overwrite in place — macOS caches signatures per inode and kills
processes spawned from a binary overwritten underneath it.

```bash
GOOS=darwin GOARCH=arm64 go build -o /tmp/bundle ./scripts/bundle
# ship /tmp/bundle, ./hostctl, the recipe, and the host's prescription directory
# to a temp path; codesign both binaries; run; copy the bundle and its .raw/
# directory back; remove everything shipped.
```

Two provenance consequences are worth knowing before reading such a bundle: the
recipe reads as untracked (it ran from a temp path, so verify it by digest
against the committed copy instead), and the recorded binary digest is the
signed copy that ran on the far host, not the one built locally.
