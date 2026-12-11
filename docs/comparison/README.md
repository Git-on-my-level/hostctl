# Comparison bundles

PLAN.md gates every milestone on a *recorded comparison on a real host*, and it
is explicit about what that means: "'Agrees', 'unchanged', and 'without
incident' mean a checked assertion in that bundle, not reviewer judgment from a
terminal transcript."

The rule and its tooling are public. Real-host recordings are not: a bundle
embeds real command lines and absolute paths on purpose, so the bundles, the
recipes they were recorded from, and their raw sidecars live in each host
owner's **private config repository**, next to the prescriptions they exercised
(SPEC §14.1). This directory holds this README and one synthetic worked example.

Earlier commits of this repository still hold real recordings from one host,
with its names, paths and command lines. That history is published as it is.
The credentials those recordings captured are revoked, and every commit must
pass the credential scan before the repository is first made public
(SPEC §14.1).

## The worked example

`example-census.recipe.json` compares a read-only `storage census` of a small
fixture tree with an independent walk by the platform filesystem
(`scripts/comparison/census-authority.py`). It runs at role paths
(`/srv/example`, `/opt/hostctl`) in a disposable Linux container with a
synthetic machine id, so it records the same shape anywhere without naming a
real host. `example-census-<UTC>.bundle.json` and its `.bundle.raw/` sidecar are
the recording; `make check-bundles` re-validates it, and
`TestCommittedRecipesLoad` holds the recipe to the loader.

```bash
make example-bundle      # re-record from a clone of HEAD in a container
make check-bundles       # validate the example (BUNDLES defaults to docs/comparison)
```

`make example-bundle` clones the committed HEAD into the container, so commit a
recipe change before re-recording, as the rule below requires.
`scripts/comparison/example-census-fixture.sh` builds the fixture and refuses
to run outside a container.

## Recording on your own host

1. In your private config repository, write a recipe next to the host's
   prescription, for example `comparison/<host>-<class>.recipe.json`, and
   **commit it** before the run.
2. From a checkout of this repository, record into that repository:

   ```bash
   make bundle RECIPE=<config-repo>/comparison/<host>-<class>.recipe.json \
               OUT=<config-repo>/comparison/<host>-<class>-<UTC>.bundle.json
   ```

   The recorder writes the bundle and its `<name>.bundle.raw/` sidecar beside
   `OUT`, and notes whether the recipe was tracked and clean in git at record
   time. Keep `OUT` outside the prescription directory the recipe snapshots,
   or the recording itself will show up as a change inside the window.
3. Commit the bundle, its sidecar, and any findings in the config repository.
   Keep bundles that did not qualify too (see below).
4. Re-verify the whole directory whenever this repository's schema or recorder
   changes, and before relying on the evidence:

   ```bash
   make check-bundles BUNDLES=<config-repo>/comparison
   ```

   The checker walks the directory for `*.bundle.json`, skipping `.git` and the
   `.bundle.raw/` sidecars, and exits 0 when every bundle conforms, 1 when any
   does not, and 2 when a bundle cannot be read or the directory holds no
   bundles at all.

Read-only recipes may be run against a live host. A recipe whose evidence
mutates anything must target a disposable fixture and say so in its own
evidence descriptions.

## How a run works

```bash
go run ./scripts/bundle record --recipe <recipe.json> --out <bundle.json>
go run ./scripts/check-bundle <bundle.json | directory>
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

A tolerance also has to come from somewhere: record the calibration it was
derived from (for example, paired free-space samples from both implementations)
in the config repository before the recipe is written, and cite it in the
recipe's `tolerance_basis`.

Evidence normally runs before and after the comparison window. A committed
evidence item with `"capture": "after"` is the narrow exception for an
attended or mutating fixture: it executes exactly once, after the read-only
comparison, so recording evidence cannot multiply a platform authorization
prompt or repeat a disposable mutation. At least one ordinary evidence item
must still bracket the window on both sides.

## Why quiescence is structural, not byte-for-byte

M1 asks for "a verified quiescent window ... with equal pre/post inventory
digests". Taken literally on a working host that criterion can never be met:
a class under test may *be* the machine's `TMPDIR`, and free space moves by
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

## What is kept

The bundle, its recipe, and the `.raw/` sidecar of every digested output, all
in the host owner's config repository. The sidecar is what makes the digests
checkable by someone who was not at the keyboard, so it is kept with the bundle
rather than left on the host that recorded it. This repository's
`TestCommittedRecipesLoad` holds the worked example and synthetic recipes in
`internal/comparison/testdata/recipes/` — which together use every incumbent
parser, status field kind and evidence kind — to the loader, and `make
check-bundles` re-validates the example: a schema change that invalidates
recorded evidence should fail loudly rather than quietly. Run the private
check as well before changing the schema or the recorder.

## Running on a host with no Go toolchain

Build both binaries elsewhere and ship them: copy to a temp path, move into place, and on macOS re-sign with
`codesign --force -s -`; never overwrite in place — macOS caches signatures per
inode and kills processes spawned from a binary overwritten underneath it.

```bash
GOOS=darwin GOARCH=arm64 go build -o /tmp/bundle ./scripts/bundle
# ship /tmp/bundle, ./hostctl, the recipe, and the host's prescription directory
# to a temp path; sign both binaries; run; copy the bundle and its .raw/
# directory back into the config repository; remove everything shipped.
```

Two provenance consequences are worth knowing before reading such a bundle: the
recipe reads as untracked (it ran from a temp path, so verify it by digest
against the committed copy instead), and the recorded binary digest is the
signed copy that ran on the far host, not the one built locally.
