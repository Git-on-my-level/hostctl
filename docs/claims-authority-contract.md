# What a claims authority must publish

Status: the consumer side is normative in `SPEC.md` §11.3 and implemented in
`internal/claims`. This document is the other half — everything an authority
needs to know to answer `active_claim_absent`, written so it can be handed to
whoever maintains that authority without their reading any hostctl source.

`hostctl` ships the schema and the reader, and that is the entire integration
surface. It MUST NOT name, discover, or invoke a tool. The dependency runs one
way: an authority opts in to a file schema hostctl publishes, and a host with
no such authority carries on with the gate permanently indeterminate — which
correctly blocks `auto` for any class declaring it.

## The document

`claims-v1`, a single JSON file at a path the prescription names.

```json
{
  "protocol": "claims-v1",
  "authority_id": "agentctl",
  "generated_at": "2026-08-27T02:14:31Z",
  "ttl_seconds": 120,
  "coverage_roots": ["/Volumes/scratch/tmp/worktrees"],
  "claims": [
    {
      "path": "/Volumes/scratch/tmp/worktrees/project/feature-branch",
      "holder": "exec-area-cargo-tornado-symptom-comfort-parrot",
      "state": "running"
    }
  ]
}
```

Every field is required, including the two lists when they are empty. An
omitted list cannot be told from an empty one, and "I speak for nothing" is a
statement an authority has to make rather than one hostctl may infer.

| Field | Rule |
| --- | --- |
| `protocol` | exactly `claims-v1` |
| `authority_id` | must equal the `active_claim.authority_id` the prescription names. A document from any other authority is refused, so that a stray writer at that path cannot authorise destruction |
| `generated_at` | UTC RFC 3339. More than 300 s ahead of the reading host's clock is refused: freshness measured against a clock that disagrees is not evidence |
| `ttl_seconds` | integer in `[1, 3600]`. See below |
| `coverage_roots` | absolute paths, the locations this authority speaks for |
| `claims` | `{path, holder, state}`; `path` absolute, `holder` non-empty |

**Migration warning:** the example above is a valid observation document, but
it no longer authorizes destructive apply. A coordinated authority must additionally
follow the protocol below. Existing process/cwd polling publishers remain
observation-only and must not claim coordinated admission.

## The two rules that are easy to get wrong

**Write it synchronously when work starts and stops.** The TTL tick is a
backstop, not the mechanism. If the document is only refreshed on a timer, the
race window between an agent starting work in a directory and hostctl reading
the document is one polling interval. Rewriting as part of start/stop reduces but does not eliminate that window.
Start/release and reclamation must share the exclusion protocol below. Write to a
temporary file in the same directory and `rename(2)` over the target while holding
the lock, so a reader never sees a partial document.

If the authority's own observation fails, do **not** publish a fresh document
with an empty `claims` list. Leave the prior document untouched and fail the
publisher. Its TTL will expire and hostctl will retain candidates as
indeterminate. A fresh empty document means "I looked and nobody holds this";
it must never mean "I could not look."

**Keep `ttl_seconds` short — a few minutes at most.** It is capped at 3600 and
a document declaring more is refused as malformed. The TTL is what lets a
reader tell a live authority from a dead one; a document declaring a day of
validity has converted the backstop into the mechanism, and an authority that
died an hour ago becomes indistinguishable from one answering right now.
Pair the short TTL with a refresh tick comfortably shorter than it.

## What the verdicts do

Per candidate path, fail-closed:

- **passed** — document fresh, candidate inside a `coverage_roots` entry, no
  claim overlapping it. The gate does not block. This never *makes* a candidate
  eligible; it only fails to block one.
- **claimed** — a claimed path is at, above, or below the candidate. Blocked,
  with the holder reported. This is a *definite* answer.
- **indeterminate** — the document is missing, unreadable, malformed,
  mis-attributed, stale, or does not cover the candidate's location. Blocked.

The document is read once per class for planning. Mutating apply re-reads it
immediately before each new candidate's candidate-atomic safety verdict. That
closes both the ordinary gap where an execution starts after a plan was frozen
and the within-apply gap where ownership starts after an earlier candidate was
checked. One candidate's contiguous action expansion still uses one verdict.

Indeterminate is loud, not quiet. If the authority is not answering at all, the
class fails `hostctl storage doctor` under `active_claim_document_absent`,
`_unreadable`, `_malformed`, `_stale`, or `active_claim_authority_mismatch`. If
it answers but every candidate that reached the gate came back indeterminate —
the coverage-gap shape, where the authority is describing a different part of
the filesystem — the class fails under `gate_indeterminate_saturation`. Both
exist so that "the class reclaims nothing, forever, and nobody is told" is not
a reachable state.

`hostctl explain --code <code>` prints the remediation for any of them.

## What agentctl specifically would have to add

As of `v0.3.9` agentctl already has the fact this needs and does not expose it.

- `model.Execution` carries `CWD *string` and the journal persists it
  (`schemas/execution.schema.json` has `"cwd": {"type": ["string", "null"]}`),
  so agentctl already knows where each execution works.
- `agentctl status` and `agentctl recent` deliberately redact it
  (`cmd/agentctl/main.go` nils `redacted.CWD` before rendering), so no existing
  read surface can be scraped for it. That redaction should stay; a claims
  document is a different, narrower disclosure with its own consent.

What is missing is a publisher. Concretely:

1. A config member naming the document path and the coverage roots it speaks
   for. The roots must be declared, not derived from whatever executions
   happen to exist, or an authority with no live work would silently claim to
   speak for nothing and every candidate would go indeterminate.
2. A writer that emits the document atomically, containing one claim per
   non-terminal execution whose `cwd` lies under a coverage root: `path` the
   `cwd`, `holder` the execution id, `state` the execution state. Non-terminal
   is the existing state vocabulary — `starting`, `running`, anything not
   `completed`/`failed`/`cancelled`.
3. Calls to that writer on every execution state transition into and out of
   non-terminal, plus a refresh tick shorter than `ttl_seconds`.

An execution with no `cwd`, or a `cwd` outside every coverage root, contributes
no claim; it is not an error. An execution whose `cwd` is a *parent* of a
worktree still blocks that worktree, because a claim at or above a candidate
blocks it.

## Trying it before the publisher exists

The reader does not care who wrote the document. To exercise the gate on a
host, hand-write one and point a class's `active_claim` at it:

```
hostctl storage inventory --matched-set --class worktrees
```

The class's `active_claim` block in the result reports whether the authority
answered, its freshness, its coverage roots, and the per-outcome counts, which
is enough to tell a coverage mistake from a staleness mistake without guessing.

On Darwin, `scripts/publish-process-cwd-claims.py` is an older standalone
fallback publisher for process working directories. It needs its own
scheduler. New hosts should use the built-in publisher below instead.

## The built-in process publisher

`hostctl` ships one authority of its own, a process observer, so that a host with no
orchestrator can still answer `active_claim_absent`. It is an ordinary
authority from the reader's point of view: same document, same verdicts, same
doctor codes. Enable it in the storage prescription:

```json
"claims_publisher": {
  "document": "/absolute/state/dir/hostctl-claims.json",
  "coverage_roots": ["/absolute/worktree/root"],
  "refresh_minutes": 1,
  "ttl_seconds": 180,
  "linger_seconds": 600
}
```

and point each class at it:

```json
"active_claim": {"authority_id": "hostctl-processes", "document": "/absolute/state/dir/hostctl-claims.json"}
```

The document's directory must be an owner-only 0700 directory. `hostctl
supervisor plan --operation install` (then `enable`) adds the derived
`storage-claims` unit, which runs `hostctl storage publish-claims` every
`refresh_minutes`. `config lint` refuses a class that reads this document
under another authority id, names `hostctl-processes` at another document, or
has roots outside the coverage roots.

What one run does:

1. Takes its own publisher lock (not the storage lock) and reads its linger
   memory, `<document>.observed`.
2. Records `generated_at`, then reads every process it may inspect: its
   working directory, its root when not `/`, and the explicit build paths the
   apply-time process check recognises (`go -C`, `make -C`,
   `cargo --target-dir`, `CARGO_TARGET_DIR`, …). Linux reads `/proc`; Darwin
   uses `sysctl` and `proc_pidinfo`, so it does not run `lsof`.
3. Publishes one claim per observed path at or below a coverage root, as
   `pid-<pid>` / `running`, in both the resolved and the configured spelling
   of any coverage root or reading class's root that is (or sits below) a
   symlink. A root that does not exist yet is resolved through its nearest
   existing directory; a root that cannot be resolved, including one reached
   through a link with no destination, fails publication. A path stays claimed
   as `recently_observed` for `linger_seconds` after its last process was seen.
4. Writes the sidecar and the document atomically (owner-only, fsynced, renamed
   into place).

It fails closed. A failed or partial process listing, an unreadable process
owned by the caller, an unresolvable build path, a redacted Cargo environment,
corrupt linger memory, lock contention or a refused write each exit non-zero.
They leave the previous document untouched, so its TTL expires and every
candidate becomes indeterminate. It never publishes "I could not look" as
an empty claim set.

It does **not** write `coordination` and does not take the storage lock. A
process observer sees work only after it starts, so it cannot attest the
start/release protocol below. Holding the storage lock would also queue it
behind `storage auto` until its own document expired. Its assurance is the
observation-only one: apply re-reads the document under the held storage lock
before each candidate, and the open-handle and process checks run again at
deletion.

What it cannot see:

- **A paused session with no local process.** An agent between turns whose
  shell has exited, a suspended VM, or a session waiting on a person is
  invisible once `linger_seconds` has passed.
- **Work from another machine** over a network mount. There is no local
  process to observe.
- **Other users' processes** when the publisher is not privileged, processes
  hidden by `hidepid`, and processes in another PID namespace. These are
  counted in `observation.not_visible` and raise the warning
  `claims_processes_not_visible`; on Linux this includes the caller's own
  processes that the kernel denies it: non-dumpable ones, and ones holding a
  capability the caller lacks, such as `systemd --user`.
- **Open files without a working directory** in the tree. The apply-time
  open-handle check covers those, but only at the moment of deletion and only
  for processes the caller is permitted to read.
- **The start-versus-reclaim race.** Work that starts after the last refresh is
  not in the document. Only apply's own process check can see it, and only at
  deletion.

An orchestrator that publishes synchronously at start and stop, and attests
coordination, remains the stronger authority. Where one exists, point classes at
it instead.


## Coordinated admission and reclamation

Automatic destructive admission is candidate-specific. Hostctl re-reads a fresh,
covering authority under the held storage lock before each candidate. An
unclaimed candidate passes the claim gate without a coordination attestation;
an overlapping claim retains that candidate only. Missing, stale, malformed,
uncovered or otherwise indeterminate answers fail closed. Heartbeat expiry never
releases ownership. Workspace enrollment and explicit-release protection remain
separate conjunctive gates.

Observation-only providers cannot close the start-versus-reclaim race. Automatic
reclaim accepts this weaker assurance for otherwise eligible unclaimed candidates;
open-handle and all other destructive gates still run. A process/cwd poller,
including hostctl's built-in publisher, MUST NOT publish coordination it cannot
attest. No start/release publisher is implied.

Cooperative publishers can additionally attest admission coordination with:

```json
"coordination": {
  "protocol": "hostctl-storage-lock-v1",
  "lock_path": "ABSOLUTE_PATH_REPORTED_BY_HOSTCTL_CONTEXT",
  "lock_device": 123,
  "lock_inode": 456
}
```

The numeric values above are illustrative, not deployable constants. Derive them
from the **held storage lock descriptor**, using the same device/inode identity as
hostctl. All participants must use the same user, HOME/XDG state selection, and
canonical preprovisioned lock path. Never recreate or rename the inode at runtime.
A missing lock is an installation failure. Hold a nonblocking exclusive `flock` on
that inode; contention means retry, not permission to continue.

For every start: acquire the lock, load the complete current authoritative execution
state, retain every active claim, add the new claim, atomically publish the complete
document, then allow the execution to use the path. The claim must be durable
before first use. Do not publish a stale whole-document snapshot computed before
taking the lock. Release the lock promptly; do not hold it for the task's lifetime.
For every release: first stop use by the execution and descendants, then acquire the
same lock, update authoritative state, and publish the complete remaining set.
Heartbeats also take the lock and retain active claims. An expired heartbeat is
not evidence that its execution stopped.

Hostctl holds that lock across apply-time checks and deletion. Cooperative
publishers using the same inode close the start-versus-reclaim race for their
participating executions. The coordination field is a trusted-writer protocol
assertion, not authentication and not a prerequisite for reclaiming an unclaimed
candidate. `VerifyCoordination` remains available to verify that stronger writer
contract; the storage apply path uses candidate-specific claim answers.

`internal/claims.PublishCoordinated` is the hostctl-side writer primitive and its
tests demonstrate the protocol. It is an internal package, not a separately
supported importable SDK. An external harness implements the same protocol in its
own runtime. In particular, the existing process/cwd poller cannot satisfy it: it
observes work after start and cannot prevent a new process from beginning during
cleanup. Do not add the attestation to that poller without changing the execution
admission path itself.

The claims file must be an owned regular mode-0600 file; the provided publisher
uses an owned mode-0700 parent and atomic/fsynced publication. Readers reject
symlinks, special files, duplicate/unknown JSON fields, and documents over 4 MiB.
The publisher helper validates basic publication fields; the reader remains the
final authority for TTL, timestamp, coverage and candidate-specific validity.

Observation-only providers may authorize an unclaimed candidate through a fresh,
covering answer. They must continue to retain every active claim. An expired
heartbeat or publisher failure is never interpreted as an empty claim set.
