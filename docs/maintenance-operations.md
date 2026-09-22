# Maintenance observation and release operations

Execution evidence has distinct authorities. Native supervisors establish unit
registration and process state. Storage admission receipts record eligible
invocation attempts after ready-config and claim gates. Execution receipts
establish outcomes; they do not prove that a process remains alive. Incumbent
plan/apply wrappers can have their own receipt format and must be explicitly
mapped rather than mistaken for storage-auto writers.

The maintenance monitor accepts configured activity or wrapper-v1 sources.
Wrapper-v1 reports outcome and freshness with weaker assurance: it cannot attest
the current config digest or backlog. Optional supervisor observation is a
separate health dimension. Historical receipt observations retain age after
transport failures and cannot certify current health or emit recovery.

When a tool call cannot outlive a cleanup operation, submit through the existing
native supervisor and observe a newer receipt. For already installed hostctl user
storage units, the frozen `supervisor plan --operation run` / `supervisor apply`
flow provides native submission. System-scope apply remains unavailable; no
fallback shell or daemon is created. Incumbent wrappers retain their owner's
native interface and admission policy. Never kill an active run just to submit
another, or call a native acceptance response successful cleanup.

Diagnostic triage and completed maintenance remain separate. A census reports
bounded visited entries, not reclaim eligibility. An external triage tool may
need a different diagnostic walk, but its observations, plans and prescription
commits cannot satisfy execution coverage or maintenance freshness.

## One-shot release transport

`scripts/deploy_release.py` accepts one explicit SSH host alias, a local release
artifact, its reviewed SHA-256, the exact source revision/version, and the
reviewed installer's SHA-256. Without `--apply` it only validates local inputs
and emits a plan. Apply creates a unique stage, verifies the transferred bytes,
checks native Darwin signing, runs candidate admission, validates candidate
provenance, and then invokes the existing installer once. It rechecks staging
hashes before installation and validates installed provenance afterward.

The operator remains the distribution authority. This helper creates no desired
state store, updater, timer, or scheduler changes. A transport timeout after an
installation request is uncertain, not permission to replay the mutation: inspect
installed version and the retained staged preflight/install evidence first.
Rollback selects a previously verified artifact through the same installer;
it never rewinds host configuration or removes the storage lock. Installation
success does not certify a fresh cleanup or native supervisor launch.

The full CI target runs script tests on native and headless Linux platforms as
well as Go checks. Hosted CI failures before job steps must be resolved at the
account/runner authority; local success is not a hosted-check result.
