# M5 maintenance scheduling investigation

The one-terabyte recovery goal remains incomplete. On 2026-09-08 UTC the shared
APFS container still had approximately 46 GB free. Native auto PID 66868 was
observed alive and traversing UV archive entries, then stale QA app bundles;
its storage journal had no new actions yet. It was not restarted.

A controlled read-only measurement used `/usr/bin/du -sk` on:
`/Volumes/Ephemeral/scratch/worktrees/omi-atlas-identity-and-halo/desktop/macos/Desktop/.build/arm64-apple-macosx/debug/ModuleCache`.
All three successful runs reported 574200 KiB and no diagnostics:

| Execution | Elapsed seconds |
|---|---:|
| Normal | 0.044 |
| `/usr/sbin/taskpolicy -b` | 6.704 |
| Normal, repeated | 0.008 |

This isolates a substantial background scheduling cost on this live host. It
is a single cached directory comparison, not a throughput guarantee or a
recorded adapter-parity comparison. Normal-priority scheduled whole-host
completion still requires live verification after installation.

The optional supervisor resource-priority prescription preserves existing
background bytes by default, and maps an explicit normal setting through each
native supervisor. No cleanup safety gate or budget is altered.

The proposed Swift cleanup class was narrowed after an exact-name inspection
found GoogleService-Info.plist inside the compiled application resource bundle.
The revised class retains bundles and dependency checkouts and selects compiler
caches/object directories, test executable output and debug symbols with parent
Swift build-description evidence. Config lint passed; real inventory and apply
remain pending the active whole-host run's lock.

## Cutover and nested-output probe

At 00:20 UTC the original run was paused through its exact hostctl-owned
launchd unit. While paused, the storage journal's last mutation timestamp was
verified to precede the run's start. It was then terminated before any deletion;
the unfinished receipt was retained. Config commit 4a498e9 was activated and the
supervisor disable/install/enable plans all succeeded. The installed and loaded
unit has ProcessType Standard, LowPriorityIO false, and StartInterval 3600.

The narrower Swift inventory completed with 828 matched directories and 726
eligible directories. A later plan saw 734 eligible and reached the 500-item
bound. The automatic bounded batch skipped all 500 candidates: compact ignored
listing on a path beneath an ignored .build ancestor caused Git's fatal
"directory entry not superset of prefix" error. No deletion occurred in that
batch.

Compact listing is now restricted to the first generated component. A real-Git
regression on nested compiler output verifies successful inspection and retained
.env refusal. A read-only apply-safety probe on the exact formerly failing live
path passed after the fix. Full batch reclamation remains to be verified.

## Whole-directory proof and recovery

With the nested-listing repair installed, the first Swift batch applied all 500
candidates without skips or failures. Apparent reclaimed bytes were
157676686403; observed APFS free-space increase was 160654548992, reaching about
205 GB free. The next bounded batch was started from fresh state.

A native probe of the full compiler-output subtree passed under the existing
credential policy. The earlier filename-only inspection was overconservative:
the existing dependency policy recognizes bundled client metadata. Checkouts
with exact credential markers remain held. The binary-artifact subtree still
exceeded the bounded ignored-leaf transcript even after the nested-path repair.

The revised generated-directory proof requires empty tracked and unignored sets
and a complete bounded recursive credential scan. A native read-only probe of
the formerly overflowing binary-artifact subtree passed. The original credential
regressions still pass, and a new regression rejects unignored content. No
output or traversal bound has been raised. Whole-directory production apply
requires the validated release artifact and a fresh plan.

## Verified Swift reclamation and native follow-through

The native Darwin artifact `v0.5.4-pressure.8f87a55` was installed with SHA256
`ba17f22641b6769f697c3f56026a62103a18240552819408243568ed9fadbe18`.
Its exact-head GitHub run 34174996544 passed on macOS and Ubuntu. Local Darwin
checks passed; local full `make ci` could not run its Linux stage because the
Docker socket was unavailable.

Four fresh automatic batches applied 500, 234, 98, and 86 actions respectively,
with no skips or failures. The latter two used the expanded SwiftPM compiler,
binary-artifact, and repository-cache class. Actual APFS capacity free reached
679016062976 bytes at approximately 01:19 UTC. This is below the 1000000000000
byte goal. Source worktrees, dependency checkouts, credential-review markers,
and pinned or actively claimed worktrees were retained.

A whole-host run was then started through the installed launchd unit at
01:19:48 UTC, receipt id `2d1a8d83-1c4b-4076-958a-7c4467de6583`. Its binary
identity was independently verified through its open executable. Completion
and whole-host freshness remain pending; scoped cleanup success does not prove
whole-host maintenance health. Config commit 35d3f16 retains hourly normal
priority scheduling and the raised headroom thresholds.

The dependency class subsequently reproduced the original failure: 1,206
generated directories reached evaluation, but sequential recursive size walks
consumed the 900-second class deadline and made the class unplannable. Commit
`c04c55f` caches tracked-state probes per staged worktree, evaluates candidates
with a bounded eight-worker pool while merging results in path order, and gives
each candidate a 45-second child deadline. A real-host run using the resulting
binary produced a complete bounded dependency plan and began applying its 500
actions; its journal remains the authoritative progress record.
