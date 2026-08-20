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

`complete: false` means the bundle is a record of a run that did not qualify.
Those are kept. A discarded window is evidence; deleting it and re-running until
the numbers look good is the failure mode the whole apparatus exists to prevent.
