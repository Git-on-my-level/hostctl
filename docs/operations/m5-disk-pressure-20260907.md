# M5 disk-pressure recovery, 2026-09-07

## Observed incident

At 20:45 UTC, `diskutil apfs list` reported 308,158,464 bytes free in
container disk3 (1,995,165,736,960 bytes total). Ephemeral consumed
1,520,610,066,432 bytes; Data consumed 450,591,834,112 bytes. Neither
Ephemeral nor Data had APFS snapshots. These are observations, not prescriptions.

An allocated-by-path `du` walk reported 2,275,969,460 KiB across the worktree
forest, including 1,840,231,184 KiB under its `omi` group. APFS clone sharing
means these totals exceed physical allocation and are not reclaim promises.

The loaded `dev.hostctl.storage-auto` job used a manually installed wrapper,
ran only at 04:15, and lacked hostctl's derivation marker. The last completed
wrapper snapshot initially dated September 3. A concurrent SSH-triggered run
started at 20:45:06, ended without an envelope, and left unfinished maintenance
evidence. Later a separate operator ran the named-apps auto class, holding the
storage lock. This task does not own those processes.

## Confirmed blockers

- Staged and linked discovery ignored root exclusion fields. The newly
  prescribed `meeting-shots` exclusion therefore failed to prevent an oversized
  SQLite fixture subtree from making artifact evaluation indeterminate.
- Artifact evaluation discovered 1,671 paths but exhausted its 120-second
  class deadline before evaluating the complete population. Planning refused
  despite finding eligible artifacts. Partial evaluations remain unsafe.
- The daily cadence and 50,000-action budget let expanded candidates consume
  repeated per-entry rechecks rather than compact directory actions.
- Pressure-sensitive age selection was implemented in the installed binary but
  not configured for this host. The OS-temp root also retained the symlinked
  `/var` spelling, which earlier apply journals correctly refused.
- Xcode DerivedData was review-only. A review sheet identified 159 candidates
  older than 72 hours totaling 53,193,930,763 apparent bytes; owner approval is
  pending, and apply must recheck exact targets and open handles.

## Prepared repair

The code change applies root exclusions before every worktree discovery phase;
adds an optional 1–900 second class evaluation budget (default unchanged at 120);
and adds an optional native interval alongside the existing daily calendar.
Parent deadlines, individual probes, traversal limits and apply gates remain.

The isolated config branch prepares hourly ticks, two-hour freshness, a
600-second evaluation budget for both worktree classes, a 500-action budget,
critical-pressure ages for regenerable output, and the canonical private-var
OS-temp root. No model or VM exclusions are removed.

The exact oversized `.build` tree was given a `DISK_SPACE_KEEP` marker as a
reversible protective measure. No source repository was deleted by this task.

## Verification and activation record

Focused config, evaluation and supervisor tests pass. The first full Darwin
suite passed; subsequent runs with new options encountered another operator's
live storage lock. An isolated-home `make ci` run is the final validation route.
Linux execution requires an available Docker daemon; the default socket was
absent. Do not call this Linux runtime validation or deployed recovery until
those outcomes and the live activation/reclaim results have been recorded.

### Activation update, 21:20 UTC

- Native Darwin release `v0.5.3-pressure.885be99` was built with CGO, signed,
  verified with the native-release checker and installed atomically. Its SHA-256
  is `5279048ecb3e206280efc52cee6772d310996fd89082806b01cebf6c1fb878b1`.
  The prior installed binary remains available.
- A recorded exact-unit cutover retained the manually edited
  `gui/501/dev.hostctl.storage-auto` plist and wrapper, unloaded the inactive
  incumbent, and used hostctl plans to install and enable the derived unit.
  `launchctl print` reports a 3600-second interval. Hostctl reports installed,
  loaded, reboot-persistent, with no drift. Rollback records are under
  `~/.local/state/hostctl/recovery/20260907-pressure`.
- Config commit `16041e604191292a5886dd03a3d8b7055ddb542e` is applied and in sync.
  The monolithic artifact evaluation found 634 eligible candidates but still
  timed out. The class is now partitioned into build output, JavaScript
  dependencies, and Python environments. Each excludes the other artifact
  names before traversal, with their original artifact safety gates retained. Adding the polling claims
  publisher as an apply gate was tested and rejected: it does not attest
  lock-coordinated admission. That addition was reverted in config `bf1e0ef`;
  nine live or pinned worktrees were explicitly excluded, and whole-worktree
  deletion was changed to review-only because its claims cannot prove coordination.
- All Darwin CI gates passed with an isolated test home. Local `make ci` cannot
  execute Linux without Docker, but the native Ubuntu and macOS GitHub jobs
  both passed for source commit `885be99305fedf30df60cd55a6bd7eb3bbdbb85d` in
  PR #28 (run 34162245298). This is source/test evidence, not reclaim evidence.
- A scoped build-output auto run is in progress. The Xcode review remains
  unapproved. No successful whole-host maintenance claim is made yet.

### Follow-up: bounded Git output

The first successful build-output batch recovered 2,438,094,848 observed APFS
bytes (7 applied, 30 skipped). Twenty-six large build candidates failed with
`git_probe_failed` exit -1. A read-only reproduction on one candidate produced
6,899,437 filename bytes, exceeding the 4 MiB authority output bound.

Commit `6e38326` uses Git's `--directory` listing only for exact generated-tree
candidates. Existing bounded recursive credential-name inspection still covers
every entry; broader parents retain their leaf listing and allowlist semantics.
A real-Git regression creates a listing over 4 MiB, verifies the compact probe,
and verifies that a deeply nested `.env` still refuses the candidate. Output
limit errors also now say that inspection was incomplete instead of exit -1.

The native signed release `v0.5.3-pressure.6e38326` was installed at 21:46 UTC;
SHA-256 `f9d32a51d3a8efb3e98232222c3e50f43946d947e582321bd21a8a183b1f5b48`.
The previous release and cutover records are retained for rollback. Live reclaim
verification is ongoing; scheduler installation alone is not completion.

### Follow-up: batch starvation by credential-name refusals

The compact-Git batch completed with all 30 actions safely refused: 26 Swift
build trees contained a vendored `posthog-ios/.npmrc`, and four iOS build trees
contained a vendored signing-certificate filename. No credential gate was relaxed.
Because these large candidates filled the 200 GiB batch budget repeatedly, they
prevented other automatic classes from reaching apply.

Using the earlier matched-path inventory as a discovery hint, live exact-path
checks identified 114 existing build trees with those marker files. They received
an exclusive-created `HOSTCTL_CREDENTIAL_REVIEW_REQUIRED` marker; the full created
path list and evidence are retained in the recovery directory. Config commit
`2a6886903a1af2e5f555b32995e8b5a90573a350` excludes that marker before discovery,
keeping these trees out of automatic budgets until reviewed. This narrows scope.
Two early launchd evaluations were stopped before apply while this config was
being finalized; their unfinished state was not represented as successful work.
The final whole-host launchd verification started at approximately 21:59 UTC.

For code commit `6e38326`, all local Darwin CI gates passed; local `make ci` stopped
only at the unavailable Docker daemon. Both native macOS and Ubuntu GitHub CI
jobs passed (run 34164266592). The exact native installed binary is recorded above.

During native verification, a roughly 42-second `taskpolicy -B` diagnostic
did not materially improve progress (about two additional CPU seconds);
background policy was restored with `taskpolicy -b`. No persistent scheduling
priority change was made, and throttling is not claimed as a confirmed cause.

### Native outcome and final planning repairs

The native run completed at 22:45:10 UTC after 46 minutes: 117 applied actions,
no failed or skipped actions, and a measured 14,866,051,072-byte increase in APFS
free space during apply (8,536,652,912 apparent bytes removed). Concurrent host
activity means these are observations, not an attribution of every freed extent.
Free space ended at 26,712,363,008 bytes. The result was partial: UV exceeded a
100,000-entry candidate measurement, named apps hit the evaluation deadline,
and the JavaScript/Python classes exhausted their complete evaluations.

Further source inspection found that automatic cleanup evaluated the selected
classes twice, and artifact cleanliness probes enumerated untracked source files
whose result they intentionally did not use. Commits `b457710` and `e62a32d`
remove those duplicate costs. Full-worktree untracked checks, tracked changes,
paused-operation checks, and immediate apply rechecks remain intact. A separate
tracked-state type cannot claim untracked absence. Regression tests cover both
safety distinctions and supplied-report completeness.

A Python retry then completed evaluation but hit the separate two-minute plan
projection deadline while measuring directory units. Commit `c4980be` admits
`automatic.planning_timeout_seconds` in 1–900 seconds, retaining the 120-second
default, parent cancellation, traversal bounds, byte budgets and no partial
artifact on failure. Config `917c7cf` uses 900 seconds, scopes UV archive entries
individually, and gives named-app evaluation 600 seconds. Config validation passed.
The UV root and archive root had no existing `DISK_SPACE_KEEP` marker at cutover.

Native signed release `v0.5.3-pressure.c4980be` is installed with SHA-256
`da8e8e9a347436bdcae3b195104571b28b5b3f8f5148c457635d6b846c2da162`.
Local Darwin gates and both native macOS/Ubuntu CI jobs passed (run 34168247728).
A final scoped Python cleanup is in progress; scoped work does not overwrite the
whole-host partial maintenance result. Live claims were rechecked at 22:55 UTC;
all five observed active worktrees remained excluded.

### Final scoped outcome, 23:19 UTC

The installed `c4980be` binary completed the Python class with `ok=true`:
146 of 146 complete directory units applied, no skips, failures, uncertainties,
or truncation. The run removed 122,260,561,102 apparent bytes and observed an
APFS free-space increase of 20,009,795,584 bytes during apply, ending at
47,777,898,496 bytes. Shared extents and concurrent host activity make apparent
bytes a poor prediction of net headroom. Follow-up samples varied from about
41.3 to 47.8 GB; the configured warning target is 300 GiB and critical threshold
is 40 GiB. This is material recovery, not a claim of sustained healthy headroom.

The exact installed binary's Python-class doctor reports healthy: 13 remaining
candidates, none eligible, retained by their gates. The overall doctor still
reports storage prescription drift from global headroom. The supervisor is
installed, loaded, reboot-persistent and without artifact drift; its last completed
whole-host receipt correctly remains the earlier partial run. The scoped success
did not overwrite whole-host status. Latest whole-host completion with the final
binary is not claimed.

The Xcode class remains review-only. The pending 159-candidate review (53.2 GB
apparent, older than 72 hours) and exact recovery receipts are retained in the
recovery directory. Approval and a fresh exact-target recheck remain required.
The UV archive and QA-app prescription changes passed validation, but their
final live apply outcomes and the large JavaScript class are not yet verified.

### 2026-09-08 bounded-pressure canary

The M5 canary adopted the published native Darwin/arm64 `v0.5.11` artifact
(SHA-256 `334f8277f214c0e28b62c2f42a4aa8c29608a73c29ce14c1dbf0a947877cbf37`).
`hostctl context` and `storage status` report the ready M5 prescription at
config commit `35d3f1676bbabd51c6d68d80fd13567a386d9c2b`; the loaded
`dev.hostctl.storage-auto` LaunchAgent points at the installed symlink, runs
hourly, and retains its 04:15 calendar trigger.

The bounded evaluator and candidate-local artifact repairs were exercised from
the pressure branch (`8798a99`, `cbf8758`, `84d85ca`) and are included in the
published release. A dependency batch applied 71 directories and held four
real `.env` candidates. A subsequent cache batch applied 500 stale UV archive
entries. The dependency batch measured 208.9 GB but the APFS container gained
2.39 GB, confirming that worktree and package trees share APFS extents; the
cache batch measured 52.4 MB and observed 47.6 MB. No whole worktree, model,
Tart, or review-class path was removed.

At the final checkpoint the shared disk3 APFS container had about 666 GB free,
below the 1 TB objective. The remaining gap is physical storage in excluded
model/Tart/package caches and Data-volume consumers; whole-worktree review is
unplannable while Git state is dirty, detached, unregistered, or indeterminate.
Those paths require an owner-approved, exact-target cleanup and are not made
automatic by this canary.

### 2026-09-08 bounded follow-through

The published Darwin/arm64 `v0.5.11` artifact was independently exercised again
through the exact configured command. The whole-host tick applied 672 actions,
observed a 10,427,838,464-byte container-free-space increase, and ended with
679,231,029,248 bytes free. It returned exit 3 because the bounded apply budget
left work for the next tick; there were no failed or uncertain actions. A
single slow directory removal was recorded as an apply-time skip, and 320
additional actions were deferred by the same deadline.

A subsequent scoped `worktree-node-dependencies` auto run applied 175
directories and observed another 13,579,669,504 bytes free, ending at
686,244,245,504 bytes. One directory removal exceeded its remaining apply
deadline; 156 candidates remained deferred and seven credential-marked
candidates stayed withheld. Scoped success did not overwrite the whole-host
maintenance receipt, which remains a fresh partial bounded-progress record.

The shared APFS container therefore remains about 313.8 GB short of the
1,000,000,000,000-byte target. Read-only inventory measured approximately
243.9 GB under excluded `/Volumes/Ephemeral/cache` children, 54.3 GB in
`/Users/dazheng/.cache`, and 9.9 GB in `/Users/dazheng/.colima`; all remain
outside automatic cleanup. Tart reports its local VMs stopped, and the model
services are stopped, but these native-owned stores remain protected pending
exact owner authorization and immediate handle rechecks. Review-only Xcode and
scratch classes remain separately gated.

### 2026-09-08 cache backlog and configuration follow-through

Two additional scoped `ephemeral-cache` automatic batches completed through the
installed `v0.5.11` binary. Each applied 500 bounded actions with no failed,
uncertain, or gate-skipped targets; the batches measured 36,307,173 and
91,990,782 bytes respectively, while both observed zero net APFS free-space
increase. The second batch left 751 eligible candidates. This is expected
copy-on-write accounting evidence, not permission to treat logical deletion as
physical recovery.

A separate `hostctl-config` branch, `codex/m5-cache-review-classes` at commit
`367c3c1` (rebased onto the current config `main`), passed `hostctl config lint`
with 13 classes. It keeps the user UV
archive under the existing automatic bounded class and adds review-only
`model-caches` and `toolchain-caches` prescriptions. The exact review sheets
show 51,910,304,033 bytes of model/Hugging Face candidates and 1,405,507,513
bytes of Node template candidates. The branch is pushed for review; the live
config remains commit `35d3f16` until it is explicitly promoted.

Current `disk3` free space is 689,747,222,528 bytes, leaving a
310,252,777,472-byte gap to the 1,000,000,000,000-byte objective. The remaining
large stores are native-owned Tart data (about 146 GB of cache and 108 GB of
allocated VM trees), Xcode DerivedData (about 53 GB), model/Hugging Face data
(about 52 GB in the proposed review class), and scratch data (about 13 GB).
Tart VM deletion and review-class cleanup remain exact-target, owner-approved
operations; active claims and native runtime authorities stay protected.

### 2026-09-08 installed health and symlink follow-through

The corrected maintenance-health behavior was built and installed as native
Darwin/arm64 `v0.5.11.1` (SHA-256
`603e696cdfa3aa396e1477712fcb4f54ece6af835a8d899601b0b254a1f04e09`). The
installed `storage doctor --class xcode-derived` reports the fresh bounded
partial receipt as maintenance `healthy:true` with a zero no-progress streak;
the remaining critical finding is the actual disk3 headroom.

The next scoped UV archive batch exposed an apply bug: three planned symlinks
were classified as ordinary files, so their enclosing directory actions failed
with `directory not empty`. The apply re-check now preserves a planned symlink
type and removes only that exact symlink, while still rejecting a symlink swapped
in for a planned regular file. The regression is covered in
`internal/storage/apply/recheck_test.go`; `go test ./...` and `make ci-darwin`
pass. The new binary is installed with the previous artifact retained for
rollback.

### 2026-09-08 installed v0.5.11.2 retry

The symlink-aware fix was rebuilt and installed as native Darwin/arm64
`v0.5.11.2` (SHA-256
`ebdf72eeb5af001da9bcc161a1e7136bbf5e0c90daa93410b6c47d5a8e6a134b`). The
installed artifact is code-signature valid and passes `hostctl install check`.

A live scoped `ephemeral-cache` retry applied its full 500-action bound with no
failed or uncertain actions, including the previously blocking UV symlinks. It
was limited by the declared `max_action_items` bound and left further eligible
cache candidates for later ticks; the apply recorded 59,928,576 observed bytes
of free-space increase. Two subsequent bounded retries also completed with zero
failures or uncertainties and observed 187,895,808 and 110,350,336 additional
bytes. The latest plan still reports 581 eligible UV candidates, so the hourly
unit will continue draining them under the same bound. Current disk3 free space
is 844,156,911,616 bytes, leaving a 155,843,088,384-byte gap to the
1,000,000,000,000-byte objective.

### 2026-09-08 remaining automatic artifact batches

After the observer released the storage lock, the installed binary completed
the remaining eligible automatic artifact work. Node dependencies applied four
directory units; seven additional candidates were withheld by the credential
marker gate. Swift products applied three units and observed 5,623,119,872
bytes, and the general worktree-artifact class applied two units. No action
failed or became uncertain. The node batch returned partial because its seven
credential-marked candidates remain intentionally protected; this is visible
progress under the bounded health rule, not a successful deletion of those
paths.

The latest disk3 sample is 850,075,934,720 bytes free, leaving a
149,924,065,280-byte gap to the objective. The Python-environment class remains
indeterminate for one oversized virtual environment whose recursive measurement
exceeds the fixed traversal bound, so it remains fail-closed.

### 2026-09-08 final automatic artifact pass

The next automatic pass applied one remaining node dependency directory and one
remaining Swift product directory. Seven node directories remain withheld by
the exact `.env` credential-marker gate; no failed or uncertain action was
reported. The current live sample is 846,939,500,544 bytes free, with the
remaining headroom supplied by review-gated and native-owned stores described
above.

### 2026-09-08 automatic backlog recheck

The latest live recheck found no eligible labelled-trash, OS-temp, general
artifact, or Swift product work. Seven node dependency trees remain withheld by
the `.env` credential-marker gate, and the Python environment class remains
indeterminate because one virtual environment exceeds the fixed recursive
measurement bound. The UV archive still has 581 eligible candidates under its
500-action batch limit. A contemporaneous disk3 sample measured 853,389,619,200
bytes free; APFS headroom is sampled again immediately before every destructive
step.

### 2026-09-08 end-to-end LaunchAgent verification

The installed `v0.5.11.3` LaunchAgent was kickstarted through launchd and
completed at `2026-09-08T11:54:28Z`. It applied 501 automatic actions with no
failed or uncertain actions, observed 374,140,928 bytes of reclaim, and recorded
the remaining backlog as an explicit partial result. `hostctl capabilities
supervisor` now reports that fresh partial receipt consistently, with the unit
loaded and reboot-persistent. A subsequent disk3 sample measured
853,682,835,456 bytes free.

### 2026-09-08 supervisor status consistency

The installed capability report previously labeled a progressing bounded
`partial` receipt as `failed`, even though maintenance health had verified
physical progress. The supervisor mapper now preserves `partial`, marks its
freshness as fresh, and reports the remaining backlog as a constraint. The
regression is covered in `internal/supervisor/supervisor_test.go`.

Native Darwin/arm64 `v0.5.11.3` (SHA-256
`b115c4ea5e9bbb85f53580f2b13f5d5256304e6119fa42442a56ae4ce688cd8c`) is
installed, signed, and passes `hostctl install check`. The live capability
probe now reports `run_status:partial`, `run_outcome:partial`, and a fresh
receipt while the loaded LaunchAgent remains reboot-persistent.

The pressure branch was then rebased onto hostctl `main` at `c4a3ec7` so the
parallel Air worktree-detection fix is retained. Darwin CI passed again, and
native Darwin/arm64 `v0.5.11.4` (SHA-256
`2692e1a1988483483ecf599a16c7d04fa426b24d087835bf83790e3d6333636c`) is
installed and code-signature valid. Its live supervisor probe preserves the
fresh progressing-partial status.

### 2026-09-08 v0.5.11.5 LaunchAgent dogfood

The host-owned `dev.hostctl.storage-auto` unit was kickstarted after the
install and executed `/Users/dazheng/.local/bin/hostctl` v0.5.11.5 end to end.
The run completed at `2026-09-08T12:40:14.4369Z` with 500 applied actions, no
failures, skipped gates, or uncertainties, and an explicit `partial` outcome
because the bounded backlog remains. The receipt observed zero net free-space
increase while the active build/model producers were writing concurrently. A
fresh `capabilities supervisor` probe reports `run_status:partial`, the new
receipt timestamp, `loaded:true`, and `will_survive_reboot:true`. The current
disk3 sample is 857,201,139,712 bytes free, leaving a 142,798,860,288-byte gap.

### 2026-09-08 isolated automatic-config promotion

To separate unattended behavior from review approvals, a second config branch,
`codex/m5-uv-auto-only` at `a3e0067`, adds only
`/Users/dazheng/.cache/uv/archive-v0` to the existing automatic UV class. It
passes `hostctl config lint` and is pushed from current config `main`; the live
checkout remains unchanged until that branch is promoted. This change does not
authorize model, Xcode, scratch, or native Tart cleanup.

### 2026-09-08 critical largest-candidate automatic batches

The bounded automatic prefix was previously ordered by candidate path. On this
host that let the UV archive consume all 500 action slots on small files while
multi-hundred-MB cache trees waited behind them. Hostctl now accepts the typed
`automatic.selection_order: largest_candidate_bytes` policy. Under critical
pressure it orders auto candidates by complete apparent bytes descending, with a
path tie-break; normal pressure and review classes retain path order. The batch
records the selected order in its digest and apply validates the same ordering.

The config change is staged on `codex/m5-uv-auto-only` at `9a01584` and
`codex/m5-cache-review-classes` at `829c6c5`; neither branch has been promoted
to the live checkout. Dogfooding the isolated UV policy applied 500 candidates
per run with no failures, skipped gates, or uncertainties. The first batch
measured 5,495,347,318 bytes and observed a 2,041,188,352-byte APFS increase;
the second measured 2,544,604,961 bytes while active producers consumed the
observed gain during the run. A fresh sample is 857,221,267,456 bytes free,
leaving a 142,778,732,544-byte gap to the 1,000,000,000,000-byte objective.

The source branch includes the planner, plan-schema, apply-validation, config
validation, and regression-test changes. `go test ./...` and `make ci-darwin`
pass; the release was then installed and verified through the native supervisor
path below.

The isolated largest-first policy was exercised a third time after installation:
500 actions applied with no failures, skipped gates, or uncertainties, measuring
711,558,590 bytes. APFS free space fell from 857,197,117,440 to 851,252,207,616
bytes during that run, demonstrating that active producers can outpace safe
automatic reclaim. The latest authoritative `diskutil` sample is
851,252,039,680 bytes free.

### 2026-09-08 installed v0.5.11.5

The source branch was released as native Darwin/arm64 `v0.5.11.5` with
SHA-256
`9fdcb51a62138ce587cfc32cf17415f2396c8dfc1e1f5f4dbca570e5f38ef9db`. The
immutable artifact is installed at
`/Users/dazheng/.local/lib/hostctl/hostctl-v0.5.11.5-9fdcb51a6213`; the
candidate passes `install check`, the code-signature verification, and the
installer's compatibility gate. The existing LaunchAgent remains loaded and
reboot-persistent, so its next tick will execute this binary. Its current
receipt is still the earlier bounded whole-host partial run until that tick;
the capability probe reports that receipt and its known backlog explicitly.
