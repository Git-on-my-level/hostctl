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
