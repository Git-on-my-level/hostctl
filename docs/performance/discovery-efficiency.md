# Resumed discovery profiling, 2026-10-24

This is a generated-workload performance experiment, not an incumbent comparison
or production acceptance run. No storage command, host config edit, cleanup,
process intervention or other worktree was used. All fixture and profile artifacts
live under this worktree's ignored `.discovery-profile/` directory.

## Reproduction

`TestDiscoveryProfile` drives `evaluateClassesContext` and `RunScheduledClasses`,
including selection and candidate evaluation, not a standalone discovery loop.
It generates 120,000 cache files in 16 buckets, and 64 worktrees containing 32
source directories with 64 files each plus four artifact directories. Four cache
classes and four staged artifact classes run with four class workers and eight
shared readers. Each cache is interrupted at the same first-file event before
checkpointing, then the complete class pool resumes from disk. The cache classes
intentionally share the generated tree to put concurrent syscall/allocator/cursor
pressure into the same process. This is not a valid production overlapping-roots
prescription and does not test production config admission.

Run from the repository root (output directories must be owner-only):

```sh
mkdir -p .discovery-profile/current
HOSTCTL_DISCOVERY_PROFILE="$PWD/.discovery-profile/current" \
  go test ./internal/app -run '^TestDiscoveryProfile$' -count=1 -v
```

After one generation, `HOSTCTL_DISCOVERY_FIXTURE` can name its `trees` directory
to reuse that generated tree read-only. Generation and checkpoint seeding happen
outside the measured CPU/trace/MemStats interval. Outputs include `cpu.pprof`,
`trace.out`, `allocs.pprof`, and `allocs-base.pprof`. Use the allocation baseline
to exclude generation/seeding from sampled allocation reports:

```sh
go tool pprof -top .discovery-profile/current/cpu.pprof
go tool pprof -top -alloc_space \
  -base .discovery-profile/current/allocs-base.pprof \
  .discovery-profile/current/allocs.pprof
go tool trace -pprof=sync .discovery-profile/current/trace.out > .discovery-profile/current/sync.pprof
go tool pprof -top .discovery-profile/current/sync.pprof
```

For the recorded baseline, source at `bc92eae` (implementation `eca2d96`, #114)
was extracted inside `.discovery-profile/baseline-src/`. The final harness was
copied into that snapshot with only the new metrics logging removed. This allows
baseline and optimized runs to use the same seeded-interruption procedure and
existing generated trees, without reverting or replacing the working source.

## Results

Measured on macOS arm64, Go 1.27.0, on an already loaded host. Load averages around
the paired run were 113/144/218; they were neither controlled nor the 200–330
load in the incident report. One paired final run is recorded below; small time
differences should not be treated as stable estimates. Wall timing excludes
fixture creation, initial seeding and profile start/stop. Allocation totals and GC
counts are deltas from `runtime.MemStats`, not sampled estimates.

| Metric | Baseline | Directory frontier |
| --- | ---: | ---: |
| Resumed checkpoint part files, including base64 | 74,241,570 B (54 parts) | 435 B (1 part) |
| Checkpoint load | 1.631689 s | 0.000357 s |
| Class pool evaluation | 9.443040 s | 6.779611 s |
| Final checkpoint publication | 0.080460 s | 0.108888 s |
| Total measured wall | 11.155189 s | 6.888856 s |
| Allocated bytes | 3,129,453,488 | 1,791,364,448 |
| Allocations | 11,885,122 | 9,962,642 |
| GC cycles | 38 | 15 |
| Aggregate GC pause | 0.876720 s | 0.779762 s |

Total wall fell 38.2%, allocation bytes 42.8%, allocation count 16.2%. Checkpoint
reduction here comes mainly from removing pending files; the codec also compresses
repeated path and participant metadata. This does **not** imply that every found
set or directory frontier compresses to hundreds of bytes. The high-entropy
100,000-directory checkpoint test proves multipart round trips remain necessary.
Small final-checkpoint fsync timing did not improve and is noisy under host load.

CPU profiles attribute 78.5% of baseline samples to `os.Lstat`; discovery itself
accounts for 3.44 sampled CPU seconds before versus 1.08 after. Optimized discovery
is dominated by directory reads rather than file re-stats. Live candidate gates
still dominate: their metadata checks remain, and `os.Lstat` still accounts for
76.3% of optimized samples. Sampled total CPU increased from 12.87 to 14.24 seconds
while wall time decreased, so this run establishes less discovery CPU and lower
allocation, not lower total process CPU under changing contention.

The allocation-difference profiles attribute about 1,290 MiB cumulatively to
baseline checkpoint loading, including about 549 MiB of JSON decoder fetch
allocation. Loading a 435-byte checkpoint removes that repeated parsing and
allocation. Candidate/report and live metadata allocations remain substantial.
Allocation profile snapshots lag live allocations until collection, so use the
MemStats table for exact totals rather than summing sampled stacks.

The trace's aggregate mutex delay fell from 23.73 to 14.91 seconds. This is summed
over goroutines and is **not** wall time. `Schedule.Started` and the class pool's
candidate channels still contribute; the change does not replace their locks or
candidate safety work. GC completion/scheduling also contributes to aggregate
waiting; it did not disappear. These data do not establish that `Schedule.mu` or
GC caused the incident's full 17x in-run slowdown.

Optimized class/root metrics show cache discovery taking 0.95–1.50 seconds per
class (120,016 visited entries, 16 remaining directories), and the shared traversal
taking 0.581 seconds (133,825 inspected entries, 2,433 directory transactions).
Shared values appear on all four members and must not be summed. Four declarations
visit the cache independently; the shared group visits worktree directories once.

Initial exploratory default-worker runs measured 21.15 s before and 8.33 s after,
but seeded different numbers of cache queues depending on worker scheduling.
The deterministic four-worker pair above is the primary comparison.

## Safety and limits

Discovery commits each directory and inline children as one transaction. Files
never enter the frontier. Exclusions and discovered counts roll back with an
interrupted directory, preserving resumed counts. Processed directories release
worktree attribution and queue references. Candidate metadata gates still run
fresh after name discovery, including symlink and `entry_types` handling.

Version 2 checkpoints use compact JSON and gzip with 1 MiB compressed parts.
The limits are 128 MiB expanded and 32 MiB compressed, reported with actual sizes.
Overflow fails visibly through the existing `maintenance_state_unavailable` path;
no truncated found set is published. The small atomic manifest is written last.
Validation retains owner/mode/no-follow checks, strict duplicate/unknown/trailing
JSON rejection, gzip integrity, manifest size checks, unique safe part names and
complete-part requirements. Valid legacy queues restart discovery and explicitly
report the discard; malformed legacy data refuses resume.

Tests cover default and bounded modes, depth, pruning, all-children selection,
name/glob/marker exclusions, files, directories, symlinks, broken links and all
`entry_types` combinations against the existing unscheduled implementation. The
existing solo/shared equivalence, generated-tree, candidate-gate and byte-identical
plan tests remain unchanged. New interruption tests prove that inline files are
never partially committed. Checkpoint tests exercise expanded/stored limits,
decompression overflow, gzip corruption, ambiguous/duplicate/unsafe manifests,
missing parts, strict JSON, legacy discard and preservation of the previous
checkpoint when real manifest publication fails.

## Unverified

The production hourly timeout was not reproduced: this smaller generated tree
completed on both implementations. The test does not traverse 11.7 million entries
or reproduce the original host load. It measures actual class evaluation and
cursor costs under concurrent pressure, not the real host's complete gate mix.
No claim is made that hourly runs will now finish or that critical free space
will recover. No storage apply/auto/judge command was run and nothing was installed.
Linux compilation and runtime checks are reported separately in the delivery.
The optional selector-preserving config-digest reset is outside this change.
