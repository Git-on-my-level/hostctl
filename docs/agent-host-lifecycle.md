# Agent host lifecycle

This extension completes cooperative resource ownership and native credential
**discovery** without adding a fleet orchestrator, a credential vault, or a policy
programming language. The execution harness, not a model's memory, should perform
workspace acquisition, renewal and release. `hostctl help`, `schema`, and `explain`
remain the machine-readable discovery surfaces.

## Guarantees and boundaries

Workspace reservations are **cooperative accounting, not filesystem quotas**.
They coordinate participating callers under the storage lock, enforce an admission
floor, and preserve ownership during cleanup. Arbitrary same-user processes can
bypass this interface. The returned `hard_quota` is always false. Reservations are
conservative: requested capacity stays reserved even after some of it has been
written, so accounting may double-count occupied bytes. Backing-pool thin
provisioning and hard per-workspace quotas are not implemented.

`--owner` and `--attended` are caller assertions, not authenticated identities or
independent human approvals. A plan digest binds content, not human intent. Native
credential consumers run outside hostctl's access journal. These distinctions are
part of the result schemas; callers must not advertise stronger guarantees.

## Class-independent configuration

A host no longer needs a dummy storage prescription to use secrets or workspaces.
An explicit `--config DIR` names the host's configuration root. Managed discovery
recognizes `hosts/<name>/host.json` and the supported class prescriptions, deduplicates
classes within a host root, and rejects conflicting host identities.

An optional `host.json` contains only the identity envelope:

```json
{
  "schema_version": "1.0",
  "host_id": "REPLACE_WITH_PROBED_HOST_ID",
  "reviewed_at": "2026-09-04T00:00:00Z",
  "valid_until": "2027-09-04T00:00:00Z"
}
```

Non-storage commands use that manifest when present, or their own class envelope
when absent. Each class still validates its complete prescription. Legacy storage
resolution and its JSON/YAML support remain unchanged; the manifest does not
replace storage's validation. The existing `config lint` remains storage-specific.
Use each class's read-only commands to validate its configuration. Commit reviewed
changes before applying; a dirty or expired source is not mutation authority.

## Workspace enrollment

Use the updated installer first: it provisions the existing storage lock and
protects the runtime directory with mode 0700. A mutator never creates a missing
lock as a side effect. Stop old mutators before upgrading; never replace a lock
inode while any participating process may hold it.

Create an **empty, canonical, owned directory**, not writable by other users.
Choose the filesystem appropriate for that host. On macOS use the canonical path
rather than a symlink such as `/var` when prescribing a root. Add
`workspace/workspace.json` under the host configuration root; a complete example
is in [examples/agent-lifecycle/workspace.json](examples/agent-lifecycle/workspace.json).
Replace its host ID and root, set reviewed dates, and commit it.

The first successful acquisition enrolls the root by creating the durable ledger.
`workspace status` is read-only: before enrollment it reports `enrolled:false` only
when the root is safely empty. A missing ledger over occupied data is an unknown
ownership state, not an empty inventory. Restore or explicitly reconcile it; do
not delete state files to silence refusals. During initial enrollment, storage
cleanup sees the prescribed-but-missing ledger as unsafe until acquisition succeeds.

```sh
hostctl workspace status --config "$HOST_CONFIG"
hostctl workspace acquire --ref job-42 --owner execution-123 \
  --bytes 2147483648 --config "$HOST_CONFIG"
hostctl workspace renew --ref job-42 --owner execution-123 \
  --config "$HOST_CONFIG"
hostctl workspace release --ref job-42 --owner execution-123 \
  --config "$HOST_CONFIG"
```

Read the exact path from `result.workspace.path`; do not reconstruct it. Begin
work only after successful acquisition. Retry of an active acquisition with the
same reference, owner, root, and reservation is idempotent, but does not renew the
heartbeat. Renew explicitly before `expires_at`. IDs accept letters, digits,
periods, underscores and hyphens, not separators or dot segments.

An expired heartbeat **does not release ownership or capacity**. It makes stale
work visible without turning a crashed harness into permission to delete its data.
Recover the execution, prove that it and its descendants are finished, then release
with its recorded owner. There is deliberately no automatic lease stealing.

Release never deletes anything. It starts the recorded retention window and stops
counting the reservation as active. Storage cleanup remains a separate prescribed
operation with all existing gates. Released records are pruned only after retention
and actual path disappearance. Existing or active data never ages out of the
ledger. A changed directory inode blocks acquisition retry and renewal.

For automatic deletion, configure the existing storage class to cover the selected
root. Enrollment alone neither invents a cleanup class nor grants worktree cleanup
an exemption from its required claims authority. A generic owned workspace and a
Git linked worktree are not interchangeable abstractions.

## Cooperative cleanup exclusion

Workspace mutations and storage reclamation take the **same preprovisioned storage
lock inode**. Apply checks active and retained workspace ownership under that lock,
including ancestor/descendant overlaps. Missing state on an enrolled host and
malformed state fail closed. Keep the runtime ledger with the data it protects.

External active-claim authorities need the additional
[`hostctl-storage-lock-v1` protocol](claims-authority-contract.md#coordinated-admission-and-reclamation).
Planning can still read a legacy observation-only document, but destructive apply
will not use it to authorize reclamation. The existing process/cwd polling publisher
is observation-only; adding a coordination field to that poller's output is **not**
a migration. All actual task starts and releases must participate.

## Credential workflow

`secrets resolve` reports native selectors and assurance without retrieving the
value:

```sh
hostctl secrets inventory --config "$HOST_CONFIG"
hostctl secrets resolve --ref example-api --config "$HOST_CONFIG"
```

A successful response provides `semantic_reference`, `route`, presence, assurance,
creation policy and persistence limits. The route is either `read_file_bytes` with
a path or `exec_argv` with an argument vector for the native provider. Execute argv
directly, not through shell string interpolation. Deliver provider output directly
to the consuming program, outside model prompts, transcripts and ordinary logs.
The `resolve` response contains no credential value; the **subsequent native read
or command does**. It bypasses hostctl's audited read path, does not inherit its
bounded-read protections, and must re-check provider state when used. This is a
discovery contract, not a secure subprocess broker. Consumers must provide their
own bounded I/O and safe delivery.

A route is refused when the prescribed value is absent, assurance requirements are
unmet, or the adapter cannot execute. Hardware-sealed routes additionally require
probed hardware availability. Keychain availability still depends on the native
build and the actual graphical/security session. Do not assume a Mac's SSH session
can use a credential because its local desktop can.

Existing references remain attended by default. A reviewed **file or hardware-sealed**
reference can opt into:

```json
"create_policy": "unattended_if_absent"
```

The policy names an exact reference, not a wildcard namespace. An agent can then
supply the value through the existing inherited input channel:

```sh
# credential-producer is your program, never an echoed literal or logged value.
credential-producer | hostctl secrets set --ref example-api --config "$HOST_CONFIG"
```

No flag is needed for the preauthorized absent-only case. A competing writer that
creates the destination between the initial check and publication wins: atomic
no-clobber publication refuses rather than overwrites it. Replacement still
requires `--attended --overwrite`. Keychain references cannot opt into unattended
creation. Explicit attendance remains an assertion, not human authentication.

The complete file-backed example is
[examples/agent-lifecycle/secrets.json](examples/agent-lifecycle/secrets.json).
It deliberately contains no real credentials. Store directories must already be
owned and protected. Host-local persistence is not recovery after machine loss:
`machine_loss_recovery` is `not_managed`. Arrange native/provider backups separately
where required; this change does not establish a cross-host source of secrets.

## Maintenance evidence

Unscoped `storage auto` writes `storage-auto.json` under the existing runtime root,
recording start before observation/planning/mutation and completion before lock
release. It records outcomes, last success/progress, interruptions, known backlog,
observed reclaimed bytes and failure/no-progress streaks. A successful scoped run
cannot overwrite whole-host maintenance freshness.

`storage doctor` includes maintenance health; when a supervisor is prescribed,
missing, unfinished, stale or non-progressing maintenance becomes a critical
finding. A completed no-work run can be healthy. A bounded partial run that
applied actions and freed measured bytes remains healthy while
its backlog is known, but stays visibly partial. Progress is what the run's own
removals freed, not the volume's net change, which other writers move. A small
reclaim therefore still counts as progress while the host fills up: read the
`hours_to_critical` metric in the loop receipt, or `estimated_hours_to_critical`
in `storage status`, for runway. Three consecutive known-backlog
runs with no observed reclaim progress are not. Freshness is currently 26 hours
for the existing daily schedule; `supervisor.freshness.max_age_seconds` may override that
expectation without changing the derived unit schedule. The supervisor capability
and doctor projections keep native scheduling facts separate from the receipt's
`last_start`, `last_finish`, `exit_code`, `outcome`, and freshness evidence. Their
run status distinguishes `never_inspected`, `no_receipt`, `unfinished`, `failed`,
`stale`, `no_progress`, and `healthy`; inaccessible or corrupt receipts are
indeterminate with an explicit constraint. A fresh successful completion that
made no reclaim progress against known backlog is `no_progress`, not `failed`.
Native loaded or active state never asserts workload readiness. Early
configuration/eligibility refusals and lock contention before a run acquires
its lock cannot update this ledger; they remain visible in command or
supervisor output and eventually freshness expires. An unfinished record may mean
running or interrupted, not necessarily dead.

Upgrade initially shows unknown maintenance until a complete unscoped run is
recorded. After reviewing the existing auto prescription, run `storage auto`, inspect
its result and then `storage doctor`. Do not fabricate a successful state file.

## Bounds and platform validation

Git/config-source and supervisor calls now have deadlines and bounded output.
Directory-unit measurement streams with entry/depth limits and refuses on errors;
removal subprocesses receive the remaining operation budget. Timeouts, output
limits and partial mutation remain explicit failures, not success with truncation.
Kernel I/O may be uninterruptible; these are not universal hard wall-clock limits.
No rollback is promised after partially completed deletion.

Build native macOS releases with CGO enabled on macOS. The release target signs
and executes the actual artifact and requires `native_keychain:true`. On an Intel
Mac use `make release-darwin DARWIN_ARCH=amd64 VERSION=...`; on Apple Silicon use
`DARWIN_ARCH=arm64`. A reduced non-CGO build truthfully advertises unavailable
native secret operations. Linux releases remain CGO-free. Read the verification
report before deployment: compatibility tests are not live-fleet or native
Keychain/TPM acceptance evidence.
