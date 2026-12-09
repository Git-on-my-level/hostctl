# Judgment-v1 enrollment and operation

Add this data-only member to an existing auto `worktree_reclaim` class whose
`destroy.scope` is `worktree` and `age.source` is `self`:

```json
"judgment": {
  "authority_id": "reclaim-judgment-v1",
  "document": "/var/lib/hostctl/reclaim-judgment.json",
  "policy": "policies/reclaim.md",
  "max_items": 20,
  "max_age_seconds": 21600
}
```

Use a document location writable by the enrolled operator, outside candidate
roots and the config checkout. Its parent directory must already exist. Give
each class a distinct document. Policy paths are relative to the config-source
Git checkout, not a selected host subdirectory. The policy must be a bounded
regular Markdown file without symlink traversal inside the canonical checkout.
The checkout root is resolved first so platform path aliases do not invalidate
an ordinary policy file. Commit policy and prescription
through the host's normal config authority. Policy prose is never gate syntax.
Existing `active_claim` remains mandatory for auto worktrees; a process-cwd
publisher does not acquire coordination semantics.

Run `hostctl storage judge --config /path/to/config-source`, or add `--class`
to select one auto class. `judgment.publisher.adapter` chooses who answers the
candidates host evidence cannot decide, and every choice is optional tooling:

- `agentctl` — any harness and model the agent supervisor
  ([agentctl](https://github.com/Git-on-my-level/agentctl)) resolves from a
  reviewed `selector`, always read-only (SPEC §11.5);
- `host` — no model at all: those candidates are published as host `retain`
  verdicts and kept; nothing needs to be installed;
- `omp` — the legacy adapter, and the default when `publisher` is omitted.

A class whose adapter is not installed still validates and still publishes host
verdicts; `storage doctor` names the missing adapter and the alternatives. The
rest of this paragraph describes the legacy adapter: the `omp` executable on PATH,
invoked with `-p --mode json --model zai/glm-5.3-flash --auto-approve`.
Tools, session persistence, extensions, skills, rules and repository prewalk are
disabled for this one-shot. Hostctl has no model client, agent loop, or API key.
`omp` must already be authenticated for `zai` on the host (auth-broker / omp
config). Hostctl never reads `~/.hermes/auth.json` and never writes credentials
into units. The publisher's assistant `message_start` JSON metadata must attest
provider `zai`, model `glm-5.3-flash`, and normal completion. Prompt echoes do
not attest a model.
Model mismatch invalidates previous admissions with an empty failure document.

The prompt includes bounded local evidence and the policy bytes and digest.
One fetch of the prescribed remote per unique common Git directory precedes
remote-ref containment
checks. Reclaim citations must exactly match observations collected by hostctl;
the model cannot invent a remote ref. Remote preservation and completion are
separate facts: a topic branch still on the prescribed remote does not prove
its task finished.
The judge reads the prescribed remote's live symbolic default branch and exact tip. HEAD
ancestry in that tip proves completion. For prescribed GitHub remotes whose
HEAD is absent
from that history, the installed authenticated `gh` reads bounded pull-request
metadata. A squash/rebase completion needs a closed, merged request whose head
equals or contains the candidate HEAD by native ancestry, a live advertisement
by the prescribed remote of that original request head,
and the merge commit contained in the live default tip. Open requests whose
head contains the candidate veto this proof; closed unmerged requests, unrelated
or newer local commits, missing PR refs, and failed reads remain protected.
A full 100-request
page is visibly incomplete, never silently treated as no requests. Enterprise
and other remote hosts have no PR adapter and topic-only work remains unresolved.
No raw file contents or recursive build sizes enter the evidence. HEAD, status,
directory inode and mtime bind admission together with a versioned digest of
Git-reported dirty file bytes and the raw index. Same-status file edits and
changes to staged bytes therefore invalidate an earlier verdict. The two
descriptor captures must agree without symlink traversal or filesystem races.
Reads are bounded to 30 seconds, 4 MiB per metadata read or index, 64 MiB
aggregate index/file bytes and 20000 dirty paths. Links, nonregular files and
dirty submodules encountered in those paths, split indexes and hidden index
flags visibly withhold admission. Status disables filesystem monitors and
repository filters and uses full native stat checks; file hashes use raw bytes
without external diff or text conversion helpers. Clean trees do not cause a
recursive walk: Git-omitted special or ignored entries still depend on the final
filesystem safety gate. The digest version invalidates older bindings. A digest
does not prove that dirty bytes were uploaded or salvaged; never interpret the
model's reason as that proof.

Most candidates never reach the model. Host evidence retains every tree with
unresolved completion, marks incomplete evidence uncertain, and reclaims a
spotless tree with concluded work and verified remote preservation. Unresolved
completion is an outstanding evidence category, not proof of real work in
progress. The class prescription can extend the host decisions mechanically:
untracked paths matching `destroy.ignorable_untracked` are known artifacts
rather than unique work, and a clean unresolved tree that no advertised remote
ref preserves, idle past `destroy.unique_work_salvage_after_hours` on a class
with patch salvage, is reclaimable because removal preserves its unique
commits and local content in a verified bundle first, then retains the
complete registered worktree under `worktree/`. Reclaim frees the active path,
not disk space; a last recapture cannot exclude noncooperating writers.
Rewritten-history completion requires exact live tip-tree equality, and merged
PR evidence also requires the exact local head. Apply repeats that live proof. That branch never fires
without a salvage prescription: unique work is never dropped without a
salvage artifact. Only trees with completion and the prescribed remote
evidence and local changes are judged by the model, and a model outage stops
those alone
(`model_failure` in the document, `judgment_publisher_unavailable` in doctor).

When upgrading from preservation-only judgments, change the enrolled policy
bytes before re-enabling automatic cleanup. Its digest invalidates old carried
admissions, so an earlier remote-backed open branch cannot keep admission under
the strengthened completion requirement.

The default model batch is at most 20 candidates per class and never more
than 200; host-decided verdicts never consume a model slot. The evidence pass
scales with the backlog: the rotating window grows from its 150-candidate
floor to the whole backlog up to 600, collected by a small worker pool inside
the run deadline, so a large stale backlog is swept by mechanical decisions
in ticks rather than weeks. Result and envelope report
limits, and a cursor rotates the next fresh tick past the previous batch. Slots
go only where a verdict can be used: a tree too young to pass the age gate before
a verdict issued now would expire is skipped (`deferred_young`). A tree already
holding an unexpired reclaim verdict whose state binding still matches is not
re-judged. Each publication carries all fresh decisions for still-discovered, unchanged
trees forward, including retain and uncertain diagnostics. This keeps
coverage visible across rotating batches without treating retention as actual
work in progress. Only reclaim skips re-judging. Each decision keeps its
original `judged_at` (`carried`), so admissions accumulate across
batches instead of being replaced every tick. Each verdict expires at its own
`judged_at` plus the lesser of six hours and `max_age_seconds`, so carrying never
renews lifetime. The document itself expires on the same bound. Read errors, expiry, policy changes and
model mismatch withhold admission. A failed model run writes no new model
reclaim; host decisions and carried previously attested decisions retain their
original lifetime. Model substitution drops carried model decisions.

Use `hostctl supervisor plan --operation install`, save its plan through the
normal operator workflow, then `hostctl supervisor apply --plan PATH`. Repeat
for `--operation enable`. The derived judge unit invokes only hostctl and runs
every twenty minutes. The judge unit PATH includes `~/.bun/bin` and `~/.local/bin`
so `omp` resolves without extra env. Do not put API keys in unit files. On
systemd, use the host's environment/service-manager facilities; on
launchd, use the enrolled user domain. This change installs no
units by itself. System-domain administrative installation remains unavailable
where the existing adapter reports that limitation; headless Linux also retains
its current worktree-apply capability limits rather than claiming Darwin parity.

`hostctl storage doctor` reports missing/stale/invalid documents, publisher/model
failures, absent or unloaded units, and waiting candidates with no fresh verdicts.
A fresh successful document is the runtime proof of model usability; merely
finding `omp` and an environment variable is insufficient. Follow the returned
judge and supervisor actions. Provider credentials never appear in documents,
plans, envelopes, or logs produced by hostctl.
