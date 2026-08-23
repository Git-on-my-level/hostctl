# VM storage rehearsal record — 2026-08-23

Guest: `hostctl-macos-01` (macOS 26, smoke NAT, no host mounts).
Binary: `06a8b96-dirty` darwin/arm64.
Recipe: `scripts/cutover/vm-rehearsal.sh`.

| Step | Result |
|---|---|
| Plan | digest `sha256:441671dbca417177882df12441bf5bbfb38d5d71cfdd9ecf47a2589a82b9c90a`, 4 actions |
| Apply | 4/4 `applied`, `TARGET_GONE`, exit 3 (`ineffective_reclaim`: journal 88 B vs APFS Δ 61 KiB) |
| Replay `--dry-run` | 4/4 `already_absent`, exit 0 |
| Reverse | fixture restored; **no** `hostctl` auto unit; guest has **no** `macctl` |

Linux guest `hostctl-linux-01` stopped unexpectedly (`VZError` internal) before this run. Not retried in this record.

**Not done:** this laptop's `macctl cleanup` was not disabled. No `hostctl` auto was scheduled.
