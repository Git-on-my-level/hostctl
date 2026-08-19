# hostctl — specification

Status: draft v0. Normative words: MUST, SHOULD, MAY.

## 1. Purpose

`hostctl` gives an agent one typed way to ask a host what is true and to make
bounded changes to it, on machines whose underlying mechanisms differ.

The problem it solves is not "we lack scripts". Every host already has scripts.
The problem is that the *prescriptions* — what is safe to delete, where secrets
live, what "healthy" means — are written as prose in skills, READMEs, and
memories, and prose drifts silently away from what the machine actually does.
On m4-air on 2026-08-18 a disk reaper reported success on every run for days
while matching 2 of 76 directories it was meant to manage, because its scope was
a hardcoded list that a build-layout change had quietly invalidated. Nothing was
wrong with the prose. Nothing asserted the prose was still true.

`hostctl` exists to make those prescriptions executable, assertable, and
identical to call from any host.

## 2. Non-goals and the scope hard-stop

`hostctl` MUST NOT:

- act on more than one host per invocation,
- express ordering or dependencies between classes,
- template, loop, or conditionally compose its own configuration,
- observe or report on a fleet.

**Hard-stop rule.** The day a real requirement needs cross-class ordering,
`when:`/`depends_on`, or multi-host application, `hostctl` is being asked to be a
configuration-management system. Stop and use one. This rule exists to be
enforced, not admired; it mirrors the schema hard-stop already adopted for
`fleetctl`.

Division of labour with existing tools:

| Tool | Role | Acts? |
|---|---|---|
| `fleetctl` | observes hosts, reports drift fleet-wide | no, by design |
| `hostctl` | answers about and acts on **one** host | yes, bounded |
| `agentctl` | delegates and observes agent work | yes, on agents |
| `machine-config-<host>` | this host's desired state | data only |

`fleetctl` SHOULD consume `hostctl <class> status --json` instead of grepping
host config files. Replacing inference with a typed read is the main reason
`hostctl` earns its existence beyond any single host.

## 3. Model

**Host.** One machine. Identified by a stable id, never inferred from
`ComputerName`.

**Class.** A domain of host state with its own prescription: `storage`,
`secrets`, `network`, `services`. Classes are independent by construction (§2).

**Adapter.** A per-class, per-platform implementation. `storage/darwin-apfs`,
`storage/linux-fs`, `secrets/darwin-keychain`, `secrets/file`. Adapters are
compiled into the binary and selected by probing the host. There is no plugin
runtime, no dynamic loading, and no third-party adapter ABI: the interface
benefit is wanted, the plugin-versioning tax is not.

**Capability.** A named thing an adapter can do for a class, with a status and
structured constraints.

## 4. Capability projection

`hostctl capabilities <class> [--require <name[:constraint]>...]`

Every capability MUST report one of three statuses:

- `supported` — the adapter can do this and has verified it on this host,
- `degraded` — it can do this with constraints the caller must accept,
- `unavailable` — it cannot.

Constraints MUST carry **assurance**, not merely availability. This is the
central safety rule of the design. Two adapters that both "support"
`secret_get` with materially different security properties MUST be
distinguishable without reading source:

```json
{"secret_get": {"status": "supported",
                "constraints": {"backing": "keychain",
                                "hardware_backed": true,
                                "requires_interactive_session": true,
                                "readable_over_ssh": false}}}
{"secret_get": {"status": "degraded",
                "constraints": {"backing": "file",
                                "hardware_backed": false,
                                "mode": "0600",
                                "encrypted_at_rest": false}}}
```

A caller that needs a hardware-backed secret store MUST be able to demand it and
receive a clean refusal rather than a silent downgrade:

```
hostctl capabilities secrets --require secret_get:hardware_backed
```

Projections MUST be live-probed and carry `probed_at` and `fresh_for_seconds`.
An adapter MUST NOT report `supported` for anything it can only infer.

## 5. Verbs

Per class: `status`, `plan`, `apply`, `doctor`, `inventory`.
Global: `context`, `capabilities`, `schema`, `version`.

| Verb | Mutates | Meaning |
|---|---|---|
| `status` | no | what is true on this host now |
| `plan` | no | what `apply` would do, frozen and addressable |
| `apply` | yes | execute a specific, fresh, frozen plan |
| `doctor` | no | assert host and prescription agree (§7) |
| `inventory` | no | reproducibility facts for this class |
| `context` | no | paths, config repo state, host summary, human gates |

**Dry run is the default.** `plan` is what a bare class invocation does. `apply`
MUST refuse to run without an explicit plan reference. There is no `--yes` that
skips planning.

## 6. Plan and apply

A plan MUST be:

- **frozen** — a literal list of resolved targets, never a predicate re-evaluated
  at apply time,
- **addressable** — identified by a digest over its own content,
- **perishable** — invalid after `plans.max_age_minutes` (default 30),
- **bounded** — subject to `automatic.max_items` and `automatic.max_bytes`, and
  any truncation MUST be stated in the output.

`apply` MUST re-verify every gate for each target immediately before acting on
that target, on the exact path it is about to touch. A target failing re-check is
skipped and reported, never forced. Re-check rejections MUST be surfaced: a run
where re-check rejected everything is a failure signal, not a quiet success.

This is deliberately macctl's plan/apply discipline, generalised. The
`max_age_minutes` TTL and the frozen-manifest-plus-digest approval shape are
taken directly from it.

## 7. Doctor, and the two directions of drift

`doctor` MUST check drift in both directions:

1. **Host drifted from prescription.** The ordinary case. The prescription says
   a reaper is loaded; it is not.
2. **Prescription drifted from host.** The case that actually bites. The
   prescription is running happily and no longer describes reality — a scope
   that matches nothing, a path that no longer exists, a rule whose selector has
   silently stopped selecting.

Direction 2 is the failure mode this project was created by. A class MUST provide
at least one assertion that fails when its own selectors have gone vacuous — for
`storage`, that a class whose roots exist and whose eligibility is `auto` matches
zero candidates across repeated runs while pressure is rising.

An escalation that reclaims nothing while headroom is short is an alarm, not a
quiet success.

## 8. Output contract

- Default output is JSON with `schema_version`, `ok`, `result`, `warnings`,
  `next_actions`. `--output text` gives compact agent-facing text.
- Every command declares a `side_effect_class`: `read_only`,
  `local_operational_write`, `external_side_effect`.
- Exit codes: `0` success, `1` usage/config error, `2` gate refusal (the tool
  worked and declined), `3` partial completion with reported failures.
- `schema` lists normative JSON schema files.

## 9. Configuration

One implementation, many config repos — the `agentctl` / `agentctl-config`
split.

- **This repo** ships behaviour, adapters, and schemas. It contains no machine
  facts.
- **`machine-config-<host>`** holds the desired state: class definitions,
  thresholds, roots, markers, pins.
- Config sources MUST be explicit and fast-forward only. `hostctl config source`
  materialises a reviewed config; it never fetches implicitly.
- A host with no config repo MUST still work read-only, reporting `unconfigured`
  rather than assuming defaults that could authorise deletion.

## 10. Class: storage (v1)

The first class, chosen because two independent implementations already exist to
define the interface against — macctl `cleanup` on m5-mbp, and the five-tier
reaper set on m4-air. An interface derived from one implementation is that
implementation's shape wearing a costume.

Config shape, generalised from `machine-config/storage/ephemeral.yaml`:

```json
{"headroom": {"warn_free_gib": 300, "critical_free_gib": 150,
              "protected_reserve_gib": 150, "growth_warn_gib_per_hour": 100},
 "plans": {"max_age_minutes": 30},
 "automatic": {"max_items": 500, "max_bytes_gib": 200},
 "classes": {"<name>": {"eligibility": "auto|review",
                        "handler": "<adapter handler>",
                        "min_age_hours": 24, "min_size_mib": 1,
                        "roots": [{"path": "...", "max_depth": 5,
                                   "all_children": false,
                                   "exclude_names": []}],
                        "name_globs": [], "marker_names": [],
                        "description": "..."}}}
```

Capabilities: `free_space`, `growth_rate`, `class_plan`, `class_apply`,
`protect`, `worktree_reclaim`, `clone_backed_copy`.

Adapter constraints that MUST be reported rather than assumed:

- `shared_free_pool` — on APFS, sibling volumes share one container, so free
  space is a container property and a per-volume reading is not independent.
- `clonefile` — whether copy-on-write clones are available. On macOS `cp -c`
  silently performs a full copy across volumes rather than failing, so an adapter
  claiming this MUST verify same-device before relying on it.
- `open_handle_probe` — how in-use is detected, and whether it fails open or
  closed. `lsof +D` is directory-only and emits a usage error on a regular file;
  an adapter that reads that as "in use" will silently do nothing.

Non-negotiable gates for any storage handler: never remove tracked files, never
force-remove a registered worktree, never tolerate ignored content that could be
a credential, and re-verify open handles immediately before deletion.

## 11. Class: secrets (v2, sketch)

Not in v1, deliberately: its m5 implementation depends on an interactive
Keychain session that cannot run over SSH, so a first cut derived from it would
encode "a human is logged in" as an assumption. It is specified only when both a
headed and a headless adapter are written together.

Capabilities: `secret_list`, `secret_get`, `secret_set`, `secret_probe`.
`secret_set` on a headed macOS host is `degraded` with
`requires_interactive_session: true`; it MUST NOT be reported as `supported`
merely because the CLI accepts the verb.

## 12. Open questions

1. Language. Go matches `agentctl` and `fleetctl` and the "Go for the trusted
   kernel" decision, at the cost of slower iteration than macctl's zsh/Python.
   Draft assumes Go.
2. Does `hostctl` own scheduling (loading launchd/systemd units), or only
   describe and verify them? Draft: describes and verifies; the host's own
   supervisor remains the authority.
3. How does a class express "this needs a human"? macctl has explicit human
   gates in `context`; the draft keeps that but has not typed it.
4. Whether `protect`/`unprotect` markers live in config or on disk. macctl uses
   on-disk markers; m4-air uses `DISK_SPACE_KEEP` files. Draft keeps on-disk.
