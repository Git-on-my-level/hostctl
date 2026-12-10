# Going unattended

This guide starts from a fresh `hostctl storage init` and ends with storage
cleanup running on a timer. It then shows how to remove the timer. Every
command prints a JSON envelope, and `jq` picks out the parts shown here.
Outputs are trimmed, with the home directory shortened to `~`.

The walk-through was run on macOS against a throwaway home directory.
`supervisor plan` was also run on Linux. `supervisor apply`, the step that
writes and loads units, was not run for this guide, because it changes the
machine's real launchd or systemd state. Its section says what to check instead
of showing output.

## 0. Install hostctl with the installer

```sh
scripts/install.sh --binary ./hostctl_v1.2.3_darwin_arm64
```

Give `--binary` the release file for your version, system and processor. The
name above is one example. A Linux build ends in `_linux_amd64`.

The installer puts `hostctl` in `~/.local/bin` and creates the runtime lock
files. `storage auto` uses the storage lock to serialise with everything else
that changes storage, and it never creates that lock itself. A binary copied
into place without the installer can plan, but it cannot apply:

```text
apply_lock_unavailable: open class lock ~/Library/Application Support/hostctl/runtime/locks/storage.lock:
class lock inode is absent; hostctl is not fully installed
```

Use the installed `~/.local/bin/hostctl` from here on. The scheduled units
record the path of the binary that derived them.

## 1. Write the starter rules

```sh
mkdir -p ~/hostctl-host
hostctl storage init --config ~/hostctl-host --root ~/code
```

`--root` is a directory that holds your git checkouts and linked worktrees.
Repeat the flag for each one. This writes `~/hostctl-host/storage/ephemeral.json`,
where every class is `eligibility: review` and nothing is scheduled. The
classes are described in
[`docs/examples/storage-starter`](examples/storage-starter/README.md).

There is nothing to schedule yet:

```text
$ hostctl supervisor plan --operation install --config ~/hostctl-host | jq -c '{ok, errors}'
{"ok":false,"errors":[{"code":"supervisor_unavailable","message":"supervisor artifacts could not be derived","details":{"error":"no supervisor schedule is prescribed"}}]}
```

## 2. Opt in

Opting in is an edit to the rules file, which you review like any other change.
[`docs/examples/storage-unattended`](examples/storage-unattended/README.md) shows
the result for an example home, and gives the reason for each class's setting.
The edit makes four changes:

- adds a `supervisor` schedule. There is no `previous_authority`, because this
  host has no other cleanup scheduler. If yours has one, name it there instead;
- adds the built-in claims publisher, covering the worktree roots;
- makes the two worktree classes read the publisher's claims through
  `active_claim`;
- moves build output, tool caches and Xcode DerivedData to `auto`. Whole
  linked worktrees stay on `review`.

This `jq` program makes those changes. Set `DOC` to an absolute path in a
directory only you can read. On Linux, use
`~/.local/state/hostctl/claims/hostctl-claims.json`.

```sh
C=~/hostctl-host/storage/ephemeral.json
DOC="$HOME/Library/Application Support/hostctl/claims/hostctl-claims.json"
jq --arg doc "$DOC" '
  .supervisor = {schedule: {hour: 4, minute: 15}}
| .claims_publisher = {document: $doc, coverage_roots: [.classes["linked-worktrees"].roots[].path]}
| .classes |= with_entries(if .key == "linked-worktrees" then . else
    (.value.eligibility = "auto" | .value.description |= sub(" Review only\\.$"; "")) end)
| .classes["linked-worktrees"].active_claim = {authority_id: "hostctl-processes", document: $doc}
| .classes["worktree-build-output"].active_claim = {authority_id: "hostctl-processes", document: $doc}
' "$C" > "$C.new" && mv "$C.new" "$C"
```

To keep another class on `review`, leave its eligibility alone.

```text
$ hostctl config lint --config ~/hostctl-host | jq -c '{ok, classes: [.result.classes[] | {name, eligibility}]}'
{"ok":true,"classes":[{"name":"linked-worktrees","eligibility":"review"},{"name":"tool-caches","eligibility":"auto"},{"name":"worktree-build-output","eligibility":"auto"},{"name":"xcode-derived-data","eligibility":"auto"}]}
```

### Whole worktrees

`linked-worktrees` stays on `review`, so a timer run proposes none of them and
no worktree is removed. `hostctl storage review --class linked-worktrees` shows
which ones pass every gate, but a signed sheet does not remove them:
`storage apply` refuses the plan (`plan_worktree_destroy_unsupported`), because
this class has no judgment policy. The timer removes them once the class is
`auto`.

A removed worktree can be checked out again, because every commit it held is on
`origin`. But a paused agent session that comes back to a missing directory has
lost its place, and the built-in observer cannot see a paused session
([What the observer cannot see](#what-the-observer-cannot-see)).

Promote the class when something stronger than the observer tells `hostctl`
what is in use, such as an orchestrator that publishes claims when work starts
and stops, or when 14 idle days is enough for how you work. Lint refuses `auto`
on `linked-worktrees` without `active_claim`, which the edit above already
added:

```sh
jq '.classes["linked-worktrees"] |= (.eligibility = "auto" | .description |= sub(" Review only\\.$"; ""))' \
  "$C" > "$C.new" && mv "$C.new" "$C"
```

## 3. Publish claims once by hand

```text
$ hostctl storage publish-claims --config ~/hostctl-host | jq -c '{ok, result: (.result | {published, ttl_seconds, coverage_roots, claims, observation}), warnings: [.warnings[].code]}'
{"ok":true,"result":{"published":true,"ttl_seconds":180,"coverage_roots":["~/code"],"claims":[],"observation":{"listed":1364,"inspected":1003,"exited":7,"not_visible":354}},"warnings":["claims_processes_not_visible"]}
```

`claims_processes_not_visible` counts processes that belong to other users,
mostly system daemons on a desktop. The observer cannot see into them (see
[What the observer cannot see](#what-the-observer-cannot-see)). The timer will
run this command every minute. Running it by hand now means the next step
reads a fresh document.

## 4. See what a run would do, then run once

`storage plan` is read-only. It shows what `auto` classes would reclaim now:

```text
$ hostctl storage plan --config ~/hostctl-host | jq -c '.result | {actions: [.actions[] | {class, path}], tool_caches: .class_counts["tool-caches"]}'
{"actions":[{"class":"tool-caches","path":"~/Library/Caches/go-build"}],"tool_caches":{"matched_candidates":1,"eligible_candidates":1,"planned_candidates":1,"planned_actions":1,"vanished_candidates":0,"truncated":false,"truncation_reasons":[]}}
```

(The sandbox had one `go-build` cache last modified 70 days earlier.) Then run
exactly what the timer will run:

```text
$ hostctl storage auto --config ~/hostctl-host | jq -c '{ok, summary: .result.summary, actions: [.result.actions[] | {path, result}]}'
{"ok":true,"summary":{"applied":1,"already_absent":0,"skipped_gate":0,"skipped_in_use":0,"uncertain":0,"failed":0,"measured_reclaimed_bytes":1048576,...},"actions":[{"path":"~/Library/Caches/go-build","result":"applied"}]}
```

The starter sets no `headroom.target_free_gib` or `goal_free_gib`, so every run
reclaims everything eligible, up to `automatic.max_items` (500) and
`automatic.max_bytes_gib` (100), however much space is free. The run above
reclaimed with 726 GiB free. To clean only when space runs low, set a goal
(SPEC, "Resumable unattended reclaim, cleanup goal and target headroom").

## 5. Install and enable the timer

Each `supervisor` operation is two steps. `supervisor plan` derives the exact
unit files, and `supervisor apply --plan FILE` carries them out only if they
still match. `apply` takes the plan document in the envelope's `result`, not
the whole envelope:

```sh
hostctl supervisor plan --operation install --config ~/hostctl-host | jq .result > install.json
hostctl supervisor apply --plan install.json --config ~/hostctl-host
hostctl supervisor plan --operation enable --config ~/hostctl-host | jq .result > enable.json
hostctl supervisor apply --plan enable.json --config ~/hostctl-host
```

The install plan names two units and no incumbent:

```text
$ hostctl supervisor plan --operation install --config ~/hostctl-host | jq -c '.result | {operation, adapter, incumbent, artifacts: [.artifacts[] | {name, path}]}'
{"operation":"install","adapter":"supervisor/launchd-user","incumbent":{"unit":"","path":""},"artifacts":[{"name":"dev.hostctl.storage-auto","path":"~/Library/LaunchAgents/dev.hostctl.storage-auto.plist"},{"name":"dev.hostctl.storage-claims","path":"~/Library/LaunchAgents/dev.hostctl.storage-claims.plist"}]}
```

`dev.hostctl.storage-auto` runs `~/.local/bin/hostctl --config ~/hostctl-host storage auto`
daily at 04:15. `dev.hostctl.storage-claims` runs `storage publish-claims` every
minute, starting when it loads. On Linux the same plan derives
`hostctl-storage-auto.service` and `.timer` and `hostctl-storage-claims.service`
and `.timer` under `~/.config/systemd/user/`, with adapter
`supervisor/systemd-user`.

`cutover` and `reverse` exist for hosts that are taking over from another
scheduler. Without a `previous_authority` they are refused:

```text
$ hostctl supervisor plan --operation cutover --config ~/hostctl-host | jq -c .errors
[{"code":"supervisor_operation_invalid","message":"operation \"cutover\" needs supervisor.previous_authority; this prescription names no previous scheduler, so install and enable are the whole path","details":{}}]
```

After `enable`, each unit in the apply result's `units` should report
`bootstrapped` (launchd), `enabled` (systemd) or `already_enabled`. Then run
`storage doctor`.

## 6. Check it

```sh
hostctl storage doctor --config ~/hostctl-host
```

Before the units are installed, doctor fails, and that is expected. After the
manual run in step 4, these are the critical findings:

```text
$ hostctl storage doctor --config ~/hostctl-host | jq -c '.result.findings[] | select(.severity == "critical") | {code, severity}'
{"code":"claims_publisher_unit_not_loaded","severity":"critical"}
{"code":"supervisor_unit_drift","severity":"critical"}
```

Both should clear once the units are installed and enabled. If more than three
minutes (the claims TTL) have passed since step 3, doctor also reports
`claims_publisher_not_fresh` and one `active_claim_document_stale` per worktree
class until the publisher unit's first run. Without the manual
run, doctor also reports `storage_maintenance_unhealthy` until `storage auto`
has completed once. To start the scheduled unit now instead of waiting for
04:15, use the `run` operation (`supervisor plan --operation run`, then
`apply`). Keep running
doctor occasionally, or from your own monitoring. It is how a stale claims
document, a unit that failed to load, or a run that reclaimed nothing for a
long time becomes visible.

The rules expire. `valid_until` is 90 days after `storage init`. After that
date the prescription is stale and unattended runs refuse until a person
reviews the rules and moves the date. The `allow_no_matches` exceptions expire
at the same time. Replace them with `min_discovered_items` floors once plans
show what is normal for your host.

## 7. Back out

Disable first, then remove. `remove` refuses while a unit is still loaded.

```sh
hostctl supervisor plan --operation disable --config ~/hostctl-host | jq .result > disable.json
hostctl supervisor apply --plan disable.json --config ~/hostctl-host
hostctl supervisor plan --operation remove --config ~/hostctl-host | jq .result > remove.json
hostctl supervisor apply --plan remove.json --config ~/hostctl-host
```

The `disable` and `remove` plans name the same two units as `install`.
`remove` deletes a unit file only if it carries hostctl's derived-unit marker,
and it never touches any other unit.

Removing the units stops the timer, but the rules still say `auto`, so a manual
`storage auto` would still act. Doctor will also keep reporting the missing
publisher unit while `claims_publisher` is prescribed. To return to the starter
behaviour completely, reverse the edit:

```sh
jq 'del(.supervisor, .claims_publisher)
  | .classes |= with_entries(.value.eligibility = "review" | del(.value.active_claim))' \
  "$C" > "$C.new" && mv "$C.new" "$C"
```

After that, `config lint` passes and `storage doctor` reports no critical
findings. The claims document and its `.observed` sidecar remain in `DOC`'s
directory. Delete them by hand if you want them gone.

## What the observer cannot see

The built-in publisher reports processes it can see on this machine, and
nothing else. It does not see:

- a paused agent session that has no local process, once `linger_seconds`
  (600 by default) has passed;
- work driven over a network mount from another machine;
- other users' processes when hostctl runs unprivileged, and processes hidden
  by `hidepid` or in another PID namespace;
- a file held open with no working directory in the tree (only the open-handle
  check at deletion sees it, and only for processes hostctl is permitted to
  read);
- work that starts between the last refresh and apply's own process check.

The full list and the reasons are in
[the claims contract](claims-authority-contract.md#the-built-in-process-publisher).
In the example rules, the age gate is what protects a paused session's build
output: nothing inside it changed for 7 days. Whole worktrees stay on `review`
for the same reason. If you promote them, 14 idle days is the protection, and a
linked worktree is removed only when every commit it holds is already on
`origin`.

An orchestrator that publishes claims when work starts and stops, rather than
being sampled once a minute, is the stronger answer. If your agents run under
one, have it publish a `claims-v1` document (same contract) and point
`active_claim` at that document instead of the built-in one.
