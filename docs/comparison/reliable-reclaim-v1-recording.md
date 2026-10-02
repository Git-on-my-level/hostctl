# Exact completion and generated fixture acceptance

Commit both `*-reliable-reclaim-v1.recipe.json` recipes and
`scripts/comparison/reliable-reclaim-fixture.py` before preparing or recording a
run. Ship that exact driver as `/tmp/hostctl-reliable-reclaim/fixture.py`, the
native release candidate as `hostctl`, the matching native bundle recorder
as `bundle`, and the native `scripts/comparison/reclaim-snapshot` helper as
`snapshot` in the same directory. Commit the helper before compiling it for each
native architecture from the final candidate source. Verify the driver digest against its committed
copy and ensure both staged binaries retain executable mode. The driver names
`/usr/bin/git` directly, matching hostctl's native Git authority and avoiding
PATH-dependent wrapper behavior for the authorized disposable fixture. Neither
a Go test nor a cross-compiled executable is native acceptance.

The fixture uses the real public `cli/cli` repository and public GitHub metadata.
PR 14441 has exact original HEAD
`6dcd7d36c914843c4c8bd695299c6804d6bf24a0`, squash merge
`97de969621be4915a607fcbb6e8e63a72494e138`, and merged time
`2026-09-14T13:03:21Z`. PR 14580 is an open exact-head task at
`5f85ec828f6d2fe28d81ba71a61b8a2181edfb6a`, preserved on origin's
`bagtoad/artifact-restore-version` branch. The driver independently reads the
actual API, native `ls-remote`, and Git ancestry. Any changed public fixture
identity aborts; a replacement requires another committed recipe/driver before
a new run. No mock GitHub reader, model invocation, secret payload, private
checkout, or ongoing service participates.

A prepared fixture whose final verification stopped on an assertion may be
finished with the newly committed driver's `finish-setup HOST_ID BINARY_SHA256
DRIVER_SHA256` operation. It compares the installed driver with the clean
materialized Git copy, checks the exact candidate binary digest, rechecks every
prepared path and authority binding, rereads public API/Git evidence, republishes
judgment, and compares current matched/eligible sets before writing the external
setup receipt. It never recreates a candidate or edits the prescription. A
unique unpublished commit may conservatively produce `uncertain` when its
GitHub metadata cannot be read; that exact decision and reason stay in the
receipt and exercise output, and it must never be admitted.

Before calling the driver or recorder, select an isolated disposable HOME and
XDG state root while preserving the existing native GitHub CLI configuration:

```sh
native_gh_config="${GH_CONFIG_DIR:-$HOME/.config/gh}"
fixture_home=/tmp/hostctl-reliable-reclaim/home
fixture_state=/tmp/hostctl-reliable-reclaim/state
```

On the headed Darwin reference host:

```sh
env HOME="$fixture_home" XDG_STATE_HOME="$fixture_state" GH_CONFIG_DIR="$native_gh_config" \
  /usr/bin/python3 /tmp/hostctl-reliable-reclaim/fixture.py setup \
  darwin:ABFC1ACA-A76D-5562-9415-025BE5D9E2B9
env HOME="$fixture_home" XDG_STATE_HOME="$fixture_state" GH_CONFIG_DIR="$native_gh_config" \
  /tmp/hostctl-reliable-reclaim/bundle record \
  --recipe /path/to/committed/darwin-reliable-reclaim-v1.recipe.json \
  --out /tmp/hostctl-reliable-reclaim/darwin-reliable-reclaim-v1-UTC.bundle.json
```

On the native headless Linux reference host, use the same commands with
`linux:e06af6e0a3b44262bf4410f72713f0f9`, the Linux native binaries, and the
`linux-reliable-reclaim-v1.recipe.json` recipe. Setup checks the identity the
candidate itself reports, provisions only its isolated owner-only storage lock,
and commits only its generated fixture prescription. It cannot reuse or replace
an ordinary host's runtime lock or enroll a supervisor service.

Prefer running the recipe in a clean materialized repository checkout so its
recorded git state is tracked and clean. A recipe copied outside Git must have
its digest checked against the prior committed recipe, and the bundle's
untracked provenance caveat must remain visible. Copy every resulting bundle,
including an incomplete one, together with its `.raw/` directory back to
`docs/comparison/`. Run `scripts/check-bundle` and inspect every comparison
outcome and the after-only exercise assertions. `complete:true` alone does not
mean acceptance; all four path/count comparisons must agree and the disposable
exercise must finish successfully.

The status oracle compares all seven discovered worktree roots and the one
eligible mutation root. It proves the clean remotely preserved open PR,
unique unfinished commit, claim, exact pin, marker, and private Git operation
remain. The Darwin after-only exercise asserts unchanged dry run, native non-force
removal of the exact squash-merged fixture, and survival of every retained root.
Darwin also verifies the ignored synthetic `node_modules` fixture's
exact digest, planning and frozen-apply refusal after changing that digest,
refusal after adding an unreviewed credential basename, and successful removal
after restoring the exact reviewed fixture. Linux currently records that both
worktree mutation and generated-fixture verification are unsupported, checks
their explicit refusal evidence, and retains all fixture candidates. Planning
eligibility still agrees with the native oracle. That is honest platform
coverage, not Darwin/Linux mutation parity.

The generated synthetic class uses a zero age threshold: native file ctime is
fresh and cannot be backdated by `utime`. Every admitted plan must contain the
exact expected candidate and be untruncated; an empty apply is never a successful
fixture removal.

The second after-only exercise provisions a separate owner-only disposable
configuration and local bare Git origin under the fixture's `safety/` directory.
It explicitly seeds an external document whose policy, authority ID, reason,
and output identify it as a controlled fixture. The snapshot helper only reads
the actual native local content binding. This checks the external document reader
and final mutation gates; it makes no claim that the real host or model publisher
would admit dirty synthetic work. The public completion publisher remains covered
independently by the first exercise.

The safety exercise requires visible dirty bytes to invalidate admission even
when native porcelain and the candidate root mtime are identical. It records the
old and new digests, current inventory, and frozen-plan refusal with no source
mutation. Native assume-unchanged and skip-worktree flags must produce empty
porcelain while the snapshot and inventory refuse admission. On Darwin, a fresh
controlled admission must preserve both tracked patch and nested untracked file
before removing the source. The exercise verifies manifest hashes and sizes,
exact untracked readback, and native `git apply --check` against the preserved
base. Linux records its explicit unsupported mutation refusal and leaves the
dirty source present. Fault-injected race and durability failures remain native
Go test evidence, separate from this CLI acceptance.

The first bundles at `20261002T191503Z` are preserved with all raw output. Both
pass schema validation and all four inventory comparisons. Linux completed with
unsupported mutation retention. Darwin is incomplete: its clean disposable
worktree removal succeeded, then the old generated fixture's age threshold
produced an empty plan. Those bundles do not establish acceptance for subsequent
safety fixes; final-source binaries require fresh fixtures and new recordings.

The first final-candidate attempt, stored under the `20261002T194000Z` batch
label, also preserves incomplete bundles from both platforms. All four native
inventory comparisons agreed. Darwin's clean removal and complete generated
fixture exercise succeeded. The safety exercise then observed correct hidden
index retention with `worktree_patch_not_preservable`; the driver had incorrectly
required the later `judgment_state_changed` gate. The corrected driver requires
the actual hidden-index safety reason and keeps the changed-binding requirement
for the dirty-byte case. This assertion correction requires another committed
driver and fresh recording, without changing the candidate binary. Bundle
interval timestamps, rather than the batch filename, state actual capture time.

The completed final-source recordings are
`darwin-reliable-reclaim-v1-20261002T194223Z.bundle.json` and
`linux-reliable-reclaim-v1-20261002T194143Z.bundle.json`. Both record
`complete:true`, four equal comparisons, tracked clean recipes from `1f82309`,
and unchanged structural inventory digests. Both pass `scripts/check-bundle`;
every retrieved raw payload's digest matches its filename. The candidate source
is clean `d65abec7dce9bd4c58630ea6c9ad38b82e86e2ec` (`v0.5.31`), and the
helper and candidate hashes independently matched staged artifacts before setup.
All explicit CLI receipts are beside each bundle in its `.receipts/` directory.

Both platforms passed hidden-index refusal and dirty-byte binding invalidation
with identical porcelain and root mtime. Darwin additionally passed clean
non-force removal, all generated credential fixture boundaries, and dirty
salvage with manifest/hash/readback verification plus native patch restore check.
Linux recorded unsupported mutation and preserved both ordinary and dirty
fixture trees; its successful recording does not claim mutation parity.
The controlled safety authority remains explicitly fixture-seeded, without
claiming real publisher admission for dirty work. Darwin preparation once stopped
on native `ls-remote` exit 128; the cause was not captured. The committed
`finish-setup` verifier rechecked all bindings and fresh public evidence before
the completed run, as recorded in
`reliable-reclaim-v1-preparation-20261002T194143Z.json`.

The next candidate adds an after-only Swift dependency exercise with a native
linked synthetic worktree, tracked `Package.swift`, and ignored
`.build/checkouts`. Its exact `posthog-ios/.npmrc` digest must admit the complete
generated candidate on Darwin under the existing dependency policy. Synthetic
GRDB deep test certificates, a Sparkle public-key-shaped fixture, and deeper
Firebase credential-name entries reproduce that bounded policy's context;
their inclusion does not establish credential assurance beyond the existing
depth-two scope. Changed proof bytes and a store-root `.env` must each withhold
planning and refuse the frozen apply. After restoring the exact fixture,
Darwin must remove only `checkouts` and retain the source worktree, registration,
and tracked manifest. Linux must keep the dependency tree with an explicit
unsupported proof-verification reason. The synthetic class uses age zero to
isolate credential-context behavior from fresh native ctime.

Timeout and recovery-reporting failures use the separate fault-injected native
Go tests `TestRemovalFailurePreservesRecoveryAndMutationEvidence` and
`TestApplyAndAutoReportPartiallyChangedNativeRemoval`, plus VCS timeout tests.
Those tests exercise native-removal errors, recovery-bundle paths, schema-valid
`mutation_uncertain` reporting, and absence of false applied-byte accounting.
The comparison driver does not induce an actual native Git timeout: killing a
deletion midway would add a nondeterministic fault and no stronger controlled
evidence. The new successful Swift apply asserts `mutation_uncertain:false`.
Failure reporting remains unit-backed evidence; successful native CLI behavior
remains independently recorded by the committed recipes. No next-candidate
source or binary has yet been accepted by updating these files.

The independent primary-copy exercise uses another native synthetic linked
worktree and local bare origin. The actual host publisher concludes it from
live default-branch evidence; the ignored synthetic `app/.env` contains more
than 1 MiB of known public fixture bytes. With `destroy.ignored_copies_of:
primary_worktree`, a primary reference symlink back into the candidate must
retain the sole copy at final apply. A regular outside reference whose bytes
then differ must also retain it, independently of unchanged local judgment
binding. Once a physically independent regular primary file matches exactly,
Darwin must remove the completed candidate while that primary file and its
verified bytes remain. Linux records unavailable native mutation and retains
the worktree in both symlink and matching-regular cases. No production
credential file, token, or payload participates.

All native judged worktree plans now require exactly one action rooted at the
candidate, with its exact native administrative root bound as metadata and no
separate administrative action. Native Git owns deregistration. Successful
results may omit `mutation_uncertain`; the fixture interprets that documented
absence as false. These assertions require the rebuilt final candidate after
the copy-proof and root-only planning fixes; an earlier v0.5.32 build is not
eligible for the next acceptance run.

The rebuilt v0.5.32 source `ebb222bc1a150afa817a59768b17271408c87ff2`
passed both committed native recipes at `20261002T210251Z`. Darwin recorded
21:02:51–21:03:37 UTC and Linux 21:02:53–21:03:01 UTC. Both bundles are complete,
schema-valid, and have four equal inventory comparisons with unchanged
structural digests. Each bundle's 12 raw payloads have verified digest filenames;
all four after-only exercise receipts and exact plans are saved alongside it.
The acceptance summary names both candidate and snapshot-helper hashes and
the exact completed exercise steps.

Darwin passed all previous cases, the Swift context admission/refusal/removal
cases, and the primary-copy symlink-back and mismatching-reference refusals.
Its independent regular primary copy preserved 2,280,000 synthetic bytes while
native Git removed the completed candidate. All judged worktree plans contained
one candidate-root action, the expected native administrative binding, and no
administrative action. Linux passed observation and binding checks and
explicitly retained candidates where native mutation or proof verification is
unsupported. This is recorded platform coverage, not Linux mutation parity.
This v0.5.32 batch had no failed attempt. These recordings did not install
production binaries or restore supervisor jobs. Timeout failure
reporting remains the separate fault-test evidence described above.

The remaining disposable trees and isolated runtime receipts are kept for
inspection after recording. Ordinary workspaces, ordinary host runtime state,
and native services are outside this exercise. Operational cleanup and fleet
installation require their own authorization and verification.

The v0.5.33 recipes add fresh whole-worktree ignored-content admission before
item and byte selection. The primary-copy exercise first requires an alias or
mismatch to be withheld in inventory with zero planned actions on both
platforms. Only after establishing an independent regular primary copy does it
freeze the positive plan; outside-reference changes must still fail Darwin's
independent final apply gate. Linux uses the shared read-only Git/filesystem
reader for this admission and still refuses native whole-worktree mutation.
Linux generated-fixture proof verification remains unsupported; the existing
Node and Swift assertions retain that explicit limitation.

The fifth after-only exercise creates two actually host-judged completed linked
worktrees against a disposable native bare origin. With largest-first ordering
and `automatic.max_items: 1`, a larger worktree holding a unique synthetic
ignored `.env` must be withheld before consuming any quota. Only the smaller
worktree with generated `node_modules` content may be eligible and planned.
Darwin's real `storage auto` must remove that smaller tree, preserve the larger
fixture's bytes and registration, and leave primary tracked source unchanged.
Linux must observe the same two matches and sole eligible path, then record
unsupported mutation with both trees preserved. Candidate allocation is
measured beforehand to establish the intended order; this fixture asserts the
item limit, while the separate native Go regression tests cover the byte limit.
All fixtures remain confined to isolated temporary runtimes and configurations.
These recipe changes are preparation only: native acceptance must wait for
committed source and recipes plus independently verified rebuilt artifacts.

The rebuilt v0.5.33 source `8a26778cb680575f1b4239479c69dbbb7c1016c3`
passed both committed native recipes at `20261002T213241Z`. Darwin recorded
21:32:53–21:33:38 UTC and Linux 21:32:55–21:33:03 UTC. Both bundles are complete,
schema-valid, and have four equal comparisons (seven exact matches and one
eligible root), unchanged structural digests, and tracked clean recipe evidence.
All 13 raw payload digests per platform are verified against their filenames.
The five after-only exercises and exact plans are preserved in each receipts
directory; the acceptance summary includes their identities and receipt hashes.

Initial primary-reference alias and mismatch each produce zero eligible paths
and zero planned actions on both platforms. The valid physically independent
regular primary copy produces one admitted root action. Darwin then refuses
both outside-reference changes at frozen final apply without mutation, and
removes the candidate only after restoring the identical 2,280,000-byte copy.
Linux independently observes the same copy admission before recording its
explicit unavailable native mutation capability.

The larger blocked and smaller generated worktrees both have actual native
host-completion verdicts. Both platforms observe two matches and only the safe
smaller eligible root, with a single untruncated largest-first plan under
`max_items: 1`. Darwin's real scoped auto applies that one root and preserves
the unique ignored credential-shaped fixture, its Git registration, and primary
source. Linux selects the same root and refuses mutation, preserving both trees.
The Darwin removal receipt measures 1,808 bytes and observes zero physical free
bytes gained; the filesystem and native registration independently confirm
removal. This tiny fixture accepts selection and removal behavior and makes no
claim of a physical-capacity improvement. The item quota is recorded here; byte
quota regression remains covered by the separate native Go tests.

All previous clean completion, unfinished/open task retention, claims/pins/
markers/private operations, hidden-index refusal, dirty-content binding, Darwin
salvage, generated exact-proof and Swift-context assertions also passed. Linux
still explicitly retains generated-fixture proof candidates where their reader
is unsupported. This batch had no failed recording attempt and performed no
production installation or supervisor mutation. Remaining disposable fixtures
and all superseded v0.5.32 evidence remain available for inspection.

The v0.5.34 release source `ac325c22ad1f97a2125c45ba20dd506a0cc05770`
passed both committed native recipes in batch `20261002T224114Z`. Darwin recorded
22:45:22–22:46:11 UTC and Linux 22:47:15–22:47:23 UTC. Both bundles are complete
and schema-valid, with four equal comparisons, seven matched roots and one
eligible root, tracked clean recipe provenance, and unchanged structural
inventory digests. All 14 raw payload hashes per platform and all six after-only
exercise receipts were independently verified. The acceptance JSON records the
release, recipe, driver, helper, recorder, archive and receipt hashes.

The new oversized-patch fixture commits exactly 5 MiB of synthetic text and
reduces the dirty candidate to 512 KiB. Native Git renders a 4,756,047-byte patch
on both platforms, above the unchanged 4,194,304-byte salvage cap. Its raw dirty
snapshot remains bindable. An explicitly fixture-seeded judgment document binds
both worktrees after independent native bare-origin default ancestry checks;
this exercise does not claim host or model publisher parity. Inventory withholds
the larger candidate with `worktree_patch_not_preservable` before the single
largest-first item budget. Both platforms match two roots and admit and plan
only the smaller preservable root. Darwin's actual scoped auto removes that root
and its exact native administration with one applied action and no failure,
skip or uncertainty. The blocked dirty bytes, root, administrative directory,
native Git registration and primary source remain; no oversized salvage
manifest is published. Linux observes the same admission and frozen plan, then
refuses unavailable native mutation and preserves both registrations. Darwin
measures 131 logical bytes removed and observes zero physical free bytes gained;
this tiny fixture asserts selection and removal rather than capacity improvement.

All earlier completion, retention, content binding, salvage, exact generated
proof, Swift dependency scope, independent primary-copy and ignored-content
quota assertions passed unchanged. Linux still explicitly retains candidates
whose generated fixture proof reader is unavailable. Two preparation-only
rejections are preserved with the receipts: the temporary Darwin transport
validator initially rejected ordinary archive directories, and the Linux runner
initially selected root's empty GitHub configuration. Safe archive directories
were then permitted, and the parent-confirmed existing Ubuntu-owner native
GitHub configuration was selected for fresh Linux preparation. Neither correction
changed a committed recipe, assertion or runtime source. Both successful
recordings had no failed evidence command. No production installation, cleanup,
configuration update or supervisor change was performed.
