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
