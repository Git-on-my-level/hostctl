# m5 packages ownership window — 2026-08-24

Status: evidence complete; live config-source activation is intentionally
deferred to the already-required secrets prescription update.

## Ownership split

The typed per-host packages prescription owns the reviewed reference set and
health expectations. Homebrew remains the platform authority for catalogs,
dependency resolution, downloads, transactions, prompts, installation,
upgrades, and removal. Hostctl does not acquire those mechanisms and the
incumbent aggregate apply is not a permanent second owner.

`catalog_current` means current in Homebrew's installed local catalog with
auto-update disabled. It does not claim network or global freshness. The
headless dpkg adapter reports this capability unavailable because dpkg status
has no candidate catalog; it does not infer currency from presence.

## Evidence

- The earlier headed and headless M7 bundles compare declaration identity,
  kind, and presence.
- `m5-mbp-packages-catalog-v1-pre-20260824T194600Z` recorded the previously
  hidden incumbent-semantic gap: 42 present, 39 locally current, three outdated,
  with the exact hostctl and direct Homebrew projections equal.
- Direct `brew bundle install` through the retained platform authority upgraded
  only the three reported formulae and completed with all 42 declarations
  satisfied.
- `m5-mbp-packages-catalog-v1-post-20260824T195000Z` recorded 42 present and
  current, zero absent or outdated, using the same recipe committed before both
  runs.
- `m5-mbp-packages-ownership-v1-20260824T195500Z` exercised hostctl -> retained
  Homebrew declaration -> hostctl. Both hostctl projections were healthy, the
  retained declaration was satisfied, and the normalized complete inventory
  digest remained
  `sha256:33e7ff0f09d15e5284b7277a8466489cb300c57e06cd7a7ed85f5c883e6b0b49`.

## Forward activation

The candidate packages prescription changes all 42 expectations from mere
presence to `catalog_current`. It is committed separately. The owner's earlier
constraint forbids changing the installed config source unless a secrets
prescription requires it, so this record does not advance the live checkout by
itself. The secrets background-consumer cutover already requires such a
prescription update; activation will combine the reviewed commits, install the
supporting hostctl build first, advance the live source once, and verify 42/42
current before parking incumbent package orchestration.

## Reversal

Reversal parks hostctl package-health decisions and restores the preserved
Brewfile as the reviewed declaration presented directly to Homebrew. It does
not uninstall or downgrade packages installed during the forward window;
package removal cannot reconstruct the prior dependency graph. Forward again
requires the current typed prescription and a fresh hostctl doctor result.

No supervisor or package automation was enabled on this or any other host.
