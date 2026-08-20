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
  disabled (SPEC §12).
- Do not add a second desired-state store. Desired state lives in the per-host
  config repo. This repository holds behaviour, not machine facts.
- Behaviour is generic; prescriptions are specific. A rule that can only be
  expressed by adding a host-specific branch to this binary is a design failure,
  and so is a prescription that has grown into a program. If you find yourself
  writing either, you have hit the expressiveness contract of SPEC §10: the
  right move is to propose a typed gate predicate or handler parameter under
  §10's admission and audit rules — never a host branch, never an executable
  hook, and never a new composition construct in the gate language.
- Normative documents are written public-first. `VISION.md`, `SPEC.md`,
  `PLAN.md`, `README.md`, and this file name roles — "the incumbent authority",
  "a headless Linux host" — never real hostnames, absolute home paths, or
  private tool names. Real identifiers belong in recorded evidence under
  `docs/`, which has its own unresolved publication question (SPEC §14.1).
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

Run `make ci`. Do not claim parity with an existing tool without a recorded
comparison run on a real host — and "recorded" means a comparison bundle in
`docs/comparison/`, produced by `make bundle` from a recipe committed before the
run. A terminal transcript is not a recording. See `docs/comparison/README.md`.

That bar applies to **every class, without exception**, including classes that
only read. A class with no incumbent is compared against the platform's own
authoritative tooling; a class with nothing to compare against at all is not
ready to be specified (SPEC §3).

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
  changed path. `TestRealBinaryParseFailureEmitsUsageOnly` pins the argv
  parse-failure exception (usage on stderr, empty stdout, exit 1).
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
  re-validates every bundle in `docs/comparison/` against
  `comparison-bundle.schema.json`, and `TestCommittedRecipesLoad` in
  `internal/comparison` holds every committed recipe to the loader. A schema or
  validation change that invalidates recorded evidence fails here rather than
  silently orphaning it.
- **The compared tool cannot record the comparison**:
  `TestHostctlBinaryDoesNotLinkTheHarness` fails if `cmd/hostctl` ever links
  `internal/comparison`. PLAN.md M1 reserves bundle and plan-file writing to the
  external harness.
