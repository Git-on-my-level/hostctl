# hostctl

Reclaims disk on agent machines without deleting work in progress.
Safe to leave unattended. macOS and Linux, one binary, [MIT](LICENSE).

<p align="center">
  <a href="docs/video/hostctl-launch-16x9.mp4"><img src="docs/video/hostctl-explainer.gif" alt="hostctl checks each worktree against five gates, keeps the four that still hold work, and reclaims the two that are safe" width="800"></a>
  <br>
  <sub><a href="docs/video/hostctl-launch-16x9.mp4">Watch the 50-second video with sound</a> · every verdict shown comes from a real run (<a href="docs/video/README.md">how it was made</a>)</sub>
</p>

Coding agents fill disks. Every task leaves a worktree, build output and caches
behind, and nobody is watching the machine when it runs out of space. The usual
fix is a cleaner that deletes whatever looks old. That works until it removes
the worktree an agent is still using, or a branch that was never pushed.

`hostctl` is the other half: the rules that decide what is safe to delete,
written down as data you can review, and checked again at the moment of
deletion. With the rules in place, cleanup can run on a timer on a laptop or a
headless build box and you do not have to be there.

It is for people who run coding agents on their own machines, and for people
who operate a fleet of them.

## What makes it safe

- **Nothing is deleted from a guess.** `plan` never changes the host. `apply`
  takes a saved plan, refuses one that is stale or was made for another host,
  and re-checks every target before it acts.
- **A worktree goes only when its work exists elsewhere.** Under the rules
  `storage init` writes, a linked git worktree is removed through
  `git worktree remove`, never forced, and only when it is clean, its `HEAD` is
  contained in a ref the remote advertises, and every ignored file in it is
  known generated output with no credential file beside it. A rules file can
  relax this only through a named opt-in you can see in the file. For example,
  `destroy.ignored_disposal` lets a scratch class discard ignored credential
  files and symlinks, and a judgment policy can admit a worktree that is not
  clean or not pushed. The starter uses no such opt-in
  ([storage options](docs/reference.md#storage-options)).
- **In-use directories are off limits.** At the moment of deletion `hostctl`
  always checks the directory for open files and live processes. A class that
  names a claims document in `active_claim` gets a second check: before
  planning and again before each removal, `hostctl` asks whether anything
  still claims the directory. The claim can come from whatever starts the
  work, through a small [published contract](docs/claims-authority-contract.md),
  or from `hostctl`'s own process observer on a machine with no orchestrator.
  The rules `storage init` writes turn that observer on for the two worktree
  classes, so the question is asked from the first run, and a missing or stale
  answer keeps every candidate in them. The observer cannot see a paused
  session with no local process, so for a whole worktree the person who signs
  the review sheet still answers whether it is in use.
- **It stops when it cannot tell.** An unreadable claims document, a process
  table it could not read in full, a prescription past its review date: each
  one stops cleanup of the affected class and says why. None is treated as
  "nobody is using it".
- **A person can stay in the loop.** A class marked `review` proposes nothing
  until someone signs off on the exact candidates. The sign-off is bound to
  the host, the rules and each directory's identity, and it expires after a day.
- **A file says "keep".** Put a file named `DISK_SPACE_KEEP` in a directory and
  the starter classes leave it, and everything under it, alone.

What it cannot see is written down too. The built-in process observer misses a
paused session with no local process (after a ten-minute grace period), work
done from another machine over a network mount, other users' processes, and
work that starts between its refresh and the removal. The check at the moment
of deletion has the same limit for other users' processes when `hostctl` runs
as an ordinary account. See the
[claims contract](docs/claims-authority-contract.md#the-built-in-process-publisher).

## Install

There are no published binaries yet. Build from a checkout with the Go
toolchain named in `go.mod` (on macOS, the Xcode command-line tools as well,
for Keychain support):

```text
git clone https://github.com/Git-on-my-level/hostctl.git
cd hostctl
go build -o hostctl ./cmd/hostctl
scripts/install.sh --binary ./hostctl
~/.local/bin/hostctl version
```

The installer copies the binary to `~/.local/bin` and creates the lock files
that keep two cleanups from running at once. `hostctl` never creates those
locks itself, so a binary copied into place by hand can plan but refuses to
apply. [The operator reference](docs/reference.md#building-and-installing-a-release)
covers release builds and the installer's options.

The examples below assume `~/.local/bin` is on your `PATH`, and they use `jq`
to pick fields out of the output.

## First run

A host does not need a config repository to start. Name an existing, empty
directory for the host's rules and the directories that hold your checkouts and
worktrees:

```text
mkdir -p ~/.config/hostctl
hostctl storage init --config ~/.config/hostctl --root ~/code --plan   # show the document
hostctl storage init --config ~/.config/hostctl --root ~/code          # write it
hostctl config lint --config ~/.config/hostctl
hostctl storage publish-claims --config ~/.config/hostctl              # what is in use right now
hostctl storage plan --config ~/.config/hostctl
```

`init` writes one file, `storage/ephemeral.json`, and never overwrites an
existing one. It is bound to this host and valid for 90 days. Its classes are
build output inside worktrees, whole linked worktrees, re-creatable tool caches
and, on macOS, Xcode DerivedData. Every class starts as `review` and no cleanup
is scheduled, so the first plan proposes nothing.

The two worktree classes read a claims document that `hostctl`'s process
observer writes. `publish-claims` writes it once, and it counts as fresh for
three minutes. While it is missing or stale, every candidate in those classes
is kept and `storage doctor` reports the publisher as not loaded. To keep it
fresh, install the publisher's timer. It is a LaunchAgent on macOS and a
systemd user timer on Linux, and with the starter rules it is the only unit
these commands install:

```text
C=~/.config/hostctl
hostctl supervisor plan --operation install --config $C | jq .result > install.json
hostctl supervisor apply --plan install.json --config $C
hostctl supervisor plan --operation enable --config $C | jq .result > enable.json
hostctl supervisor apply --plan enable.json --config $C
```

To act on a class, review it:

```text
hostctl storage review --class worktree-build-output --config $C | jq .result.acknowledgement > sheet.json
# In sheet.json: set "acknowledged": true on the candidates you approve,
# and "acknowledged_by" to your name.
hostctl storage plan --config $C --acknowledgement sheet.json | jq .result > plan.json
hostctl storage apply --plan plan.json --dry-run --config $C
hostctl storage apply --plan plan.json --config $C
```

Every command prints one JSON document. `--plan` and `--acknowledgement` take
the document inside `result`, which is why the example uses `jq`.

The example removes build output. Whole worktrees go the same way with
`--class linked-worktrees`: `storage apply` removes the worktrees you set to
`true` on the sheet and no others, through `git worktree remove`. The sheet is
good for one day, and each approved worktree is checked again at apply, so one
that has since gone dirty, unpushed or in use is kept.

See [SPEC §9.2](SPEC.md#92-starter-storage-prescription-storage-init) and
[the committed starter examples](docs/examples/storage-starter/).

### Going unattended

Leaving cleanup to a timer is a change to the rules file, made by you and
reviewable as a diff:

1. Decide what tells `hostctl` a directory is in use. The starter already uses
   `hostctl`'s own process observer
   ([what it sees](docs/claims-authority-contract.md#the-built-in-process-publisher)).
   If an orchestrator writes a claims document, name that document in each
   worktree class's `active_claim` instead.
2. Move the classes you trust from `"eligibility": "review"` to `"auto"`.
3. Add a `supervisor` member with a schedule, then run the four `supervisor`
   commands above again. They now install the cleanup timer beside the
   publisher's. Each step is a plan you apply. There is no daemon.

There are two complete examples of the result.
[One](docs/examples/storage-unattended/) moves build output and caches and
keeps whole worktrees on `review`, where none is removed.
[The other](docs/examples/storage-unattended-all/) also removes whole worktrees
unattended, and says when that is safe.
[Going unattended](docs/going-unattended.md) has the exact edits and commands.

Each run is bounded by the item and byte ceilings in the rules file, and
`hostctl storage doctor` reports when the host and the rules have drifted
apart. See [SPEC §12](SPEC.md#12-scheduling-and-self-management) and the
[agent host lifecycle guide](docs/agent-host-lifecycle.md).

## Policy is reviewable data

The rules are a JSON document, not a script. A class names where to look, how
old a candidate must be, and which shipped safety gates it must pass. This is
the starter's worktree class, trimmed:

```json
"linked-worktrees": {
  "eligibility": "review",
  "handler": "worktree_reclaim",
  "roots": [{"path": "/Users/you/code", "max_depth": 4}],
  "protect_markers": ["DISK_SPACE_KEEP"],
  "age": {"source": "recursive", "min_age_hours": 336},
  "vcs_synced": {"remote": "origin"},
  "destroy": {"scope": "worktree"}
}
```

Gates come from a closed list the binary ships. A rules file can only require
more of them together, and it can never name a program to run. So someone who
reads only the rules file can tell what may be deleted and why that is safe
([SPEC §10](SPEC.md#10-prescription-expressiveness)). Keep the file in a
private git repository and a change to cleanup policy becomes a pull request.

The rules also expire. `hostctl doctor` checks that the host matches the rules
and that the rules still match the host, so a policy that has quietly stopped
describing the machine is reported instead of trusted.

## Built for agents to call

`hostctl` has no prompts and no interactive mode. An agent can run it without
a wrapper:

- One line of JSON on stdout, with stable `code` values in `errors`,
  `warnings` and `next_actions`. Empty fields are left out; `--verbose`
  prints the complete envelope, and `--output text` prints plain lines.
- A failure is one short JSON line on stderr: `code`, `message`, `retryable`,
  `write_sent` and the `next` command to run. Stdout stays empty. If there is
  a result to go with the failure, such as doctor findings, it is the stderr
  line before.
- `status` lists what needs attention and counts the rest. `--all` lists
  everything.
- `next_actions` carries the exact `argv` of the sensible next command.
- Exit codes mean the same thing everywhere: `0` success, `1` usage error,
  `2` refused for safety with nothing done, `3` partial, `4` config or input
  that is absent, stale, malformed or written for another host, `5`
  operational failure.
- Every command declares its side effects in `side_effect_class`, so a caller
  knows before running it whether it can change the host.
- `hostctl explain --code CODE` describes any code. `hostctl schema` lists the
  JSON schemas the output conforms to.

```json
{"schema_version": "1.0", "command": "storage.plan", "ok": true,
 "side_effect_class": "read_only",
 "result": {"actions": [], "digest": "sha256:…"},
 "next_actions": [{"code": "next_storage_apply_dry_run",
   "details": {"argv": ["hostctl", "storage", "apply", "--plan",
     "<saved-plan.json>", "--dry-run", "--config", "/Users/you/.config/hostctl"]}}],
 "limits": {"limited": false}}
```

The envelope above is trimmed. [SPEC §8](SPEC.md#8-output-and-failure-contract)
is the full contract.

## A different job from a cleaner

[Mole](https://github.com/tw93/Mole) and CleanMyMac are cleaners: you run them,
they find caches and leftovers, and you decide. Claude Code sweeps its own old
sessions. Those are good at what they do, and `hostctl` does not replace them.

`hostctl` is the policy that lets cleanup run when you are not there. It
decides by evidence (is the work pushed, is anything using this directory)
instead of by age alone, and it refuses when the evidence is missing.

## More than storage

Storage is where most people start. The same contract covers the rest of what
makes a machine a usable agent host:

- `secrets`: where credentials live on a headed Mac or a headless box, checked
  without ever printing a value.
- `managed-files`: files the host must have, with `plan`, `apply` and `reverse`.
- `packages` and `services`: what must be installed and running, checked and
  reported.
- `workspace`: a ledger of which task owns which working directory.
- `supervisor`: the timers `hostctl` installs for itself, and nothing it did
  not derive.

One `hostctl doctor` answers whether this machine is fit for work, in the same
shape on a laptop and a server.

If you already use Nix or nix-darwin, keep it: it owns what is installed and
how it is configured. `hostctl` is for Macs and Linux boxes where you want the
machine's rules written down and checked without adopting Nix, and for the
part a declarative config does not cover, which is deciding at run time what
is safe to delete.

## With agentctl

[`agentctl`](https://github.com/Git-on-my-level/agentctl) owns what agent work
is running. `hostctl` owns what the machine is. Each builds and runs without
the other, and they share a shape: a typed CLI, behaviour in the binary, and a
machine's specifics in a separate reviewed config repository.

The claims document is the one place where an orchestrator decides what
`hostctl` may delete. `hostctl`'s own process observer looks once a minute, so
it cannot see work that starts between its last look and a removal. An orchestrator that records the start and release of work under
the lock cleanup holds closes that gap, which makes it the stronger answer on a
busy machine. The [claims contract](docs/claims-authority-contract.md) is all
an orchestrator has to implement. `agentctl` does not publish claims yet.

There is one other, optional connection. A class with a judgment policy can
have a model answer for the worktrees that host evidence cannot decide, and
`judgment.publisher.adapter: agentctl` makes `hostctl` run `agentctl` to reach
that model. The `host` adapter runs with no model and no `agentctl`
([judgment guide](docs/judgment-v1.md)).

`hostctl` does not orchestrate fleets and does not report on them. Its
structured output is what a fleet observer reads.

## Status

Storage reclaim runs on macOS (APFS) and Linux through the same gates; the two
differ only in how open files are found (`lsof` on macOS, `/proc` on Linux).
On both, an ordinary account checks the processes it is allowed to read and
root checks everyone's. A file held open inside a candidate by another user's
process, or by root's, is not seen unless `hostctl` runs as root. On Linux the
same goes for a few of your own processes that the kernel hides from you, such
as `systemd --user`, `ssh-agent` and sandboxed browser processes. Linux also reads the host id from
`/etc/machine-id`, which a container image may lack; `storage init` says so
when it is missing.
`secrets`, `managed-files`, `packages`, `services`, `workspace` and the derived
`supervisor` units are implemented. A recorded real-host comparison on Linux is
still owed (see [PLAN.md](PLAN.md)).

Not implemented, and named so the gap is not mistaken for a feature: external
secret brokering, secret deletion, package mutation, managed-files templating,
and system-scope supervisor installation.

## Read more

- [Operator reference](docs/reference.md): the main commands, config
  selection, release builds and the installer, and the less common storage
  options. `hostctl --help` lists every command; add `--help` to
  any command for its flags.
- [VISION.md](VISION.md): what this is for and where it is going.
- [SPEC.md](SPEC.md): the contract. [PLAN.md](PLAN.md): the order in which the
  contract gets earned.
- [Agent host lifecycle](docs/agent-host-lifecycle.md): setting up a host for
  agent work.

## Development

`make test-fast` runs the Go suite without its slowest tests, for a quick
answer while you work. `make check` runs the full suite with the linters, and
`make ci` adds the suite inside a Linux container. `make hooks` installs the
pre-push hook that runs them. [CONTRIBUTING.md](CONTRIBUTING.md) covers the
workflow for a change, and [SECURITY.md](SECURITY.md) how to report a
vulnerability.
