# Design: bounded progress for unattended storage cleanup

## Problem

Storage discovery can evaluate a large eligible set correctly while the safe,
literal action projection does not fit one run. Applying that projection would
apply an incomplete plan. Refusing forever is also a silent liveness failure:
scheduled cleanup repeatedly finds reclaimable data and reclaims none of it.

## Contract

`storage auto` may promote only a whole-candidate prefix into a separately
digested bounded-progress batch. The source projection remains explicitly
recorded as truncated. The promoted artifact is complete for the candidates it
selects, reports the exact deferred backlog, and is accepted only by the same
locked in-process invocation. A saved plan file cannot acquire this authority.

Selection is deterministic: storage class name, then resolved candidate path.
Budgets remain per class. Candidate expansions are contiguous and atomic. An
oversized candidate, vanished root, incomplete evaluation, retained-candidate
sub-action, arithmetic ambiguity, or zero-progress prefix refuses promotion.

No cursor or progress database is introduced. Each run recomputes from live
state and the config repo remains the sole desired-state authority. The batch
records selected and deferred counts and apparent bytes, stop reasons, and that
the next run recomputes without a cursor.

## Worktree boundary

Whole linked worktrees use the same batching contract with a stricter
apply-time conjunction. The candidate must still be registered, clean, remotely
contained, unclaimed, and old enough. Open handles are checked over both the
working tree and its private administrative directory. Ignored dependency
trees remain name-scanned for credential markers.

Administrative actions are authorised only for a destroy-scoped worktree class
and only inside the live registration's exact administrative root. The live
root must equal the terminal root in the frozen expansion. Tree removal remains
first; a crash before deregistration leaves a benign, visible stale registry
entry rather than an unregistered working tree.

## Verification checklist

- [x] Source truncation remains digest-bound in the promoted artifact.
- [x] Saved plan files cannot claim in-process authority.
- [x] Candidate groups are complete, contiguous, ordered, and non-overlapping.
- [x] Permanently oversized candidates refuse promotion.
- [x] Deferred accounting is candidate-root based, not descendant based.
- [x] Worktree administrative paths bind to the exact live registration root.
- [x] Dirty worktrees and open tree or administrative handles fail closed.
- [x] Opaque dependency directories are scanned for credential marker names.
- [x] Real-host auto run removes complete candidates and leaves a visible,
  explicitly limited backlog; skipped candidates retain local ignored evidence.
- [ ] Headed macOS and headless Linux CI are both green.
