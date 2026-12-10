# Contributing to hostctl

hostctl is a portable host operation contract with one Go binary that
implements it. `SPEC.md` is the contract. `VISION.md` says why it exists.
`PLAN.md` says where each milestone stands. `AGENTS.md` lists the rules that
code review enforces; read it before changing behaviour.

## Build and test

You need the Go version named in `go.mod` and Python 3. A Linux container
runtime (docker or podman) is needed only for the Linux half of the suite.

```sh
make hooks        # once per checkout: installs the pre-push checks
make build        # builds ./hostctl
make check        # the fast tier: fmt-check, vet, test, test-scripts, check-secrets, check-doc-links
make ci           # the full bar: adds race tests, bundle validation, and the Linux container suite
```

`make check` is what the pre-push hook runs by default. Run `make ci` before
asking for a merge. A change is not ready while either fails.

## Where things belong

- **Behaviour lives in the binary.** Facts about a particular machine (its
  host id, roots, thresholds, incumbent tools) live in that host's own config
  repository and never in this one. A rule that can only be written as a
  host-specific branch in Go is a design failure.
- **Machine-readable contracts are declared, then enforced.** New commands and
  flags go in `internal/schema/json/command-contract.json`. New result codes go
  in `internal/schema/json/codes.json` with meaning and remediation. The
  conformance tests in `internal/conformance` fail until both are declared.
- **Normative documents name roles, not machines.** Do not put real hostnames,
  absolute home paths, or private tool names in `SPEC.md`, `PLAN.md`,
  `VISION.md`, `AGENTS.md`, or `docs/design-*.md`.
- **Never weaken a gate or a test to make a suite pass.** If behaviour changed
  on purpose, say so in the pull request and justify the new expectation.

## Proposing a new class or gate

A new storage gate, selector, or handler parameter is a change to the
prescription vocabulary (SPEC §10). Open an issue first with:

1. the concrete prescription that cannot be stated today;
2. what the new member means when its probe cannot answer (its indeterminate
   semantics); and
3. which candidate kinds it applies to.

Gates only narrow. There is no `or` and no `not`. A requirement that seems to
need one is usually two classes of different width. A new member must leave
every existing prescription byte-identical in meaning.

A new class follows the graduation sequence in SPEC §3: typed read, a recorded
comparison on a real host against the authority that manages that domain
today, a bounded plan, a dry run, then mutation. Start with a design document
under `docs/design-<name>-class.md` that states the boundary, the authorities
it reads, and its admission criteria. A design document is not an implemented
class.

## Recorded comparisons

Do not claim parity with an existing tool without a comparison bundle produced
by `make bundle` from a recipe committed before the run.
`docs/comparison/README.md` explains the procedure.

## Pull requests

Keep a pull request to one theme. Describe what changed, why, and which tests
cover it. State any check you did not run.
