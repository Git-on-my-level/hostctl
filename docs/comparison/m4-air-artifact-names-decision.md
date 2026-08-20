# m4-air `artifact_names` — the evidence, and why I stopped short of the fix

Follow-up to `m4-air-m1-findings.md`, which found that the `worktree-artifacts`
prescription declares three artifact names (`.build`, `node_modules`,
`.dart_tool`) where the incumbent tier-1 reaper matches six, and is therefore
blind to `/Volumes/scratch/worktrees/omi/proactivity-mechanics/desktop/macos/build`.

The obvious repair is to add `build`, `DerivedData` and `Pods`. I tested that
against a scratch copy of the prescription rather than the config repo, and it
does not work — for a good reason.

## hostctl refuses the naive widening

```
config_not_ready / config_artifact_sentinel_unmapped
  class worktree-artifacts artifact name build has no parent-file rule in
  required sentinel manifest
  /classes/worktree-artifacts/handler_parameters/discovery/artifact_names/3
```

…and the same for `DerivedData` and `Pods`. The class sets
`require_sentinels: ["ignored", "untracked", "manifest"]`, and the `manifest`
sentinel is a `parent_has_file` rule keyed by candidate name. Every declared
artifact name must say what file, sitting beside it, proves the directory is
regenerable output. `.build` requires `Package.swift`; `.dart_tool` requires
`pubspec.yaml`; `node_modules` requires `package.json` plus one of five
lockfiles.

So the config source stays `malformed` and every command that needs prescription
agreement fails closed. Nothing silently widened. This is the safety property
working exactly where it should: a bare directory name is not a licence to
delete, and `build` is the most dangerous of the three to take on trust, because
plenty of projects keep a hand-written `build` directory in source control.

## What the missed directory actually looks like

```
/Volumes/scratch/worktrees/omi/proactivity-mechanics/desktop/macos/build/
    omi-qa-buckets-dest.app
```

It is genuinely build output — a compiled `.app` bundle — and it is genuinely
git-ignored (`desktop/macos/.gitignore:3: build/`), so the `ignored` sentinel
would pass.

The problem is the `manifest` sentinel. Its parent directory `desktop/macos/`
contains no conventional build-system file at all: no `package.json`, no
`Cargo.toml`, no `CMakeLists.txt`, no `pubspec.yaml`, no `Package.swift`, no
`*.xcodeproj`. It has `AGENTS.md`, `README.md`, `run.sh`, `test.sh`, `.github/`,
`docs/`, `scripts/`, `tests/`. A sweep of the whole worktree root found exactly
one `build` directory, and it is this one — so there is no second example to
generalise a rule from.

## Why I did not pick a rule

Choosing what proves a `build` directory regenerable on this host is a judgment
about your build layout, made against a desired-state store, with a blast radius
of recursive deletion. The candidates I can see are all unsatisfying: keying on
`run.sh`/`test.sh` is coincidental rather than causal, and dropping `manifest`
from `require_sentinels` for this class would remove the gate for
`node_modules` and `.dart_tool` too.

There is also a live question underneath it: whether `build` should be an
artifact *name* at all here, or whether this directory is better covered by a
rule keyed on the `.app` bundle it contains.

That is your call, and hostctl is currently refusing rather than guessing, which
is the state I would rather leave it in overnight than a config repo edited on a
hunch.

## What is true regardless

Nothing is at risk today. Both sides find zero *eligible* candidates for this
class, apply is not implemented, and the class's coverage floor of 1 is
satisfied by the nine directories hostctl does find — which is exactly why this
gap is invisible without a comparison run. The incumbent's own history is the
argument for closing it: it abandoned an exact-path allowlist because macOS
build output moved to `desktop/macos/build` and its matching silently decayed to
2 of 76.
