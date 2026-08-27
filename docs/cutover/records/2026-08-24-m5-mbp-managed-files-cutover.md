# m5 managed-files class cutover — 2026-08-24

This record transfers only the 11 reviewed regular-document to exact-symlink
mappings in the live `managed-files` prescription. Source bytes remain owned by
the existing local document repository and symlink semantics remain owned by
the filesystem. Credential loaders, repository hooks, workspace routing,
skills, application directories, and supervisor units are not part of this
cutover.

## Evidence admitted before ownership moved

- hostctl implementation: `a489b65`
- live hostctl-config: `22530080fc8fd8e4c24705591f1d9da1aead685e`
- read comparison:
  `m5-mbp-managed-files-v1-20260824T185600Z.bundle.json`, complete with all 39
  declared fields equal
- mutation comparison:
  `m5-mbp-managed-files-mutation-v2-20260824T201500Z.bundle.json`, complete with
  all nine declared fields equal
- the mutation window recorded dry run, forward, exact reversal, second
  forward, and cleanup reversal on a synthetic target. The final target was
  absent and its durable receipt was `reversed`.
- `make ci` passed unchanged on Darwin and in the Linux container after both
  bundles were committed.

## Live adoption observation

After installing the pushed main build, a fresh live plan bound all 11
references and reported all 11 already current with zero actions. Its digest
was:

`sha256:9d42b471131f27181c917fe5ba7c8b6953ffd334e1d7eff472bacae2537bfbc3`

Both `managed-files apply --dry-run` and the exclusive-lock apply path accepted
that exact artifact, reported zero actions and `mutated: false`, and left all 11
links healthy. No running process or user LaunchAgent invoked either the
incumbent aggregate apply or a hostctl managed-files mutation.

## Single owner

From this record forward, hostctl is the acting convergence authority for these
11 mappings. The incumbent aggregate `apply` command is parked: invoking it
would touch the same links and therefore constitutes an explicit ownership
reversal, not ordinary maintenance. The incumbent binary remains installed and
usable for its retained read or class-specific responsibilities; it is not
deleted or made unrecoverable.

No hostctl managed-files automation or supervisor unit exists. Every mutation
still requires a human- or agent-saved fresh plan and an explicit apply command.
Nothing was enabled on another host.

## Reversal

Reversal of ownership does not require changing link text because both
authorities prescribe the same current mappings:

1. verify no managed-files receipt is `applying` or `reversing` and no hostctl
   managed-files process is active;
2. record that hostctl mutation is parked;
3. review the incumbent aggregate plan, including its non-managed-files effects;
4. invoke the incumbent aggregate apply only if those broader effects are also
   intended, then verify the same 11 exact links independently;
5. to move forward again, freeze a new hostctl plan from the current reviewed
   config and apply that explicit artifact.

The synthetic real-host window exercised host-state reversal in both directions.
This procedure preserves the separate authority reversal without pretending the
incumbent has a class-specific apply verb that it does not have.
