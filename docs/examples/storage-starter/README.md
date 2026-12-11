# Starter storage prescription

`hostctl storage init` writes this document into a new host root. The two files
here are the starter rendered for fixed example facts:

- `darwin/storage/ephemeral.json`: home `/Users/example`, worktree root
  `/Users/example/code`.
- `linux/storage/ephemeral.json`: home `/home/example`, worktree root
  `/home/example/code`.

On a real host, init substitutes the probed host id, the canonical home and
cache directories, each `--root`, and the current time as `reviewed_at`.
`TestStarterExamplesMatchRenderer` in `internal/config` fails when these files
drift from the renderer. Regenerate them with
`HOSTCTL_UPDATE_STARTER_EXAMPLES=1 go test ./internal/config -run TestStarterExamplesMatchRenderer`
and review the diff, because it changes what every new host starts with.

Each directory is a valid host root for `hostctl config lint --config DIR`. It is
not a ready prescription for your machine, because its `host_id` names no real
host.

## What the starter does

| Class | Handler | Selects | Gates beyond the shipped apply checks |
| --- | --- | --- | --- |
| `worktree-build-output` | `worktree_artifacts` | `node_modules`, `.next`, `target`, `.build` inside git checkouts and worktrees under each root | `git_ignored`, `git_tracked_empty`, the regenerating manifest beside it (`package.json`, `Cargo.toml`, `Package.swift`), nothing inside changed for 7 days |
| `linked-worktrees` | `worktree_reclaim` | whole linked worktrees under each root | native `git worktree` removal only, clean, HEAD contained in a ref `origin` advertises, nothing inside changed for 14 days |
| `tool-caches` | `bounded_tree` | `go-build`, `pip`, `node-gyp`, Yarn's cache and npm's `_cacache` | nothing inside changed for 30 days |
| `xcode-derived-data` (macOS) | `bounded_tree` | per-project folders in Xcode's DerivedData | nothing inside changed for 14 days |

Every class is `eligibility: review`. It honours a `DISK_SPACE_KEEP` file
inside a candidate as a protect marker, and carries a no-match exception that
expires with the prescription. No cleanup is scheduled. Use `hostctl storage review
--class NAME` to issue an acknowledgement sheet for the candidates a plan holds,
and `hostctl storage plan --acknowledgement PATH` to plan the ones you approve.
`hostctl storage apply` then removes them, whole worktrees included: only the
ones you approved, and only within a day of the sheet being issued.

"Nothing inside changed" is read by walking every entry of the candidate. A
candidate that cannot be read completely is left alone, because the part the
walk did not reach could hold a recent change. That happens when a candidate
holds more than 5,000,000 entries, or when one candidate takes longer than 45
seconds to evaluate. A linked worktree that large can be evaluated once it is
smaller, for example after its build output is reclaimed.

The starter declares hostctl's built-in process observer as its
`claims_publisher` (SPEC §11.3.1), covering exactly the worktree roots, and
both worktree classes read its document through `active_claim`. A candidate
that a fresh document claims is kept. If the document is missing, stale, or
does not cover the candidate, the candidate is kept too. So before the first
review, publish the document (`hostctl storage publish-claims`), and to keep it
fresh install the publisher's unit with `hostctl supervisor plan --operation
install` and `--operation enable`. `storage init` prints both as next actions.
It is the only unit the starter derives. The caches and DerivedData are outside
the worktree roots and read no claims.

Promoting a class to `auto` or adding a `supervisor` block is a deliberate
edit you review like any other change to the prescription.
[`../storage-unattended/`](../storage-unattended/README.md) is this starter
after that edit with whole worktrees kept on `review`,
[`../storage-unattended-all/`](../storage-unattended-all/README.md) is the same
with whole worktrees removed unattended too, and
[Going unattended](../../going-unattended.md) gives the commands.
