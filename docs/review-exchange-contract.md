# Answering retained-recovery reviews through files

Status: the consumer side is normative in `SPEC.md` §11.6
(`hostctl-review-exchange/1`) and implemented in `internal/recovery`. This
document is the other half: everything a decider needs to answer hostctl's
questions about retained recoveries, without reading hostctl source and
without installing any particular tool.

## What is being asked

When judged salvage moves a worktree that held unique work into the salvage
root, hostctl keeps it whole until someone decides. A class that prescribes
`destroy.recovery_review` asks, for each such recovery: **Reclaim** (remove the
worktree; its branch, salvage patches and manifest stay) or **Keep** (change
nothing; you are asked again only if the worktree changes).

hostctl decides safety, not value. It never answers these questions itself. A
person, a script or a model does; hostctl makes the answer safe to act on.

## 1. Prescribe the exchange

In the host's storage prescription, on a judged whole-worktree class with patch
salvage:

```json
"recovery_review": {
  "authority_id": "exchange",
  "exchange_dir": "/srv/work/review-exchange",
  "document": "/srv/work/state/recovery-review.json",
  "regenerable_names": ["node_modules", ".venv", "target"]
}
```

`exchange_dir` must be a canonical absolute directory outside the salvage root.
`document` is hostctl's own record and must lie outside `exchange_dir`.
`max_items`, `decision_max_age_hours` and `compact_after_hours` work as for any
review authority (SPEC §11.6). A complete prescription is in
[`examples/review-exchange/storage-class.json`](examples/review-exchange/storage-class.json);
it also uses `judgment.publisher.adapter: host`, so the whole flow needs no
model and no tool.

## 2. Read the asks

Each `hostctl storage judge` run writes `<exchange_dir>/asks.json`
(`hostctl-review-asks/1`; schema `review-exchange-asks` in `hostctl schema`),
mode 0600, replacing it atomically. Example:
[`examples/review-exchange/asks.json`](examples/review-exchange/asks.json).

| Field | Meaning |
| --- | --- |
| `asks[].ask_id` | what your answer must quote, exactly |
| `asks[].recovery` | the retained worktree being asked about |
| `asks[].branch`, `head` | where its commits stay after a reclaim |
| `asks[].title`, `body` | the question as Markdown, including every ignored path a reclaim would delete |
| `asks[].recommend` | hostctl's recommendation: `Reclaim` when a reclaim loses nothing the branch and bundle keep |
| `options` | always `["Reclaim", "Keep"]` |

There is one open ask per recovery. If the worktree changes, its ask is
replaced by a new one with a new `ask_id`, and an answer to the old id no
longer applies to anything.

## 3. Write the answers

Write `<exchange_dir>/answers.json` (`hostctl-review-answers/1`; schema
`review-exchange-answers`):

```json
{
  "schema": "hostctl-review-answers/1",
  "answers": [
    {
      "ask_id": "exchange:4f1c2a9e0b7d4c3e8a6f5b2d1c0e9f87",
      "outcome": "answered",
      "answer": "Reclaim",
      "responder": "operator",
      "answered_at": "2026-12-09T15:30:00Z"
    }
  ]
}
```

| Field | Rule |
| --- | --- |
| `schema` | exactly `hostctl-review-answers/1` |
| `answers` | required, even when empty; at most 5000; no `ask_id` twice |
| `ask_id` | copied from `asks.json` |
| `outcome` | `answered`, with a non-blank `answer`; or `closed` (you decline to decide), with no `answer` |
| `answer` | `Reclaim` or `Keep`, ignoring case and surrounding space. Anything else is recorded as *unclear* and authorises nothing |
| `responder` | who decided; non-blank, and never `hostctl` (the asker cannot answer itself) |
| `answered_at` | UTC RFC 3339, ending in `Z`, not in the future |

The file must be a regular file (not a symlink) owned by the user hostctl runs
as, with no group or other permission bits (`chmod 600`), and at most 1 MiB.
Write it to a temporary file in the same directory and `rename(2)` it into
place, so hostctl never reads half a document. Keep earlier answers in the
list or drop them; an answer to an ask that is no longer open is ignored.

A shell decider, as an illustration:

```sh
cd /srv/work/review-exchange
jq '{schema: "hostctl-review-answers/1",
     answers: [.asks[] | {ask_id, outcome: "answered", answer: "Keep",
                          responder: "operator",
                          answered_at: (now | todate)}]}' asks.json > .answers.tmp
chmod 600 .answers.tmp && mv .answers.tmp answers.json
```

## 4. What hostctl does with it

The next `storage judge` run reads `answers.json` once. For each open ask:

- **No file, or no entry for the ask** — pending. You have not answered yet.
- **Answered Reclaim or Keep** — recorded in hostctl's review document with
  your responder and time.
- **Closed, or any other answer text** — recorded; it authorises nothing and
  stands until the worktree changes.
- **The file is unreadable, not owner-only, a symlink, too large, malformed,
  carries unknown fields, or breaks any rule above** — nothing in it is used.
  The run reports `recovery_review_incomplete` and is `limited`. A bad file is
  never read as "no answers".

A recorded **Reclaim** authorises removal only while it is attributable (your
responder, not the asker), bound (the worktree's device, inode and state digest
are unchanged since the ask) and fresh (younger than `decision_max_age_hours`,
24 by default). Apply re-derives all of it from live state immediately before
acting. The judge result names the authority and its assurance:
`authority_assurance: self_declared_responder_file_owner` — anyone who can
write `answers.json` as the hostctl user can answer, and `responder` is what
they declare. Protect the directory accordingly.

## Optional: the anx integration

`authority_id: anx`, with `workspace` and `subject_ref`, files the same
questions through the anx decision service instead, which records the
responder itself (`authority_recorded_responder`). It needs the `anx` CLI on
`PATH` or in `~/.local/bin`; without it, judge still runs, decides nothing and
reports `recovery_review_incomplete` with an `authority_unavailable` detail
that points here.
