# Shared conventions (draft v0)

Status: proposed. Scope: the CLI tools in the agent tooling family. Out of
scope for now: the multica product fork, agent-nexus-saas, zk-relay and
tailslip, which have not been surveyed for these rules.

Each rule below is either already used by two or more tools or cheap to add.
None of them requires shared code between repositories.

1. **Layout.** `cmd/<tool>/`, `internal/`, `schemas/` for machine-output
   schemas, `docs/`, and a `Makefile` with `make check` and `make release`.

2. **Read-only by default.** Any command that changes state first produces a
   frozen, digested plan, then applies that plan. Read commands perform no
   hidden writes or network calls.

3. **JSON spelling.** Every read command that has machine output accepts
   `--json`. A tool that already uses `--format json` keeps it as an alias.

4. **Exit codes.** The baseline is the table in
   [JSON-CONTRACT.md](JSON-CONTRACT.md#exit-codes). Exit `1` means a degraded
   or partial result, not a crash. A tool with its own code registry maps its
   codes to the baseline at its output boundary.

5. **Config.** JSON under the user's config directory, in a `<tool>/` folder,
   with a `schema_version` field. Tools that keep reviewed tables in TSV keep
   TSV. TOML is an outlier to migrate later, not now.

6. **Config sources.** A tool that reads a shared config repository offers
   `config source init`, `status` and `update`, with `--plan` on the verbs that
   change the managed checkout. The managed checkout is a cache. Edits happen
   in the authoring repository.

7. **Install and release.** A release publishes a checksum file named
   `SHA256SUMS`. The installer writes an immutable, versioned path, runs
   `<tool> install check`, and only then swaps a symlink. Reference:
   `scripts/install.sh` in the hostctl repository. agent-nexus keeps
   `checksums.txt` (decided 2026-11-07): its own `scripts/install-anx.sh` and
   anx-fleet-sync's CI both read that name, so renaming it would break both.

8. **Landing.** Private repositories gate pushes with a local pre-push hook
   that runs the repository's `make check`. None of them depends on hosted CI.
   Direct-to-main or pull request is a per-repository choice, written in that
   repository's agent instructions.

9. **Secrets.** No machine output and no config repository carries a secret
   value. Each tool keeps its own secret guard. The guard code is not shared.

10. **Works with.** Each repository's README has a short section that names the
    neighbouring tools it calls or reads, and the schema version it expects.
    The section links to these documents rather than copying them. Public
    repositories (agentctl, coordkit, agent-nexus, zk-relay, tailslip) name only
    other public tools and do not link to these private documents (decided
    2026-11-07).
