# Incumbent responsibility inventory

This is the class-by-class migration ledger for the headed macOS reference
host. It records responsibilities, not a promise that an incumbent command maps
one-for-one to a hostctl command. The incumbent stays installed and
re-enableable until each acting-authority window and its reversal have been
recorded.

The per-host configuration repository remains the desired-state authority.
Existing prescriptions do not become hostctl-compatible merely because hostctl
can read that repository: each responsibility needs a typed portable class and
the class's own schema, comparison, plan, dry run, mutation, and reversal.

## Migration ledger

| Responsibility | Present authority | Destination | Current disposition | Cutover evidence still required |
|---|---|---|---|---|
| Storage status, bounded artifact reclaim, and scheduled storage tick | hostctl with the incumbent cleanup unit preserved disabled | `storage` plus hostctl-owned supervisor unit | Acting authority on the reference host; two real ticks and a live reverse/forward cycle are recorded. Whole-worktree reclaim remains outside the shipped schema | Observe one honestly eligible reclaim and its measured effect; implement and compare storage schema v3 before whole-worktree cutover |
| Secret name inventory, presence, and read-and-discard verification | hostctl | `secrets` | Recorded read comparison complete | Keep regression comparison and audit gates green |
| Secret create and overwrite | incumbent for normal operations; hostctl candidate graduated in code | `secrets set`, attended only | Headed implementation and disposable direct roundtrip passed; headless file roundtrip and sealed refusal recorded | One attended recorded comparison run, followed by an exercised class reversal |
| Credential delivery to shells and agents | incumbent loaders plus platform credential stores | consumer-native platform access; hostctl remains inventory, verification, and rotation authority | Boundary specified; the one-run fixture now requires an independent exact read from the Background supervisor domain. Secrets v1 still has no value delivery, templating, or exec-with-env surface | Record the fixture, rotate each required reference, deploy a loader that reads the platform authority directly, remove the plaintext fallback, and exercise reversal |
| Secret-aware service probes | incumbent | a typed service-health class using secret references in process | Not ported; must not be implemented by printing or exporting values | Two-platform class design and recorded comparison |
| Pre-push content scanning | incumbent hook | a typed developer-policy/service class, or an explicitly retained VCS-native hook authority | Not ported | Decide portable authority, then compare detection and refusal semantics |
| Shell files, tool links, agent instructions, editor settings, and other user-level links | hostctl for the 11 recorded mappings; the config repository owns source bytes | `managed-files`, with filesystem symlink semantics retained | Darwin and Linux reads plus headed plan/dry-run/apply/exact reversal are recorded. Hostctl is the acting convergence authority for the 11 mappings; the incumbent aggregate apply is parked | Add any new mapping through the typed prescription and its own reviewed plan; do not invoke the incumbent aggregate apply without an explicit ownership reversal |
| Package declarations and pinned toolchains | hostctl typed references for health; platform package manager retained for convergence | `packages` plus the native manager | Darwin/Linux presence, headed local-catalog currency, direct native convergence, and a hostctl -> retained manager declaration -> hostctl ownership reversal are recorded. All 42 headed references are locally current. No hostctl transaction engine is intended | Advance the live config source during the already-required secrets prescription update, then park the incumbent aggregate package workflow; retain its Brewfile only as reversal evidence |
| User services not invoking hostctl, including volume unlock, local model launchers, the application gateway, and power assertion | launchd/systemd units from the config repository | platform supervisor remains lifecycle authority; `services` describes exact reviewed health | Darwin and headless-Linux read comparisons are recorded. Five headed references are healthy; hostctl does not mutate them | Advance the live config source during the secrets-required update, then exercise parking and restoring the incumbent aggregate health wrapper without changing any native unit |
| Encrypted-volume discovery and unlock | APFS and Keychain | retained platform storage/credential authority, optionally described by a future service prescription | Not a generic hostctl storage-cleanup action | Record observation and service health without giving fleet or storage automation unlock authority |
| Worktree placement guard and dependency-tree seeding | VCS wrapper and filesystem-native clone operation | retained VCS-native developer mechanism unless a portable developer-workspace class is admitted | New incumbent-repository behavior is not hostctl-config compatible | Demonstrate a second independent implementation before specifying a class; do not hide it in storage cleanup or executable prescription hooks |
| Local model artifacts and servers | incumbent plus platform supervisor | future `runtimes` class | Not ported | Darwin and Linux adapters, typed model/artifact prescription, comparison, bounded mutation, reversal |
| Container runtime profile | incumbent plus container engine | future `containers` class | Not ported | Two-engine/platform evidence, typed profile lifecycle, destructive reset gate, comparison and reversal |
| Local virtual machines and protected base images | incumbent plus VM engine | future `machines` class | New base-image pins are not hostctl-config compatible | Two independent implementations, protected-base invariant, lifecycle plan/dry-run, comparison and reversal |
| Network bootstrap and asset pinning | incumbent plus network control plane | future `network` class | Not ported | A second implementation and portable typed contract; no downloaded executable hooks in prescriptions |
| Hermes install, acceptance, and update channel | incumbent plus Hermes' own installer and repository | future `services`/`packages` split or an explicitly retained application-native authority | Not ported; durable interpreter placement is an incumbent-repository fix, not hostctl configuration | Settle ownership split, then compare install state, reviewed-commit gate, and reversal |
| Host context, aggregate status, inventory, and doctor | incumbent aggregates all domains | hostctl class projections plus aggregate reporting after every class exists | Partial only; an aggregate cannot claim full health while classes above are absent | Add class-specific evidence first, then compare the aggregate without treating absent classes as empty results |

## Newly discovered configuration changes

The current per-host repository contains changes newer than the last hostctl
config snapshot. They are intentionally not copied into an existing hostctl
schema:

- worktree dependency seeding and the VCS placement wrapper belong to the
  developer-workspace responsibility above;
- a pinned VM base image remains a retained `machines` responsibility; the new
  build tool is already represented and healthy in the typed packages
  prescription, although package mutation remains platform/incumbent-owned;
- non-interactive shell credential loading exposes the unresolved background
  consumer boundary and must not cause a value-delivery feature to be added to
  the secrets class;
- the exact shell-entrypoint symlink is now hostctl-managed; shell paths, cache
  locations, and document contents remain shell-native/config-repository data,
  not executable hostctl prescriptions;
- volume-unlock retry behavior belongs to a platform service whose existing
  supervisor unit hostctl does not own;
- durable placement of an application's interpreter and installer cache belongs
  to that application's future package/service prescription.

Until the corresponding classes graduate, these changes remain incumbent
configuration or retained platform behavior. Calling them compatible without a
schema and comparison would collapse "not examined" into "examined and equal."

## Prompt budget for the headed secrets graduation

The remaining attended comparison is one process and one recorder window. It
runs the disposable Keychain create/overwrite checks once, then performs a
same-value rotation of the sole background-required live reference, verifies
both independent Background-domain reads, records non-secret receipt assurance,
checks for leaks, and cleans up only the disposable item. No preliminary write
run is part of that recording. Platform dialogs are never suppressed, retried,
or translated into success; the user receives one consolidated readiness
request for the window.
