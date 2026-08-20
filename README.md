# hostctl

A CLI for agents to operate a host, where prescriptions are baked in as logic
rather than prose.

`hostctl` is to host operations what `agentctl` is to cross-agent delegation: a
stable, typed, agent-facing contract over mechanisms that differ per machine. It
answers questions about a host and takes bounded actions on it, in a way that is
identical to call and honest about what it can actually guarantee.

- **One implementation, many hosts.** Behaviour lives here. Desired state lives
  in a per-host config repo (`machine-config-<host>`), exactly as `agentctl`
  separates itself from `agentctl-config`.
- **Adapters, not forks.** A capability is implemented differently on a headed
  Mac than on a headless Linux box. Callers see one interface and a truthful
  capability projection describing what this host's adapter can really do.
- **Dry run is the default.** `plan` never mutates. `apply` requires an explicit,
  fresh, frozen plan.
- **Prescriptions are executable.** `doctor` asserts that the host matches the
  prescription *and* that the prescription still matches the host.

`hostctl` does not orchestrate fleets and does not report on them. `fleetctl`
observes and reports; `hostctl` acts and answers; `hostctl`'s structured output
is what `fleetctl` reads.

Status: M0 implements the read-only Darwin/APFS contract kernel. Available
commands are:

```text
hostctl context
hostctl capabilities storage [--require capability.constraint=JSON]
hostctl storage status
hostctl storage inventory
hostctl storage doctor
hostctl storage plan
hostctl storage apply --plan PATH --dry-run
hostctl config source init --remote GIT_URL --ref REF --plan
hostctl config source init --remote GIT_URL --ref REF
hostctl config source status
hostctl config source update --plan
hostctl config source update
hostctl schema
hostctl version
```

An explicit `--config DIR` always wins. Otherwise, a configured source selects
this host's prescription by its probed `host_id` from
`hosts/<name>/storage/ephemeral.{json,yaml,yml}`. The managed checkout is a
cache: edit and review in the private authoring repository, then run `config
source update`. Status and context expose the applied/checkout commits,
cleanliness, selected file, and content digests. Read-only commands never
fetch. Update is explicit and fast-forward only.

`make release VERSION=vX.Y.Z` builds stamped `darwin/arm64` and `linux/amd64`
binaries plus `SHA256SUMS`. Install without a target Go toolchain using:

```text
scripts/install.sh --binary dist/hostctl_vX.Y.Z_darwin_arm64 --plan
scripts/install.sh --binary dist/hostctl_vX.Y.Z_darwin_arm64
```

The installer writes every release to a new immutable path, atomically swaps a
symlink, and preserves the previous install as `hostctl.old`. Its default
prefix is `~/.local`; use an explicit absolute `--prefix` for a system install.

Planning emits a frozen, digested artifact but never writes it. `storage apply`
exists only as `--dry-run`: it re-checks a saved plan against the host and
reports what a mutating apply would do to every target, changing nothing.
Without `--dry-run` it refuses rather than acting. Mutating apply and secrets
are not implemented. See [SPEC.md](SPEC.md) and [PLAN.md](PLAN.md).
