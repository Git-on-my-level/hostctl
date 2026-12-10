# hostctl

A CLI for agents to operate a host, where prescriptions are baked in as logic
rather than prose. Licensed under [MIT](LICENSE).

`hostctl` is a stable, typed, agent-facing contract over mechanisms that differ
per machine. Hand it any machine you own and it answers what is true there, what
it intends to change, and makes that change within stated bounds — identical to
call on a laptop and on a headless server, and honest about what it can
actually guarantee.

`hostctl` began as the replacement for a private, Mac-only maintenance tool;
that migration is complete.

- **Behaviour here, facts there.** This repository ships algorithms, adapters,
  and schemas, and contains no machine facts. A private per-host config repo
  ships roots, thresholds, names, and pins, and contains no behaviour.
- **Adapters, not forks.** A capability is implemented differently on a headed
  Mac than on a headless Linux box. Callers see one interface and a truthful
  capability projection describing what this host's adapter can really do.
- **Dry run is the default.** `plan` never mutates. `apply` requires an explicit,
  fresh, frozen plan.
- **Prescriptions are executable.** `doctor` asserts that the host matches the
  prescription *and* that the prescription still matches the host — the second
  direction being the one that catches a tool which has quietly stopped
  matching reality while still reporting success.
- **Prescriptions are declarative, and bounded.** Safety policy is stated as a
  closed vocabulary of typed gates the binary ships; a prescription composes
  them by conjunction only and can never name an executable, so a reviewer
  reading only the prescription can tell what may be deleted and why it is
  safe (SPEC §10).
- **It schedules itself.** `hostctl` derives, installs, and repairs the
  supervisor units that invoke `hostctl`, as a scheduled one-shot with no
  resident daemon — and touches no unit it did not derive.

## First run

A host does not need a config repository to start. Name an existing, empty
host root and the directories that hold your checkouts and worktrees:

```text
mkdir -p ~/.config/hostctl
hostctl storage init --config ~/.config/hostctl --root ~/code --plan   # show the document
hostctl storage init --config ~/.config/hostctl --root ~/code          # write it
hostctl config lint --config ~/.config/hostctl
hostctl storage plan --config ~/.config/hostctl
```

The starter (`storage/ephemeral.json`) is reviewable data. It is bound to this
host and valid for 90 days. Its classes are build output inside worktrees, whole
linked worktrees, re-creatable tool caches and, on macOS, Xcode DerivedData.
Every class is review-only and nothing is scheduled. A plan therefore
proposes nothing until you acknowledge candidates with `storage review`. Init
never overwrites an existing prescription. See
[SPEC §9.2](SPEC.md#92-starter-storage-prescription-storage-init) and
[the committed examples](docs/examples/storage-starter/).

`hostctl` pairs with [`agentctl`](https://github.com/Git-on-my-level/agentctl),
which owns what agent work is running while `hostctl` owns what the machine is.
The two share a shape — typed CLI, behaviour in the binary, specifics in a
separate reviewed config repo — and `hostctl` builds and runs with no knowledge
that `agentctl` exists: the one place they meet is a generic gate asking whether
another authority still claims a directory, which is the only honest way to
avoid reclaiming a worktree an agent is working in right now. Planning and
mutating apply each ask that authority; a plan-time absence is never reused as
proof that nobody claimed the directory before apply, and apply re-reads it
under the held storage lock before each candidate. An orchestrator that also
publishes start and release under that lock closes the race between work
starting and cleanup; a periodic observation does not, and the open-handle and
process checks at the moment of deletion still run either way.

A host with no orchestrator can still answer that gate. Add
`storage.claims_publisher` to the storage prescription and `hostctl` derives one
more unit of its own that runs `hostctl storage publish-claims` every minute.
That command observes the working directory, root and explicit build paths of
every process it may read, and publishes a `claims-v1` document as
`hostctl-processes`. A path stays claimed for ten minutes after its last process
leaves. If the observation is incomplete, nothing is published, the old document
expires, and cleanup of those worktrees stops rather than guessing. It cannot see:
- a paused session with no local process once that grace period passes;
- work done from another machine over a network mount;
- other users' processes;
- work that starts between its refresh and apply.

See [SPEC §11.3.1](SPEC.md#1131-the-built-in-process-observer) and the
[claims contract](docs/claims-authority-contract.md#the-built-in-process-publisher).

`hostctl` does not orchestrate fleets and does not report on them. A fleet
observer observes and reports; `hostctl` acts and answers; `hostctl`'s
structured output is what a fleet observer reads.

[VISION.md](VISION.md) states what this is for and where it is going.
[SPEC.md](SPEC.md) is the contract; [PLAN.md](PLAN.md) is the order in which the
contract gets earned.

Status: the contract kernel is implemented for Darwin/APFS and Linux filesystems.
Storage reclaim runs on both: plain trees, build output inside a worktree, and
whole linked worktrees pass the same apply gates on macOS and Linux, which
differ only in how open files are found (`lsof` on macOS, `/proc` on Linux).
The Linux real-host comparison recording is still owed (see PLAN.md M2L).
`storage`, derived `supervisor` units, `packages`, `managed-files`, retained
native `services`, and the headed/headless `secrets` class are implemented.
Secrets values never have a CLI get surface: status and
inventory are attributes-only, doctor performs configured audited
read-and-discard verification, and set is attended and overwrite-gated by default.
An exact file/sealed reference can opt into absent-only unattended creation.
`secrets resolve` returns native consumption selectors, never values. Managed
workspace admission and retention use a durable ownership ledger under the same
storage lock as cleanup; reservations are explicitly not hard quotas.

System supervisor scope is available for artifact derivation and read-only
observation as the declared nonroot owner. Administrative installation remains
an external deployment step; system-scope `apply` currently refuses. Existing
user scope is unchanged. See [scheduling and self-management](SPEC.md#12-scheduling-and-self-management)
for ownership and persistence limits.

See [Agent host lifecycle](docs/agent-host-lifecycle.md) for setup, new workflows,
guarantees, and the required external-claims migration. The
[implementation and verification report](docs/implementation-review-followup.md)
records what was tested and what still needs native validation.

GitHub Actions CI is disabled for this private repo. Checks run in the pre-push hook. Install with `make hooks`.

Available commands are:

```text
hostctl context
hostctl doctor
hostctl capabilities storage [--require capability.constraint=JSON]
hostctl capabilities secrets [--require capability.constraint=JSON]
hostctl capabilities packages [--require capability.constraint=JSON]
hostctl capabilities managed-files [--require capability.constraint=JSON]
hostctl capabilities services [--require capability.constraint=JSON]
hostctl storage init --config DIR --root DIR [--root DIR]... [--plan]
hostctl storage status
hostctl storage inventory [--matched-set]
hostctl storage doctor
hostctl storage plan
hostctl storage apply --plan PATH [--dry-run]
hostctl storage auto
hostctl secrets status
hostctl secrets inventory
hostctl secrets doctor
hostctl secrets set --ref NAME [--attended] [--overwrite]
hostctl secrets resolve --ref NAME
hostctl workspace status [--ref ID]
hostctl workspace acquire --ref ID --owner EXECUTION --bytes COUNT
hostctl workspace renew --ref ID --owner EXECUTION
hostctl workspace release --ref ID --owner EXECUTION
hostctl packages status|inventory|doctor
hostctl managed-files status|inventory|doctor
hostctl managed-files plan
hostctl managed-files apply --plan PATH [--dry-run]
hostctl managed-files reverse --plan PATH [--dry-run]
hostctl services status|inventory|doctor
hostctl config source init --remote GIT_URL --ref REF --plan
hostctl config source init --remote GIT_URL --ref REF
hostctl config source status
hostctl config source update --plan
hostctl config source update
hostctl config source schedule plan --operation install|enable|disable|remove
hostctl config source schedule apply --plan PATH
hostctl config lint --config DIR
hostctl schema
hostctl help
hostctl explain --code CODE
hostctl version
hostctl install check
```

Managed-source provenance uses the private Git ref `refs/hostctl/reviewed`, so
ordinary remote-tracking fetch/prune cannot overwrite it. A legacy marker is
accepted only when it equals the recorded applied commit; `config source update`
persists that verified migration before fetching. Status and doctor warn about
the cached reserved legacy name and linked worktrees sharing refs. Use a separate
clone for development. Status is local and read-only: it cannot verify whether
a colliding branch still exists on the remote. See SPEC §9 for failure semantics.

`context` includes a small table of contents under `result.prescriptions`: the
host manifest and every supported class document, their paths and file-presence
states, and an `inspect_argv` command that keeps the selected config root. This
index does not assert document validity or host health. Use `config lint` to
check the documents, and the class's inspection command to check the host.

Suggested follow-up commands and doctor subsystem commands retain an explicit
`--config` selection. Storage follow-ups also retain `--class` where accepted,
so a class-specific diagnosis leads to a class-specific plan. Suggestions do
not carry approvals forward; saved-plan and acknowledgement placeholders still
require caller input.

`config lint --config DIR` validates all supported documents in one host root,
including roots with no storage prescription. It reports every class under
`documents`, rejects malformed documents and conflicting host ids, and treats
expired documents as warnings. It does not access native secrets or inspect
prescribed workspace/source/target paths. Missing classes are explicitly absent;
a root with no supported documents is an error.

An explicit `--config DIR` always wins. Otherwise, a configured source selects
this host's prescription by its probed `host_id` from
`hosts/<name>/host.json` or a supported class prescription.
Legacy storage JSON/YAML remains supported; other classes use their declared
JSON files. A secrets-only host no longer requires a storage file. The managed checkout is a
cache: edit and review in the private authoring repository, then run `config
source update`. Status and context expose the applied/checkout commits,
cleanliness, selected file, and content digests. Read-only commands never
fetch. Update is explicit and fast-forward only. A mutating update that holds the
overlap lock writes `last-attempt.json` in the managed source base when the
attempt closes, so the last outcome is a bounded owner-only file rather than
`state.json` mtime or an append-only log. An already-enrolled host may
install a separate native timer that invokes that same update; it does not
fetch from storage auto or from read-only commands, and it does not init,
change remotes, or pull a binary.

On macOS, `make release VERSION=vX.Y.Z` builds stamped `darwin/arm64` and
`linux/amd64` binaries plus `SHA256SUMS`. Use `DARWIN_ARCH=amd64` on Intel Macs.
Darwin releases require CGO and a valid Developer ID Application identity in
the local Keychain. By default (`CODESIGN_IDENTITY=auto`), the signer selects the
valid identity whose certificate expires latest. Set `CODESIGN_IDENTITY` to a
certificate SHA-1 or an exact, unique identity name to pin the signer. Set
`CODESIGN_IDENTITY=-` for ad-hoc builds used in local testing. Release signing
fails if no eligible identity is available. The release verifies the stable
identifier (`CODESIGN_IDENTIFIER`, default `dev.hostctl.hostctl`), the
Developer ID signature, team identifier, hardened runtime and secure timestamp,
then runs the artifact to verify native Keychain support. Keep the identifier
and Developer ID team consistent across releases for macOS privacy grants.
On Linux use `make release-linux VERSION=vX.Y.Z`. Install without a target Go
toolchain using:

```text
scripts/install.sh --binary dist/hostctl_vX.Y.Z_darwin_arm64 --plan
scripts/install.sh --binary dist/hostctl_vX.Y.Z_darwin_arm64
```

The installer writes every release to a new immutable path, runs the staged
candidate's `install check` against this host's prescribed secret backings, and
only then atomically activates it at `<prefix>/bin/hostctl`. On macOS this is a
regular executable. On Linux it is a symlink to the archived binary. A
successful upgrade preserves the previous install as `hostctl.old`. `--plan`
runs that same check read-only and creates nothing. A candidate that lacks
`install check` or cannot support a prescribed backing leaves the active
executable, `hostctl.old`, and every lock inode unchanged. Absent or locked
credentials do not fail this check. The default prefix is `~/.local`. Use an
explicit absolute `--prefix` for a system install.

macOS identifies an unbundled privacy client by its resolved executable path
and checks its code requirement. When migrating from an older install, grant
the permission to the new regular executable at `~/.local/bin/hostctl` in
System Settings. A grant for a versioned symlink target or an ad-hoc signature
will not transfer to the new identity. Use the updated installer for subsequent
upgrades or to reinstall a prior Developer ID release for rollback. Full Disk
Access and Removable Volumes are separate permissions. The installer enrolls
neither permission.

Planning emits a frozen, digested artifact but never writes it. `storage apply`
re-checks a saved plan against the host. `--dry-run` reports what a mutating
apply would do and changes nothing. Without `--dry-run` it mutates only the
frozen plan's targets, after the same re-checks. `storage auto` plans and
applies in one process under a single exclusive class lock. An auto class that
is not plannable is skipped and reported; other auto classes still apply. When
the eligible set is larger than one safe invocation, auto may execute a
deterministic batch
of complete candidates and reports the exact remaining candidate and byte
backlog. Saved plan files never receive that auto-only authority, and a
candidate that cannot fit the ceiling is never split. Nothing installs a
supervisor unit implicitly. `supervisor plan --operation` derives an explicit
frozen install, enable, disable, remove, cutover, reverse, or run action for the
storage-auto unit; `config source schedule plan --operation` derives the separate
config-source update unit. `supervisor apply --plan` and `config source schedule
apply --plan` are the only mutation paths for those derived units. `capabilities supervisor`
reports whether the user supervisor is manageable, and `storage doctor` reports
derived-unit drift without repairing it. Darwin uses a LaunchAgent in the user
domain; Linux uses a systemd user timer plus one-shot service.

Not implemented, and named here so the gap is not mistaken for a feature:
external secret brokering or loader replacement, secret deletion, package
mutation, managed-files auto/templating/copy, and the remaining operational
classes named in SPEC §3.

### Headless macOS credentials

Explicit `file` secret prescriptions on macOS use the owner-only POSIX store,
with mode 0600 items under mode 0700 directories. This is same-account access,
not a hardware seal; encryption at rest remains volume-dependent and is not
claimed. `unattended_if_absent` permits only atomic creation of the exact
reviewed reference. Overwrite still requires an attended assertion. Keychain
prescriptions retain their native graphical-session checks and never fall back
to files. Darwin does not support `hardware_sealed` prescriptions.

Aggregate Darwin capability discovery describes the file backing scope;
`secrets resolve --ref NAME` checks the exact backing and returns only native
selectors. Hostctl writes and doctor reads are audited. External native file
reads bypass hostctl's journal and must enforce permissions before consuming
bytes in process. No CLI envelope contains a credential.

Whole-worktree auto classes may opt into a document-based judgment admission
policy. `hostctl storage judge` publishes bounded remote evidence verdicts;
`storage auto` and `storage apply` consume the document deterministically. This
widens admission for dirty/unsynced worktrees without bypassing claims or local
safety, and non-force Git removal may still refuse dirty trees. Use
`hostctl storage doctor` for publication and supervisor health. See
[the judgment-v1 operator guide](docs/judgment-v1.md) for enrollment, publisher
environment, failure semantics, and the exact assurance limits.

Judgment and retained-recovery review need no particular tool. A judged class
can run with no model (`judgment.publisher.adapter: host`) or reach one through
`agentctl`; retained recoveries can be reviewed through a plain file exchange
any person, script or model can answer
([the review exchange contract](docs/review-exchange-contract.md)).

For cleanup that may outlive the caller's tool timeout, use a reviewed
`supervisor plan --operation run` followed by `supervisor apply --plan PATH`
when the derived user storage unit is already installed and scheduled. The
native supervisor owns execution; apply only acknowledges submission. Observe
`storage activity` for a new receipt instead of keeping a terminal attached or
interpreting submission as success. Existing incumbent wrappers use their
owner's native execution interface. System-scope mutation remains unavailable.

Scratch worktree classes can explicitly discard ignored credential files and
ignored symlinks by setting `destroy.ignored_disposal` to
`"credentials_and_symlinks"` and `lifecycle: "ephemeral"` on **every** root of
that class. This applies only to `worktree_reclaim` with `destroy.scope:
"worktree"`; omission preserves the existing policy. Symlinks are discarded
without following them, and credential payloads never enter salvage. Other
special files still refuse cleanup. Other safety gates remain mandatory;
unique work requiring an intact recovery checkout stays at its original path.
Successful receipts report discarded credential and symlink counts. See
[SPEC §11](SPEC.md) for probe scope and preservation semantics.

Storage cleanup can aim above its paging threshold. Keep
`headroom.target_free_gib` at the storage SLO and set `headroom.goal_free_gib`
to the desired cleanup headroom (at least the target). The goal defaults to the
target when omitted. Auto keeps making bounded, verified-progress ticks below
the goal and returns to hourly cadence at the goal; between target and goal it
uses normal age gates and the existing per-tick limits. Receipts expose both
thresholds. `storage_slo_met` and maintenance paging continue to use the target.
