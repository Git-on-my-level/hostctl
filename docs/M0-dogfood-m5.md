# M0 dogfood record — m5-mbp, 2026-08-19

> **Superseded as evidence** by
> the bundle `m5-mbp-m0-20260820T052808Z.bundle.json` (2026-08-20, kept with
> this host's comparison evidence in its private config repository), which
> records the same comparison as a checkable bundle. This page is kept for its
> narrative — particularly the adapter defect it found and the growth-rate
> argument — but its numbers were read off a terminal at GiB precision and
> compared by eye, which PLAN.md's preamble explicitly does not count as
> recorded.

Recorded because AGENTS.md forbids claiming parity with an incumbent without a
comparison run on a real host. `macctl` is the reference; disagreement is a
`hostctl` defect until proven otherwise.

Binary built on m4-air (`go1.26.4 darwin/arm64`), shipped to `/tmp` and
`codesign --force -s -` re-signed, never overwritten in place. Removed after.

## Parity — `storage status` vs `macctl cleanup status`

Samples taken seconds apart on a live, actively churning host.

| Field | macctl | hostctl | Result |
|---|---|---|---|
| container identity | `disk3` | `disk3` | match |
| free | 917.3 GiB | 917.3 GiB | Δ 0.04 GiB |
| used | 940.9 GiB | 940.9 GiB | Δ 0.01 GiB |
| total | 1.8 TiB | 1858.1 GiB | match |
| volume membership | data + ephemeral | 7 volumes, `disk3s1`–`disk3s7` | superset, enumerated |
| warn / critical | 300 / 150 GiB | `null` | unavailable, not disagreement |
| growth | 315.2 GiB/hour | −3.2 GiB/h, `short_noisy`, window 1.24s | see below |

**Thresholds.** `hostctl` had no config source on m5 (`config.state = absent`),
so it reported headroom as `null` rather than inventing prescription defaults.
That is the specified behaviour: factual `status`/`inventory` remain available
without a prescription; anything requiring prescription agreement fails closed.

**Growth is the one place `hostctl` deliberately disagrees.** `macctl` reported
315.2 GiB/hour, and across four samples during this session reported 193.7,
343.4, 356.5, 300.5, and 315.2 — values that cannot be real on a 1.8 TiB
container. They come from differencing free space between two close samples on a
busy host. `hostctl` reports the same underlying measurement but carries the
window (1.24s) and labels it `short_noisy`, and `doctor` may not present a
threshold crossing from such a window as measured fact. This is not parity; it
is the incumbent being wrong in a way the contract is designed to prevent.

## Command behaviour without a config source

| Command | Result |
|---|---|
| `context`, `schema`, `version` | ok |
| `capabilities storage` | ok — capabilities do not require a prescription |
| `storage status`, `storage inventory` | ok — factual, no invented defaults |
| `storage doctor` | `ok:false`, `config_not_ready` — fails closed |

## Zero-mutation verification

Before and after snapshots around the full M0 surface:

| Probe | Before | After |
|---|---|---|
| `machine-config` HEAD | `3d0ec1fc` | `3d0ec1fc` |
| `machine-config` status | 1 pre-existing untracked `.bak` | unchanged |
| launchd user services | 550 | 550 |
| `/Volumes/Ephemeral` listing digest | `986860881a8b7c9b` | `986860881a8b7c9b` |
| `/etc/hostctl`, `~/.hostctl`, app-support | absent | absent |

No path created, removed, or modified; no launchd domain touched; `macctl`
untouched and still m5's acting authority. A `ls -la ~` digest did change, which
is ordinary session churn from the SSH logins themselves rather than anything
`hostctl` wrote — corroborated by production code containing no
filesystem-writing call and no hostctl path existing afterwards.

## Defect found by this exercise

Running against real hardware rather than fixtures found the adapter selecting
the root container by plist `MountPoint == "/"`. macOS 26.6 never populates
`MountPoint` in `diskutil apfs list -plist`, and `/` is a sealed snapshot device
(`disk3s1s1`) rather than its volume (`disk3s1`), so selection failed on every
real Mac while passing every fixture. Fixed to resolve the container from
`statfs` on the root; `MountPoint` is now reporting data only.

## Not yet done

M0L (headless Linux) is unrun — no Linux adapter exists yet. Threshold parity is
untested because no `hostctl` config source exists on m5; testing it requires
authoring a `machine-config` storage prescription in hostctl's schema, which is
a change to m5's config repo and was deliberately not made.

## Count-field naming note

This run could not emit doctor class rows because m5 had no ready config. The
current schema makes units explicit when those rows are available:
`discovered_candidates`, `matched_candidates`, `eligible_candidates`,
`planned_candidates`, `planned_actions`, and `vanished_candidates`. Plan limits
likewise distinguish action items and bytes with `max_action_items`,
`max_action_bytes`, `planned_action_items`, and `planned_action_bytes`.
