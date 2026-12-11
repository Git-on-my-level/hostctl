# hostctl launch video: plan

**What it is.** It reclaims disk on agent machines without deleting work in progress.
It is safe to leave unattended and runs on macOS and Linux as one binary.

**For whom.** People who run coding agents on their own machines, and people who run
a fleet of them.

**Angle.** Every agent developer has watched an "old" worktree get deleted while it was
still needed. The video shows the naive fix doing exactly that, rewinds, and then shows
`hostctl` deciding by evidence. Each refusal comes with the reason.

**Hook.** "Coding agents fill disks." Worktree cards flood the grid while the disk meter
turns red. Eight cards land within the first second.

**Tone.** Polished and dry, in the same family as the agent-condom explainer. It has no
voiceover and is driven by captions, with a synthesized bed in D minor that resolves to
F major once hostctl appears.

## Storyboard (51.5 s, 1920×1080, 30 fps)

| # | Time | Caption (title / sub) | Picture | Sound |
|---|---|---|---|---|
| 1 | 0.0–6.4 | Coding agents fill disks. / Every task leaves a worktree, build output and caches behind. | 36 worktree cards pop in, accelerating. The disk meter fills, goes red and shakes. | D-minor pad, a sub pulse building, a pop per card |
| 2 | 6.4–8.8 | The usual fix deletes whatever looks old. / It works, until it removes work in progress. | A `find ~/code -mtime +14 -exec rm -rf` line sweeps and every card crumbles. The meter reads "space freed". | A noise riser and a crunch per card |
| 3 | 8.8–12.6 | It just deleted work in progress. / An agent was still in one. Another held a commit never pushed. | Freeze on empty slots. Two red ghosts remain: *1 commit was never pushed* and *an agent was still working here*. | A tape stop into a low drone |
| 4 | 12.6–14.6 | Put hostctl in between. / Cleanup rules as reviewable data, checked again at the moment of deletion. | Rewind: the sweep runs backwards and everything returns. The grid collapses to the six real worktrees. | A rising rewind, then the groove starts (F–C–Dm–Bb) |
| 5 | 15.0–25.6 | Nothing is deleted from a guess. / A worktree goes only if it is clean, pushed and not in use. Then: If it can't prove that, it keeps it. / And it tells you which check failed. | A scan beam checks five gates per row, slowly for the first three rows and fast for the rest. Real verdicts: *reclaim 350 MB*, *HEAD not on any remote*, *in use by pid 9575*, *reclaim 800 MB*, *untracked files*, *DISK_SPACE_KEEP file*. Counters reach **2 to reclaim (1.15 GB) / 4 kept**. | A tuned tick per pass, a low thud per fail, a chime for reclaim |
| 6 | 25.6–33.0 | A person signs off on the exact candidates. / Bound to this host, these rules and each directory. Good for one day. | The two green rows fly into a review sheet carrying the real `gates_passed` list. A cursor ticks both boxes, types `you` and clicks *Sign sheet*. | Clicks, keys and a two-note confirm |
| 7 | 33.0–39.8 | Apply checks every target again. / Removed by git worktree remove, never forced. Each HEAD is kept as a ref. | A terminal types `storage plan --acknowledgement` and `storage apply`. The real JSON shows the *delivered tree removed without force; HEAD retained at refs/hostctl/reclaimed/…* line and `measured_reclaimed_bytes: 1150000277`. The meter reads "+1.15 GB back". | Keys, an enter and a success arpeggio |
| 8 | 39.8–46.4 | Then let it run while you sleep. / Opting in is a diff you review. One binary, on macOS and Linux. No daemon. | A rules diff moves `review` to `auto` and adds `supervisor` 04:15, with `linked-worktrees` staying on review. Cards show the LaunchAgent `dev.hostctl.storage-auto` and the systemd `hostctl-storage-auto.timer`, then a 04:15 nightly card. The meter goes green. | A bell chime |
| 9 | 46.4–51.5 | — | The end card shows **hostctl**, *Reclaims disk on agent machines without deleting work in progress.*, `github.com/Git-on-my-level/hostctl` and *macOS + Linux · one binary · MIT · safe to leave unattended*. | An F add9 swell, a bell arpeggio and a fade |

**Poster.** The settled gates table at 24.0 s is baked in as frame 0.

## Source of truth

Every verdict, gate name, apply line and byte count comes from running `hostctl`
`main` (4f97c6c) in a sandbox (`capture/record-sandbox.sh`). The opening's extra
worktree names, the meter levels and the naive `find` cleaner are illustration. The
video makes no adoption, speed or savings claims beyond that one recorded run.
