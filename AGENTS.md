# Repository instructions

This repository implements a portable host operation contract.

When changing code or design:

- Preserve existing host authorities. `hostctl` wraps and standardises the
  mechanisms a host already has; it does not replace launchd, APFS, Keychain,
  systemd, or a host's own config repo. It schedules itself *through* the host's
  supervisor rather than instead of it.
- Own only what you derive. `hostctl` may write, load, unload, and remove the
  supervisor units that invoke `hostctl`, and nothing else. Every other unit on
  the host is a fact it reports and never touches. The one exception is an
  explicit, recorded cutover step that names the exact incumbent unit being
  disabled, authorised in SPEC §11.6's shape (SPEC §12).
- Do not add a second desired-state store. Desired state lives in the per-host
  config repo. This repository holds behaviour, not machine facts.
- Behaviour is generic; prescriptions are specific. A rule that can only be
  expressed by adding a host-specific branch to this binary is a design failure,
  and so is a prescription that has grown into a program. If you find yourself
  writing either, you have hit the expressiveness contract of SPEC §10: the
  right move is to propose a typed gate predicate or handler parameter under
  §10's admission and audit rules — never a host branch, never an executable
  hook, and never a new composition construct in the gate language. If the
  policy needs judgement no closed predicate can state, it belongs to a decider
  (SPEC §11.6), not to the vocabulary.
- hostctl decides safety, not value. Whether something is worth keeping is a
  decider's call — a person, a model, or a prescription for content that is
  never unique. hostctl makes any decider's answer safe to act on when it is
  attributable, bound to the exact state judged, fresh, and re-derived from
  live state before acting (SPEC §1, §11.6). When a rule only refuses because
  hostctl cannot judge a case, the fix is an authorised-decision path, not a
  new prohibition and not a relaxed gate. Deciders supply judgements, never
  facts hostctl can observe.
- Normative documents are written public-first. `VISION.md`, `SPEC.md`,
  `PLAN.md`, `README.md`, and this file name roles — "the incumbent authority",
  "a headless Linux host" — never real hostnames, absolute home paths, or
  private tool names. Real identifiers belong in recorded evidence, and
  real-host comparison evidence is recorded in the host owner's private config
  repository, not in this one. Recordings made before that rule are not in the
  tree but remain in this repository's history, which is published with them
  once every commit passes the credential scan (SPEC §14.1).
- Never claim a capability an adapter can only infer. If the adapter cannot
  verify it on this host, its status is `degraded` or `unavailable`, with a
  constraint saying why.
- Capability constraints must carry assurance, not just availability. Two
  adapters that both "support" a verb with materially different security or
  durability properties must be distinguishable without reading source.
- Make every behaviour deterministic without requiring a model to remember
  policy. If a rule matters, it is a gate in code with a test, not a sentence in
  a document.
- Define JSON shapes, exit behavior, idempotency, and failure semantics
  alongside compact agent-facing text.
- Read-only commands perform no hidden network or filesystem mutation.
- Fail closed. An error, a timeout, or an ambiguous probe means "not safe", never
  "safe to proceed".
- Every destructive step re-verifies its own gates immediately before acting, on
  the exact path it is about to touch.
- No silent caps. A run that stopped early because of a limit, a deadline, or a
  budget says so in its output.

Before accepting a design change, check it against both a headed macOS host and
a headless Linux host. A design that only works where a human can approve a GUI
prompt is not done.

GitHub Actions CI is disabled for this private repo and branch protection is unavailable, so nothing server-side checks a push or a merge. Checks run in `.githooks/pre-push` on push, and `make merge-pr` (see Merging) on merge. Run `make hooks` once per checkout — without it, pushes run no checks. `git push --no-verify` skips the hook. The fast tier (default) runs `make fmt-check vet test test-scripts check-secrets`. `make check` and `make ci` also run `make staticcheck`, which the hook does not. `PREPUSH_FULL=1` (or `.githooks/pre-push --ci`) adds the rest of the macOS host-safety job — `test-race`, `check-bundles`, `release-darwin`, the reduced-Keychain test, a cross-compiled `release-linux` — and the Linux container suite (`make test-linux`) when a working docker or podman is on PATH; with no container runtime the summary records `SKIP test-linux`, which does not fail the push. `make ci` remains the broader local bar, including the Linux container suite, and does not build release archives.

Run `make ci`. Do not claim parity with an existing tool without a recorded
comparison run on a real host — and "recorded" means a comparison bundle
produced by this repository's `make bundle` from a recipe committed before the
run, stored with its recipe and raw sidecar in the host owner's private config
repository and re-verified there with `make check-bundles BUNDLES=<dir>`. A
terminal transcript is not a recording. This repository keeps the tooling and
one synthetic worked example; see `docs/comparison/README.md`.

That bar applies to **every class, without exception**, including classes that
only read. A class with no incumbent is compared against the platform's own
authoritative tooling; a class with nothing to compare against at all is not
ready to be specified (SPEC §3).

## Merging

Merges to `main` go through `make merge-pr PR=<n>`. It builds the merge commit
of the PR head into the current tip of `main` in a throwaway worktree, runs
`make ci` on exactly that commit, records the result as the commit status
`hostctl/make-ci` on the PR head, and on a pass lands the tested commit itself
with a plain, never forced, push to `main`. The push is accepted only as a
fast-forward of the tested base, so if `main` moved, nothing lands and the run
asks for a rerun. GitHub then shows the PR as merged, and the same record is
posted on the landed commit. The push runs this checkout's own pre-push hook
when it is installed; that is expected, not bypassed.

- The GitHub merge button and a hand-typed `gh pr merge` skip the only check of
  the PR merged into current `main`. Do not use them. The pre-push hook tests a
  branch, never the merge.
- `make main-status` exits 0 only when `main`'s tip carries a passing
  `hostctl/make-ci` record. Anything else means `main` is red or unverified.
- A red `main` is fixed before anything else merges: `merge-pr` refuses while
  `main`'s tip is recorded as failing, except for the fix itself, merged with
  `MERGE_PR_FLAGS=--fixes-main` (recorded in the status). `MERGE_PR_FLAGS=--dry-run`
  runs the check without recording or merging.
- `make main-check` runs `make ci` on `main`'s tip and records the result
  there, so a red `main` is recorded red. Run it after any merge that did not go
  through `merge-pr`, and whenever `make main-status` shows no passing record.
- `merge-pr` creates its throwaway worktree under `$TMPDIR`; on a host whose git
  only allows linked worktrees under a managed root, set
  `HOSTCTL_MERGE_WORKTREE_DIR` to a directory there.

## Enforced contract gates

The rules above are not review guidance; the load-bearing ones are executable.
If your change needs an exception to one of these tests, you are changing the
contract, not the code — update the normative document and the gate together.

- **Command surface and grammar** are declared in
  `internal/schema/json/command-contract.json`, enforced from both sides in
  `internal/conformance`: `TestParsedGrammarMatchesContractTable` proves every
  table entry parses and fuzzes recombinations of the table's own tokens, and
  `TestParseComparisonLiteralsAreDeclaredInContractTable` extracts every string
  literal `App.Parse` compares argv against, so a brand-new verb or flag token
  the fuzzer could never generate still fails until the table declares it.
- **Envelope shape, exit codes, ok/exit agreement, side-effect class, and
  ready-config refusals** for every command in every config state are enforced
  by `TestEnvelopeConformanceMatrix` in `internal/conformance`.
- **Read-only commands mutate nothing**: `TestRealBinaryReadOnlyCommandsMutateNothing`
  runs the real binary in a sandbox and fails on any created, removed, or
  changed path. `TestRealBinaryParseFailureEmitsOneErrorLine` pins argv parse
  failure (one JSON error line on stderr, empty stdout, exit 1), and
  `TestHelpIsPlainTextOnStdoutAndTouchesNothing` in `internal/app` pins help
  (plain text on stdout, exit 0, nothing run).
- **Every emitted code is registered** in `internal/schema/json/codes.json`
  with meaning and remediation, both directions, via
  `TestCodeRegistryIsExhaustive` in `internal/conformance`. New dynamic code
  construction fails closed until declared in the registry's `dynamic_codes`.
- **The Go config validator and the bundled storage-config schema agree** on a
  fixture corpus (`TestGoValidatorAndStorageConfigSchemaAgree` in
  `internal/config`); a divergence passes only through the reviewed
  `knownDivergences` map. `TestValidatorCoversEveryBundledKeyword` in
  `internal/schema` fails closed on any schema keyword the test validator
  cannot assert.
- **Plan canonicalization is pinned**: `TestPlanDigestGolden` in
  `internal/storage/plan` fixes the digest of a golden artifact. Re-pinning it
  is a breaking change to every recorded plan digest and must be treated as
  one.
- **Recorded comparisons stay valid**: `make check-bundles` (part of `make ci`)
  re-validates the worked example in `docs/comparison/` against
  `comparison-bundle.schema.json`, and fails on a directory with no bundles;
  `make check-bundles BUNDLES=<dir>` does the same for a private config
  repository's evidence. `TestCommittedRecipesLoad` in `internal/comparison`
  holds the example and the synthetic recipes in its `testdata/` — which
  together use every incumbent parser, status field kind and evidence kind —
  to the loader. A schema or validation change that invalidates recorded
  evidence fails here rather than silently orphaning it; run the private
  check too before changing either.
- **The compared tool cannot record the comparison**:
  `TestHostctlBinaryDoesNotLinkTheHarness` fails if `cmd/hostctl` ever links
  `internal/comparison`. PLAN.md M1 reserves bundle and plan-file writing to the
  external harness.

## Things a future agent will otherwise get wrong

Recorded because each has already cost time or nearly shipped a defect.

- **Gates only narrow. There is no `or` and no `not`.** When a requirement
  looks like "A or B", it is almost always two prescriptions of different width
  rather than one prescription with a disjunction. Write the narrower class and
  the wider class; do not widen the gate language. The set of destroyable items
  widens only through Selection or an authorised decision. SPEC §10.2, §11.1,
  §11.6.
- **A clean working tree is not an absence of local work.** A linked worktree
  paused mid-rebase reports an entirely empty status while holding rewritten
  commits that exist nowhere else. Verified, not theorised. Any "is this safe to
  delete" check built on status output alone is wrong. SPEC §11.1.
- **"Did not look" and "looked and found nothing" are different answers**, and
  collapsing them is the single most repeated mistake in this codebase's
  problem domain. It applies to probes, to incumbent parsers, to comparison
  observations, and to external authorities. An absent class in a document is an
  error, not an empty result.
- **A green run that did nothing is the motivating incident.** Zero eligible can
  be healthy, so it can never be inferred as healthy. Coverage floors,
  structural reconciliation, `ineffective_reclaim`, and
  `gate_indeterminate_saturation` all exist to make silent inaction loud.
- **Safety verdicts are candidate-atomic.** A gate whose verdict can be
  invalidated by the same run that consulted it is not a gate. Evaluate once per
  candidate and act on the whole expansion or none of it.
- **Prescriptions name data, never executables.** An authority is named by id
  and a document path; `hostctl` ships the reader. A prescription that names a
  tool, or a binary that scans the host for tools it recognises, has broken the
  model. The reason is that a prescription digest must bind its meaning; a
  model's judgement enters as an attributable, state-bound answer, not as code.
- **A spec permission is not a code permission.** SPEC may admit a decision path
  the binary does not implement yet (SPEC §14, open question 6). Until the code
  gate changes, that case still fails closed; never describe it as available.
- **Normative documents are written public-first.** Roles, not hostnames; no
  real absolute paths, usernames, or private tool names in `SPEC.md`, `PLAN.md`,
  `VISION.md`, `AGENTS.md`, or `docs/design-*.md`. Real-host comparison
  evidence is raw by design and is kept out of this repository's tree: new
  recordings live in the host owner's private config repository, and earlier
  ones remain only in history (SPEC §14.1). The worked example in
  `docs/comparison/` uses role paths and a synthetic host id.
- **Delegated work is not believed until verified here.** Run the suite
  yourself. A claim that a failure is pre-existing must be proved by stashing
  and re-running at clean HEAD; it has twice been claimed and twice been false.
- **When you cannot express an incumbent's policy, add a vocabulary member.**
  Six gaps were found this way in one night — `exclude_globs`,
  `exclude_markers`, `min_size_bytes`, `entry_types`, `prune_at_match`, and the
  worktree handler. Each surfaced as a refused prescription or a recorded
  disagreement, and each was fixed by an additive Scope or Selection member that
  left every existing prescription byte-identical. The wrong answers, in order
  of how tempting they are: a host-specific branch in the binary, a
  cross-class precedence rule, or quietly accepting the disagreement. §2 forbids
  the second outright.
- **A delegate that reports "running" may be dead.** Check for changed files and
  a live process, not just the tracker's state. One delegate ran ninety minutes
  with an empty worktree and a process that no longer existed.
- **Never weaken a gate or a test to make a suite pass.** If behaviour
  legitimately changed, say so and justify the new expectation explicitly.
- **An unshipped `docs/design-*-class.md` is not the product.** Graduated
  mutating classes are listed in SPEC (`storage`, `secrets`, `managed-files`,
  supervisor). A candidate class that says it is read-only does not make
  hostctl read-only and is not a veto against those classes.


## Lifecycle invariants added in this change

- Never turn workspace lease expiry into permission to reclaim or overwrite its
  owner. Only explicit release starts retention; missing enrolled state is unsafe.
- Workspace admission and destructive cleanup must use the same storage lock
  inode. Do not replace it, synthesize it during mutation, or allow a polling
  claims publisher to claim coordinated task admission.
- Native secret resolution is metadata only. Do not add raw values to envelopes,
  logs or model context; native consumption bypasses hostctl's access journal.
- Unattended creation applies only to a reviewed exact reference while absent.
  Keep atomic no-clobber publication even though hostctl writers also take a lock.
- A scoped successful cleanup cannot overwrite whole-host maintenance freshness.
  Preserve begun-but-unfinished evidence and contract-defined numeric exit codes.
- Test the actual release artifact on its platform. A no-CGO Darwin binary must
  never advertise native Keychain as executable. Compatibility shims are not
  native toolchain or platform validation and must never enter production source.
