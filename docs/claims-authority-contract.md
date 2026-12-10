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

On Darwin, `scripts/publish-process-cwd-claims.py` is a generic fallback
publisher for process working directories. It reports one claim per PID and
CWD beneath explicitly configured coverage roots. Its `lsof` probe is
fail-closed: command failure or malformed output leaves the previous document
untouched rather than authorising an empty claim set. A supervisor-native
publisher remains preferable because it can name an execution id and rewrite
synchronously at execution state transitions, including intervals without a
live local process.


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
open-handle and all other destructive gates still run. A process/cwd poller MUST
NOT publish coordination it cannot attest. No start/release publisher is implied.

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
