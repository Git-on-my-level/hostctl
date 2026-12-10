# Unattended storage prescription, whole worktrees included

This is the [starter](../storage-starter/README.md) after its owner opts in to
cleanup on a timer for all four classes. It differs from
[`../storage-unattended/`](../storage-unattended/README.md) in one place:
`linked-worktrees` is `auto` here and `review` there. Read that example first.
Its README gives the reason for every other setting, and those reasons apply
here unchanged.

- `darwin/storage/ephemeral.json`: home `/Users/example`, worktree root
  `/Users/example/code`.
- `linux/storage/ephemeral.json`: home `/home/example`, worktree root
  `/home/example/code`.

## What the timer removes here that it does not remove there

A whole linked worktree, when all of these hold at the moment of removal:

- nothing inside it has changed for 14 days;
- it is clean, which also means no paused rebase, merge, cherry-pick or bisect
  (SPEC §11.1);
- it holds no ignored content that exists nowhere else;
- its `HEAD` is contained in a ref that `origin` advertises at apply time;
- a fresh claims document covers it and does not claim it;
- no process has it open or is working inside it.

It is removed with `git worktree remove`, never forced. Every commit it held is
already on `origin`, so the checkout can be made again.

## When this is safe, and when it is not

What is lost is the directory, and with it the place a paused agent session
expects to come back to. The built-in observer cannot see a paused session that
has no local process ([What the observer does not
see](../storage-unattended/README.md#what-the-observer-does-not-see)). The only
thing protecting such a session here is the 14-day age gate.

Use this example when one of these is true:

- An orchestrator publishes claims when work starts and stops, and the
  worktree classes name its document in `active_claim` instead of the built-in
  one. Then a paused session is still claimed.
- Nothing on the host pauses for two weeks and expects its worktree to still be
  there. If your sessions can, raise `age.min_age_hours` on `linked-worktrees`
  to longer than they pause, or keep the class on `review`.

Keep whole worktrees on `review` when neither is true. That is the other
example.

## Kept truthful by tests

The same tests as [`../storage-unattended/`](../storage-unattended/README.md#kept-truthful-by-tests)
cover both directories. `TestUnattendedExamplesMatchStarterOptIn` re-renders
the starter and applies this opt-in, `TestUnattendedExamplesLintClean` lints
both roots, `TestUnattendedExampleOptIn` pins which classes are `auto`, and
`TestUnattendedExamplesDeriveInstallPlans` derives the install plan from each
file.

Like the starter, each directory is a valid host root for
`hostctl config lint --config DIR`, but it is not a ready prescription for your
machine, because its `host_id` names no real host.
