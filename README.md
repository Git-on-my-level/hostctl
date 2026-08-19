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
hostctl schema
hostctl version
```

Select a local prescription checkout with `--config DIR`. Without a ready
config, factual status and inventory remain available and prescription fields
are `null`; doctor and plan refuse prescription agreement. Planning emits a
frozen, digested artifact but never writes it; `apply`, secrets, and a Linux
adapter are not implemented. See [SPEC.md](SPEC.md) and
[PLAN.md](PLAN.md).
