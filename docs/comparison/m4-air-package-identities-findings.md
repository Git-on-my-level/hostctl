# Homebrew identity comparison — 2026-09-08

The accepted `m4-air-package-identities-20260908T1350` bundle is complete and
all eight predeclared fields agree with independent named Homebrew queries.
Five references are present: three have observed local-catalog drift, and two
request presence only. The references exercise a renamed rack (`sdl2`), a
tap-qualified formula, an orphaned installed rack, and ordinary core formulae.
No package was installed, upgraded, removed, or repinned during the comparison.

The adapter uses complete list snapshots for installed presence and versions,
then joins canonical catalog metadata using explicit authority identities and
matching versions. Named queries in the independent comparison delegate each
reference resolution to Homebrew itself. Alternate lookup names do not inflate
the native installed-package count. Unit tests separately exercise malformed
catalog arrays, ambiguous identities, outdated cask `name` fields, inconsistent
versions, and an installed package with unavailable catalog metadata.

The earlier `20260908T1348` bundle remains committed with its raw outputs. It
was refused because the prescription shared the author's dirty repository;
its structural window held, but no package result was produced. The accepted
recipe points to a clean detached prescription checkout at `e85c3a1`. This
changes source isolation, not compared fields, populations, or tolerances.

This comparison establishes agreement for these five references on this host.
It does not claim all installed packages are current, prescribe runtime major
upgrades, or cover Linux package-manager behavior. The existing dpkg behavior
remains subject to the native headless Linux CI suite.
