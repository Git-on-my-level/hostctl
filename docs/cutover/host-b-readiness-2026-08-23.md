# Host B storage-authority readiness — 2026-08-23

Evidence: `m5-mbp-m1-20260823T182755Z.bundle.json`, kept with Host B's
comparison evidence in its private config repository, recorded
from committed recipe `c08cb9b` with behaviour binary `d3a4888` and clean
prescription commit `bbecc1d`. The bundle is complete and its structural and
per-class candidate windows held.

## Live M1 field table

| Class | hostctl discovered | incumbent discovered | hostctl eligible | incumbent eligible | hostctl-only | incumbent-only | Assessment |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| labelled-trash | 0 | 0 | 0 | 0 | 0 | 0 | equal |
| os-temp-omi | 0 | 0 | 0 | 0 | 0 | 0 | equal |
| xcode-derived | 150 | 151 | 0 | 0 | 0 | 1 | safe under-coverage; see attribution |
| scratch-unlabelled | 16 | 16 | 0 | 0 | 0 | 0 | equal |
| worktrees | 112 | 1 | 0 | 1 | 111 | 0 | incumbent target covered; see attribution |

Free bytes were equal at `952,512,487,424`. The two implementations sampled
that field in the same second.

## Attribution of the unequal sets

The xcode incumbent-only path is
`~/Library/Developer/Xcode/DerivedData/CompilationCache.noindex`. The Host B
prescription excludes it. This is narrower than the incumbent and creates no
new deletion target; it may leave rebuildable cache bytes behind.

The 111 worktree hostctl-only paths are an intentional population-shape
difference, not 111 additional deletion targets. `inventory --matched-set`
reports every registry-confirmed linked worktree under Host B's prescribed root
before eligibility. The incumbent plan reports only its one clean, inactive,
aged reclaim candidate. That sole incumbent candidate is present in hostctl's
112-path set, so incumbent coverage is 1/1. Hostctl reports zero eligible
worktree candidates because the whole class remains `review`; it is not an
unattended deletion surface. Promoting it to `auto` remains forbidden until an
`active_claim` gate and claims-v1 publisher exist.

This attribution satisfies the M1 requirement to explain every hostctl-only
path without weakening the conjunction-only safety gates or encoding another
host's roots in the binary.

## Cutover decision and reversal

I would flip Host B today: **yes**, once David explicitly names `hostctl` as the
single storage authority. The binary and prescription are ready for a named,
reversible cutover, but this record does not authorize that owner decision.

The incumbent remains loaded and is still the sole scheduled authority:
`gui/501/com.dazheng.mac-cleanup`, sourced from
`~/Library/LaunchAgents/com.dazheng.mac-cleanup.plist`, runs
`~/machine-config/macctl cleanup auto --quiet` daily at 04:15. The 2026-08-23
readback showed it idle, with one prior run and last exit 0. No hostctl schedule
was installed.

At the named cutover, first re-run `hostctl storage doctor` and save/review a
fresh `hostctl storage plan`. Stop and unload the incumbent cleanup unit before
any `hostctl storage auto` invocation or schedule is enabled. Record the exact
incumbent unit state and path at that moment. Reversal is to stop hostctl
invocations, restore/reload that recorded incumbent unit, and confirm only the
incumbent is scheduled. The disposable macOS VM rehearsal and replay/restore
evidence are in `docs/cutover/records/2026-08-23-macos-vm-rehearsal.md`.

This cutover transfers only storage cleanup. Hermes, models, VMs, Tailnet, and
machine-config apply remain with their existing owners.
