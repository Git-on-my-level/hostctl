# Unattended storage prescription

This is the [starter](../storage-starter/README.md) after its owner opts in to
cleanup on a timer. The two files are rendered for the same fixed example facts
as the starter:

- `darwin/storage/ephemeral.json`: home `/Users/example`, worktree root
  `/Users/example/code`.
- `linux/storage/ephemeral.json`: home `/home/example`, worktree root
  `/home/example/code`.

[Going unattended](../../going-unattended.md) walks through making this change on a real host and
installing the timer. [`../storage-unattended-all/`](../storage-unattended-all/README.md)
is the same opt-in with whole worktrees moved to `auto` as well.

## What changed from the starter

Diff either file against its starter twin; these are the only differences.

1. **`supervisor`** with a daily schedule (`04:15` local time) and no
   `previous_authority`. An absent previous authority states that this host has
   no earlier cleanup scheduler for these classes, so `install` and `enable` are
   the whole path and `cutover`/`reverse` are refused (SPEC §12). If your host
   already runs a cleanup job over the same directories, name it here instead,
   or two schedulers will own one class.
2. **`eligibility: auto`** on build output, tool caches and Xcode DerivedData,
   with the description's "Review only." replaced. Whole linked worktrees stay
   on `review`.

The claims side is the starter's own and is unchanged. `claims_publisher` is
hostctl's built-in process observer (SPEC §11.3.1), covering exactly the
worktree roots. It publishes a `claims-v1` document every minute listing the
paths under those roots where a process is working. Defaults apply: refresh 1
minute, TTL 180 seconds, linger 600 seconds. The two worktree classes name
authority `hostctl-processes` and that document in `active_claim`. A candidate
that a fresh document claims is kept. If the document is missing, stale, or
does not cover the candidate, the gate is indeterminate and the candidate is
kept.

The rest of the starter is unchanged too: headroom, the `automatic` caps (500 items
and 100 GiB per run), the protect marker `DISK_SPACE_KEEP`, the coverage
exceptions, and the 90-day validity window. When `valid_until` passes, the
prescription is stale and unattended runs refuse until a person reviews it and
moves the date.

## Why each class has its setting

The test is whether the gates the class already carries make a wrong deletion
cheap and recoverable, with no person looking. Every class still passes the
apply-time checks hostctl always runs: candidate-atomic re-verification, the
open-handle and process check at the moment of deletion, and the protect marker.

| Class | Decision | Why |
| --- | --- | --- |
| `worktree-build-output` | `auto`, reads claims | A candidate must be git-ignored, contain no tracked file, sit next to the manifest that regenerates it (`package.json`, `Cargo.toml`, `Package.swift`), and be unchanged for 7 days. It is generated output by construction, so the worst outcome is a rebuild. The claims gate covers the case SPEC §11.3 names: deleting a working agent's build output forces a rebuild in the middle of its work. |
| `linked-worktrees` | `review`, reads claims | The gates come from the starter: native `git worktree` removal only, `vcs_clean` (which also refuses paused rebases, merges, cherry-picks and bisects, SPEC §11.1), no unique ignored content, HEAD contained in a ref that `origin` advertises at apply time, and 14 days idle. Every commit therefore already exists on the remote, and a wrong call loses a checkout that can be recreated from `origin`. It stays on `review` because the cost is not only the checkout: a paused agent session that returns to a missing directory has lost its place, and the built-in observer cannot see a paused session. A person approves each worktree with `hostctl storage review --class linked-worktrees`. The class already carries `active_claim`, which lint requires before `auto` on `worktree_reclaim` (SPEC §11.3), so promoting it is one edit ([Going unattended](../../going-unattended.md#whole-worktrees)). |
| `tool-caches` | `auto` | Only the named caches (`go-build`, `pip`, `node-gyp`, Yarn's cache, npm's `_cacache`) qualify, and only when nothing inside has changed for 30 days. Their tools recreate them on demand. They are outside the worktree roots, so the observer does not cover them, and they do not read claims. A cache untouched for a month is not in use, and the process check at deletion covers the rest. A wrong call costs a re-download, which fails if the machine is offline. |
| `xcode-derived-data` (macOS) | `auto` | Per-project DerivedData folders that Xcode rebuilds, and only when nothing inside has changed for 14 days. A wrong call costs a rebuild and re-index. |

The three `auto` classes are the ones whose gates bound the cost of a mistake
to rebuilding or re-downloading something. Leave a class on `review` if that is
not true on your host. A worktree root whose checkouts have no `origin` remote
is a separate case: there the `linked-worktrees` sync gate cannot pass, so the
class reclaims nothing whatever its eligibility.

## What the observer does not see

The built-in observer only reports processes on this machine. It does not see
a paused agent session with no local process once `linger_seconds` has passed,
work driven over a network mount from another machine, other users' processes,
or work that starts between its last refresh and apply's own process check. The
full list is in
[the claims contract](../../claims-authority-contract.md#the-built-in-process-publisher).
For a paused session, the 7-day age gate is what protects its build output,
not the observer, and its worktree is not removed without a person's approval. An orchestrator that publishes claims synchronously when work starts
and stops is the stronger authority. If you have one, point `active_claim` at
its document instead of the built-in one.

## Kept truthful by tests

- `TestUnattendedExamplesMatchStarterOptIn` (`internal/config`) re-renders the
  starter and applies the opt-in above. It fails if these files differ from the
  result, so a change to the starter shows up here too. Regenerate both with
  `HOSTCTL_UPDATE_STARTER_EXAMPLES=1 go test ./internal/config -run 'Test(Starter|Unattended)ExamplesMatch'`
  and review the diff.
- `TestUnattendedExamplesLintClean` runs `config lint`'s reader and the
  bundled JSON Schema over both roots.
- `TestUnattendedExampleOptIn` pins the opt-in: no previous authority, the
  publisher covering exactly the worktree roots, the worktree classes reading
  it, which classes are `auto` in each example, and the starter's protect
  marker and absence of judgment kept.
- `TestUnattendedExamplesDeriveInstallPlans` (`internal/supervisor`) derives
  `supervisor plan --operation install` from each file and checks it yields
  `dev.hostctl.storage-auto` and `dev.hostctl.storage-claims` on macOS, the
  `hostctl-storage-auto` and `hostctl-storage-claims` service and timer pairs
  on Linux, and no incumbent. It also checks that `cutover` and `reverse` are
  refused.

Like the starter, each directory is a valid host root for
`hostctl config lint --config DIR`, but it is not a ready prescription for your
machine, because its `host_id` names no real host.
