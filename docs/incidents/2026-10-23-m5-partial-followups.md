# Storage partial follow-ups: m5-mbp, 2026-10-23

Scope: branch `m5-partial-followups`, based on `480d6e8`. Read the scheduled
runs only; no operator `storage auto`, `storage judge`, or `storage apply` was
invoked. No live configuration, swarm worktrees or processes, or host services
were changed. Test fixtures use isolated temporary state. No GCP tier was used.

## Recovery strips

`~/Library/Logs/hostctl/storage-auto.log:52` is the run started at
12:20:37Z, planned at 12:31:52Z, completed at 12:50:54Z. Its worktrees class
records 405 `recovery_outside_batch` deferrals. Line 53 is the 12:51:46Z run,
planned at 13:09:31Z and completed at 13:30:19Z; it records 404 such deferrals,
with no recovery action in the applied plan. This run also skipped 530 actions
because the live prescription changed before their recheck; that legitimate
fail-closed refusal is separate from the recovery planning defect. Neither current journal segment
nor `storage.journal.previous` contains a `recovery_artifact:` outcome at the
initial inspection. The installed `hostctl version` at 13:37:41Z reports clean
revision `480d6e843b229039ec03b53a5788670208695bfc`, artifact SHA256
`19df6cbf7d36bed701f7f531448072b0127549a23ad60ac254eb9376ec0ebff7`.
That executable inode's mtime/birth is 11:56:51Z, before both runs. The envelopes
do not themselves attest the revision of the loaded process.

Cause: `PromoteBoundedBatch` unconditionally removed all recovery actions from
any truncated projection, including truncation caused by another class. A
persistent cache backlog therefore starved already admitted strips. Promotion
now retains complete recovery directory units, accounting separately for
`selected_recovery_targets` and `selected_recovery_bytes` per class. Evaluated
candidate completeness/backlog remains distinct. Apply checks the new counters
against actual actions; the existing authorization, per-class budgets, claims,
ignored/untracked proof, and open-handle gates remain mandatory. A batch may
make recovery-only progress while evaluated candidates remain deferred.

This deliberately changes the old test requiring recovery deferral: SPEC
section 11.6 already requires these authorized targets to be actionable. The
new contract spells out their accounting and tests rejection of forged counts
and bytes. Ordinary plan digests remain unchanged when the fields are absent.
A second reporting defect discarded the successful recovery gate reason in
favor of generic inode-check prose. Applied recovery outcomes now preserve
registered `recovery_artifact:` / `recovery_authorized:` details in the journal.
An isolated application test plans a real temporary retained recovery, removes
only its ignored regenerable strip, verifies the retained tracked content, and
checks the applied journal outcome. Live application of this uninstalled branch
has not been verified. A further auto envelope at line 54 (start 14:30:20Z)
stopped with `config_changed_during_probe` before producing a plan or actions.
Both journal segments still had zero `recovery_artifact:` outcomes when that
envelope was inspected at 14:57Z.

## Judgment skips

Line 52's 35 `unspecified` skips are **32 judgment skips plus 3 network skips**:
27 missing exact paths and 5 expired verdicts. The previous action journal
records the missing-path outcomes at lines 1, 5-24, 37-39, 44-45, 52
(12:33:18Z-12:35:15Z), and expiry at lines 2-4, 77, 112
(12:33:20Z-12:38:48Z).

The later authority document, generated at 13:16:36.424455Z, contains 24 of
those 27 missing paths as model verdicts with their **original**, still-valid
judgment timestamps (07:19:07Z, 08:05:31Z, or 11:58:46Z). Three paths now have
fresh host uncertainty instead. Thus the logs do not establish that all 27
were the same subtype; the source and blocked-model regression reproduce the
publication defect: the host checkpoint removed every carried model verdict
while waiting for new model answers, restoring them only in final publication.
These are exact paths already judged, not evidence of a candidate identity
normalization mismatch. Checkpoints now preserve verified model carries under
their original accepted publisher attestation and timestamps. Pending model
work is still withheld, host rows are not mislabeled model judgments, and
observed provider/model substitution still drops model carries.

Expiry is real and remains a refusal. A 12:51:46Z-run action additionally passed
initial admission but expired by its final post-salvage gates (line 53). The
judge previously reused unchanged local snapshots until the verdict's hard
expiry. It now schedules reclaim verdicts for fresh remote evidence and, when
needed, a new model decision before they can expire within the judge-run plus
plan-lifetime window. Carrying alone still cannot renew a timestamp; remote
failure yields uncertainty rather than fresh reclaim. Intentional remote refresh
alone does not erase a still-valid carry when the newly collected local digest
matches it; fresh host/model rows take precedence when published. Changed,
unavailable, or mismatched local state never inherits that carry.

The histogram parser expected `code: detail`, while the judgment gate emitted
`needs_judgment:code:detail`. The reader now distinguishes registered
`judgment_candidate_missing` and `judgment_verdict_expired`; other judgment
refusals use registered `needs_judgment`. Parsing handles compact historical
reasons and final-worktree wrappers, using a closed mapping so diagnostic prose
cannot turn a judgment refusal into a harmless safety-probe skip. Registry
conformance checks the action-reason enumerator in both directions, alongside
the existing error/finding/refusal checks.

### Throughput evidence (storage-judge.log)

| Line / start UTC | Candidates | Published | Host decided | Model submitted / cap | Model deferred | Unevaluated | Transient remaining |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1494 / 10:30:31 | 405 | 312 | 312 | 0 / 80 | 0 | 110 | 313 |
| 1495 / 11:10:26 | 405 | 313 | 313 | 0 / 80 | 0 | 112 | 314 |
| 1497 / 12:19:59 | 444 | 346 | 343 | 3 / 80 | 0 | 132 | 344 |
| 1498 / 12:51:46 | 446 | 362 | 360 | 2 / 80 | 0 | 113 | 350 |

A later envelope at line 1499 (start 13:39:09Z) ended
`judgment_publisher_unavailable`, not rate-limited. Its error details report 322
published host verdicts, 125 carried verdicts, and 9 model candidates submitted
against the same cap of 80. Its result has no class/backlog counters; those
values are unknown, not zero. This reinforces that model count is not the
limiting resource in the observed runs.

The last successful result above covers 565 matches, with 95 deferred as too young, 84 unchanged
carries, and 398 incomplete scheduling size measurements. These runs are not
bottlenecked on model verdict count. Do not increase `max_items` for this
incident. The live 6-hour maximum verdict age and 45-minute judge run timeout
were read without editing the prescription. Discovery deadlines are owned by
the separate configuration follow-up and were not changed here.

## Network recheck

Line 52 has three `git ls-remote` deadline skips; line 53 still has three,
for `lr46-rehome`, `lr01-m1-review`, and
`gcp-client-py-1789-langsmith-utils-langs`. At 13:37Z, DNS for github.com
resolved in 0.023s and the hostctl origin advertisement completed in 3.915s.
Read-only advertisements against the three affected candidates subsequently
succeeded in 34.39s, 8.57s, and 15.21s (571-572 advertised rows). No remote URL
or credential was printed. Host load during the investigation was 91.09.

`internal/vcs/synced.go` bounds each authority read to 30s, and
`delivered_remove.go` advertises HEAD and branch tips before admitting removal.
A healthy DNS lookup does not guarantee SSH/ref advertisement finishes within
that limit: the first successful probe above exceeded it. Continued occasional
skips are therefore consistent with the measured authority latency, not proof
of an identity bug. Keep the fail-closed deadline; no transport/config changes
were made. A later action-producing scheduled run is needed to establish that skips have
cleared: line 54 stopped at `config_changed_during_probe`, so its lack of network
skips is not evidence of successful network gates.

## Test timeout and Linux availability

`TEST_TIMEOUT ?= 30m` is printed and passed to every package in `make test`,
`test-race`, and the Linux container Go test step. No package is skipped. The
initial Go run measured `internal/app` at 697.827s, which would exceed the old
600s default; the first ci-darwin pass measured 609.240s. Both completed rather
than hitting the package deadline. The initial run failed only an expiry-code
assertion compiled before its expectation was updated; the refusal assertion
remains strict and now expects the specific registered code.

`docker info` failed: unix `/var/run/docker.sock` does not exist. `podman` is
absent. No runtime was installed or started. The four reported Linux failures
were not reproduced, diagnosed, or claimed fixed. Linux runtime acceptance
remains unverified; Darwin CI includes a Linux cross-build only.

## Validation and handoff

Final validation logs are under
`/Volumes/Ephemeral/scratch/hostctl-m5-partial-followups-validation/`.

- `make hooks`: passed; installed the repository's prescribed hooks path.
- Initial `make test TEST_TIMEOUT=30m`: completed `internal/app` in 697.827s;
  failed only the then-stale expected expiry code. That expectation was fixed
  without permitting expired admission.
- Focused planner, apply, judgment, and conformance packages: passed (29.298s,
  0.905s, 64.249s, 109.473s respectively).
- `go test -timeout=30m ./internal/app -run
  TestRecoveryStripAppliedOutcomePreservesItsGateReason`: passed in 5.593s;
  `recovery-journal.log` records the result.
- A complete fast `.githooks/pre-push` pass, supplied a synthetic non-delete ref update on
  stdin (no Git push): **passed**, exit 0, 979s total. `internal/app` took
  920.056s, judgment 73.164s; 80 script tests passed in 1.874s. All five gates
  passed, including the tracked-text secret scan. See `pre-push-final.log`.
- Earlier overlapping CI/fast runs were deliberately interrupted after later
  edits superseded them. Only process trees proven to belong to these exact
  local commands and logs were stopped. They are not accepted validation
  results, and no swarm process was stopped or throttled.
- `go test -timeout=30m ./internal/app -run` for the final carry/expiry/real
  recovery-journal regressions: passed together in 6.045s; see
  `final-regressions.log`.
- `make ci-darwin`: **passed**, exit 0. Native Darwin and Linux cross-builds,
  formatting, vet, every standard Go package (`internal/app` 1065.549s,
  judgment 43.902s), all 80 script tests (2.632s), race checks (`internal/app`
  1185.353s; judgment 108.822s), every committed comparison bundle, and the secret
  scan passed. See `ci-darwin-accepted.log`.
  The race pass and the final fast hook cover the final carry-preservation
  adjustment; no Go source changed after those builds.
- Final fast-hook repeat after the carry-preservation adjustment: **passed**,
  exit 0, 1265s total, all five gates, with `internal/app` at 1219.570s. See
  `pre-push-accepted.log`. The finite 30-minute deadline covered this measured
  run too; no package was excluded.
- `git diff --check`: passed.

A later read-only launchd inspection verified that both storage units point to
`~/.local/bin/hostctl`, with intervals of 3600s (auto) and 1200s (judge); both
were idle then. Auto's last exit was 3. No newer completed envelope had appeared
at that inspection. Host load reached 264.82 during validation, higher than the
original 140-load report. No push, PR, merge, installation, or deployment was
performed.

ANX recording is currently blocked: `anx --as codex orient` resolved the personal
workspace once, but both card-context attempts and `work list` failed before a
write. `anx --as codex doctor` reports `core_health: HTTP 401`. No credential or
host enrollment change was attempted; this committed report preserves the
outcome for the parent to record after authentication is repaired.
