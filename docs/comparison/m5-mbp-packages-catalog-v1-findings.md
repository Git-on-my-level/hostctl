# m5 package catalog-policy comparison findings

The pre-convergence real-host bundle is complete and agreeing across all seven
declared fields. Hostctl and direct local Homebrew authority observations both
reported 42 prescribed references present, 39 current in the installed local
catalog, and three outdated. The entire sorted reference projection, including
names, kinds, expectations, installed version sets, and catalog states, is
exactly equal.

This closes a gap the presence-only M7 comparison did not cover. The incumbent
bundle check treats a locally outdated formula as unsatisfied, while the first
hostctl packages contract called every installed formula healthy. The new
`catalog_current` expectation makes that difference visible without refreshing
repositories or claiming network freshness.

The three outdated formulae are ordinary package drift, not an adapter
disagreement. Convergence remains a direct Homebrew operation. A post-
convergence bundle must use the same precommitted recipe and record 42 current,
zero outdated before the incumbent aggregate package workflow is parked.

That post-convergence condition was subsequently met by
`m5-mbp-packages-catalog-v1-post-20260824T195000Z`: the same recipe recorded the
same exact projection with 42 current and zero outdated after direct Homebrew
convergence.

`m5-mbp-packages-ownership-v1-20260824T195500Z` then exercised the ownership
sequence hostctl -> retained Homebrew bundle declaration -> hostctl. Both
hostctl observations were healthy, the retained declaration was satisfied, and
the complete package inventory digest was byte-identical before and after. The
exercise changed authority selection only; it did not mutate package state.
