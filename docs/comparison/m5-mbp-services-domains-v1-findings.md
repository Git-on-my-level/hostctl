# Exact launchd-domain comparison findings

## Scope

This headed-macOS comparison records the versioned services projection after
each prescribed launchd reference selected its exact `gui` or `user` domain.
The committed recipe compares hostctl with direct, read-only `launchctl print`
observations. It does not transfer lifecycle ownership from launchd or mutate a
native unit.

## Result

The 2026-08-31 window is complete. All 24 predeclared fields agree:

- both observations report five total, five loaded, zero absent, and five
  satisfied references;
- every reference name, selected authority domain, state, and activity agrees;
- the user-domain running reference is observed in `user`, while the other four
  references remain in `gui`;
- the bracketed structural storage inventory digest is unchanged before and
  after the service observation.

The recorded bundle is
`m5-mbp-services-domains-v1-20260831T004710Z.bundle.json`; its adjacent raw
directory preserves stdout, stderr, capability assurance, native declarations,
and the process snapshot by digest.

## Boundary

This run proves parity for the reviewed references on one headed macOS host. It
does not claim launchd lifecycle control, aggregate supervisor run health, or a
new Linux comparison. The existing systemd-user comparison remains the Linux
evidence, and absent same-label cross-domain behavior is pinned by adapter and
projection tests rather than manufactured on this host.
