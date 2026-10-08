# m5 Hermes gui-domain comparison findings

## Scope

This headed-macOS comparison records `services status` from the candidate
binary against the worktree prescription at
`/Volumes/Ephemeral/scratch/worktrees/hostctl-config-sca705/hosts/m5-mbp`.
The committed recipe compares that projection with direct, read-only
`launchctl print` observations. The prescription was not applied, no unit was
started or stopped, and no application readiness receipt was prescribed or
compared.

## Result

The 2026-10-08T17:22:10Z window is complete. All 24 predeclared fields agree:

- both observations report five total, five loaded, zero absent, and five
  satisfied references;
- sorted reference 1 is `hermes-gateway` in domain `gui`, state `loaded`,
  activity `running`;
- the other four references agree on name, domain, state, and activity;
- the bracketed structural storage inventory digest is unchanged before and
  after the service observation;
- the recipe was tracked and clean at record time.

The recorded bundle is
`m5-mbp-services-hermes-gui-v1-20261008T172210Z.bundle.json`; its adjacent raw
directory preserves stdout, stderr, capability assurance, the worktree
prescription listing, native declarations, and the process snapshot by digest.

## Boundary

Agreement here is supervisor observation only. A loaded, running, satisfied
unit is not application readiness. This run does not execute recovery argv,
does not verify an external effect, and does not change launchd lifecycle
authority. The receipt path stays out of the deployable prescription until
the application publishes `hostctl.application_readiness/v1`.
