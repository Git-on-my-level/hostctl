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
to select one auto class. The publisher is the existing `omp` executable on PATH,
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
One origin fetch per unique common Git directory precedes remote-ref containment
checks. Reclaim citations must exactly match observations collected by hostctl;
the model cannot invent a remote ref. This implementation uses origin containment
and does not yet query merged PRs, so squashed work whose original HEAD is absent
from origin stays retained. No raw file contents or recursive build sizes enter
the evidence. HEAD, status, directory inode and mtime bind admission; this binding
is not a content hash or a proof that dirty file bytes were uploaded. That is why
non-force Git removal is retained and dirty trees can remain eligible but fail
removal. Never interpret the model's reason as proof of uploaded dirty content.

Most candidates never reach the model. Host evidence retains every tree with
no origin citation, marks incomplete evidence uncertain, and reclaims a
spotless tree whose HEAD origin contains. Only trees with origin evidence and
local changes are judged by the model, and a model outage stops those alone
(`model_failure` in the document, `judgment_publisher_unavailable` in doctor).

The default model batch is at most 20 candidates per class. Result and envelope report
limits, and a cursor rotates the next fresh tick past the previous batch. Slots
go only where a verdict can be used: a tree too young to pass the age gate before
a verdict issued now would expire is skipped (`deferred_young`). A tree already
holding an unexpired reclaim verdict whose state binding still matches is not
re-judged. Each successful publication carries such verdicts forward unchanged,
keeping their original `judged_at` (`carried`), so admissions accumulate across
batches instead of being replaced every tick. Each verdict expires at its own
`judged_at` plus the lesser of six hours and `max_age_seconds`, so carrying never
renews lifetime. The document itself expires on the same bound. Read errors, expiry, policy changes and
model mismatch withhold admission. A failed publisher never writes reclaim;
some refusals preserve a still-fresh prior document until its original expiry.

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
