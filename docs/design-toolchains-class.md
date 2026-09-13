# Candidate design: toolchains class — a read-only multi-authority projection

**Status: design candidate only.** This document registers a future `toolchains`
class. It does not add a command, schema, result code, adapter, or implementation
to `hostctl`, and it does not graduate the class. Any future implementation must
land the contract and its conformance tests before it is added to the command
surface.

**This file is not hostctl.** hostctl already mutates graduated classes
(`storage`, `secrets`, `managed-files`, supervisor units). “The class is
read-only” below means *this candidate class* must not install or shim. It is
not a product-wide veto and must not be paraphrased as “hostctl is read-only.”

The class is deliberately separate from `packages`. A package manager may be one
of the authorities that supplies toolchain evidence, but the packages class
answers package presence and local package-catalog state while this class answers
which toolchain identities are installed, declared, selected, attributable, and
fresh. The class never becomes a package transaction engine.

The examples below use role names and illustrative identifiers. A real host name,
absolute private path, or private tool name belongs in the reviewed host
configuration repository or in recorded comparison evidence, not in this
normative design.

## 1. Boundary and ownership

The toolchains class projects facts from authorities that already own toolchain
installation, version selection, declaration, or provenance. It does not make
any of those facts desired state by copying them into hostctl. Its boundary is:

| Projection | What hostctl may observe | Authority that remains in control |
|---|---|---|
| `installed` | Complete bounded records of installed toolchain candidates and their versions | Platform package manager or language/toolchain manager |
| `declared_pin` | A reviewed declaration or pin selected by the prescription | The declaration's owning project/configuration authority |
| `active_shim` | The exact selection or shim mapping for a prescribed subject | Native language/toolchain activation authority |
| `provenance` | Origin, receipt, source, or artifact identity exposed by an authority | The manager or artifact/provenance authority |
| `freshness` | Source validity and observation timestamps, with their basis | The source's validity metadata and hostctl's bounded probe |
| `conflict` / `shadowing` | Disagreement and selection relationships between the above claims | No automatic winner; the relevant native authority decides |

The class is read-only. It must not install, uninstall, upgrade, downgrade,
repair, link, unlink, select, activate, deactivate, refresh metadata, edit a pin
file, change a shell environment, create or remove a shim, or reconcile two
authorities. It must not execute a discovered candidate to ask what it is. A
native manager may expose an observation through a compiled adapter, but the
prescription never supplies a command, executable, script, hook, shell fragment,
or environment mutation.

The package manager and language/toolchain manager therefore retain installation
and activation authority before, during, and after any future comparison window.
Toolchains observation is not a cutover and does not park or disable an
incumbent.

## 2. Terms and identity

### 2.1 Toolchain reference

A toolchain reference is a stable desired-state identity, not a basename found on
`PATH` and not an arbitrary executable path. It minimally contains:

- a logical reference id unique within the prescription;
- a family and name, such as a language compiler or SDK family;
- a target scope, such as `host` or a named project scope;
- an optional target/platform or channel where the authority defines one; and
- typed bindings to the authorities that may provide each evidence axis.

Versions are typed observations. They carry the authority's declared version
scheme and value. Hostctl must not compare version strings lexically, equate
versions from different schemes, or invent a cross-authority normalizer. If a
reviewed schema does not define a safe comparison, the result is
`incomparable`, not a guessed conflict or agreement.

One reference may legitimately have several installed versions. The installed
set is preserved and sorted; it is never reduced to the active version. A
reference can be installed and have no declared pin, or have a valid pin and no
installed candidate. Those are separate observations.

### 2.2 Typed authorities

An authority is a reviewed data source with a closed `kind`, an id, a scope, and
the adapter-defined source parameters needed to read it. The id is data in the
prescription. The adapter selects behavior from the typed kind and platform; it
does not discover host-specific tools and branch on their names.

The candidate vocabulary starts with these authority kinds:

| Kind | Shape | Allowed source description |
|---|---|---|
| `installed_inventory` | A complete bounded inventory of candidates | A native platform package manager or language/toolchain manager selected by a reviewed authority id |
| `pin_document` | One exact declaration document and typed selector | A reviewed relative document reference, format, and selector; the document is parsed, never executed |
| `activation_map` | A selection/shim map for an exact subject and scope | A native activation data source or a reviewed shim-map scope; the target is inspected, not executed |
| `provenance_inventory` | Origin, receipt, source, or artifact records | A native manager or artifact authority with a declared record identity and assurance |

These are data-source roles, not permission to mutate the underlying authority.
Each authority also binds to a closed adapter profile admitted for that kind; the
profile is selected by reviewed prescription data, never by scanning for an
executable. The final vocabulary remains subject to the two-platform comparison
and gap analysis in §7. Adding a new authority kind or profile is a contract
change, not a reason to add a host-specific branch.

An authority entry has the conceptual shape below. This is illustrative and is
not a bundled schema:

```json
{
  "id": "project-pins",
  "kind": "pin_document",
  "profile": "declarative_document",
  "owner_role": "declarative_pin_authority",
  "scope": "project-example",
  "document": {
    "path": "projects/example/toolchains.json",
    "format": "json"
  }
}
```

The shape intentionally has no `command`, `executable`, `hook`, or free-form
parser field. A source that cannot be represented by a bounded compiled adapter
is not admitted by this design.

### 2.3 Prescription and reference vocabulary

The future prescription is an independent class document selected by the normal
host/config binding rules. It follows the class-generic skeleton in SPEC §10:
literal scope, explicit selection, closed typed predicates, compiled handler
parameters, and measurable coverage. For this read-only class, the handler
projects observations; it does not produce mutation actions.

At the conceptual level it contains:

```json
{
  "schema_version": "0.1-draft",
  "host_id": "darwin:example",
  "reviewed_at": "2026-09-01T00:00:00Z",
  "valid_until": "2027-09-01T00:00:00Z",
  "authorities": [
    {
      "id": "system-inventory",
      "kind": "installed_inventory",
      "profile": "platform_manager",
      "owner_role": "platform_package_manager",
      "scope": "host"
    },
    {
      "id": "language-inventory",
      "kind": "installed_inventory",
      "profile": "language_manager",
      "owner_role": "language_toolchain_manager",
      "scope": "user"
    },
    {
      "id": "project-pins",
      "kind": "pin_document",
      "profile": "declarative_document",
      "owner_role": "declarative_pin_authority",
      "scope": "project-example",
      "document": {
        "path": "projects/example/toolchains.json",
        "format": "json"
      }
    },
    {
      "id": "project-activation",
      "kind": "activation_map",
      "profile": "native_activation",
      "owner_role": "native_activation_authority",
      "scope": "project-example"
    }
  ],
  "references": [
    {
      "id": "example-compiler",
      "identity": {
        "family": "example-language",
        "name": "compiler",
        "target": "host"
      },
      "bindings": {
        "installed": ["system-inventory", "language-inventory"],
        "declared_pin": [{
          "authority_id": "project-pins",
          "selector": "toolchains.compiler"
        }],
        "active_shim": [{
          "authority_id": "project-activation",
          "selector": "compiler"
        }],
        "provenance": ["system-inventory", "language-inventory"]
      },
      "required_evidence": [
        "installed",
        "declared_pin",
        "active_shim",
        "provenance",
        "freshness"
      ]
    }
  ],
  "coverage": {
    "min_references_with_complete_observation": 1
  }
}
```

The exact member names and schema version are intentionally provisional. The
important contract is that bindings are explicit and typed. An omitted binding
means `not_requested`; it does not mean that the evidence passed. A required
binding that is not read is `uninspected`, not `absent`.

Coverage is per evidence axis and per authority. A complete observation counts
only when the bound authority was inspected once, produced a bounded trusted
snapshot, and projected every bound reference from it. `absent`, `parse_failure`,
and `uninspected` counts remain visible separately; none is silently converted
to a complete reference count. A zero count is healthy only when the prescription
actually selected and completely inspected an empty subject set, not when no
authority was inspected.

The prescription may identify a project document and selector, but it may not
embed the document's observed pin as a second desired-state store. The selected
document remains the declaration authority. The hostctl prescription says which
claims to inspect and what evidence is required; it does not rewrite the claim.

## 3. Result model

Every future projection must carry the host identity, bound prescription source
identity and digest, adapter identity/version, one observation interval, and the
capability assurance used for each source. Each reference emits the following
axes independently, even when one source contributes to more than one axis:

```json
{
  "id": "example-compiler",
  "identity": {
    "family": "example-language",
    "name": "compiler",
    "target": "host"
  },
  "installed": {},
  "declared_pin": {},
  "active_shim": {},
  "provenance": {},
  "freshness": {},
  "conflicts": [],
  "shadowing": []
}
```

The fields are not a union called `available`. In particular:

- `installed.state=present` does not imply a declared pin, active selection,
  usable provenance, or fresh source;
- `active_shim.state=active` does not prove that the target executable can
  start, because the candidate is never executed by this read-only class;
- `declared_pin.state=present` does not prove that any matching candidate is
  installed; and
- provenance and freshness are claims about origin and time, not alternate
  spellings of presence.

### 3.1 States

The following states are shared where meaningful. An axis may define a narrower
set, but it must not reuse a state with a different meaning.

| State | Meaning | What it does not mean |
|---|---|---|
| `not_requested` | The prescription did not bind this evidence axis | Success or a healthy omission |
| `present` | The exact typed source was fully inspected and contains the reference/claim | That another axis is present |
| `absent` | A complete successful source observation contains no matching reference/claim | An unavailable or uninspected source |
| `uninspected` | The authority was named or required but this invocation did not obtain a trustworthy observation | Absence |
| `parse_failure` | The source was read, but its bounded content was malformed or unsupported | Absence or partial health |
| `unverifiable` | A source record exists, but it cannot be tied to a typed candidate or version with the allowed evidence | Inactive or absent |
| `stale` | The source supplied an explicit validity boundary that had elapsed at observation time | A pin mismatch or an old-looking file with no validity rule |

`installed` uses `present`, `absent`, `uninspected`, and `parse_failure`; its
`present` value retains the complete matching version set. `declared_pin` uses
`present`, `absent`, `stale`, `uninspected`, and `parse_failure`; a stale pin
retains its parsed selector so the finding is actionable. `active_shim` uses
`active`, `inactive`, `unverifiable`, `uninspected`, and `parse_failure` (with
the same assurance and provenance envelope). `provenance` uses
`present`, `absent`, `unverifiable`, `uninspected`, and `parse_failure`.

An authority-level `unavailable` capability is represented in the authority
observation with its reason and assurance; references bound to it become
`uninspected`, never `absent`. A timeout, permission failure, non-zero native
authority response, oversized output, or ambiguous record is not an absent
answer. If a complete snapshot cannot be trusted, every dependent reference is
indeterminate and the result must say which authority prevented inspection.

### 3.2 Provenance and assurance

Each non-`not_requested` claim carries a provenance record with, at minimum:

- the reviewed `authority_id` and typed `kind`;
- the authority scope and a stable record locator, without raw command output;
- the observation timestamp and source snapshot digest;
- the adapter id/version; and
- the claim's `basis` and evidence.

Claim assurance uses the existing basis vocabulary: `probe`, `implementation`,
`config`, `inferred`, or `unknown`. A configured expectation is not a probed
host fact. An inferred version, path, origin, or active selection is not promoted
to `present` or `active`; it is `unverifiable` or degraded with the inference
shown. Secret-bearing source content and arbitrary authority output are not
emitted.

The capability projection follows SPEC §4. A future adapter is `supported` only
when it can obtain the complete bounded source and satisfy every baseline
assurance. It is `degraded` when it can return useful observations with a stated
assurance limitation, and `unavailable` when it cannot perform the observation.
`probed_at` and `valid_until` describe capability evidence; they do not silently
make a pin or an artifact current.

## 4. Freshness

Freshness has separate clocks and must be represented as a structured projection,
not one boolean:

1. **Observation freshness** records when this invocation read the source and
   the source snapshot digest. A no-cache read can establish when hostctl
   observed a fact, but not that the source's own metadata is current.
2. **Source validity** records a source-declared or adapter-proven validity
   window. It is `current` only when the source's explicit validity covers the
   observation, `stale` after an explicit expiry, and `unknown` when the source
   supplies no validity that the adapter can verify.
3. **Pin freshness** is the declaration source's validity state. An expired
   pin is `declared_pin.state=stale` and also appears under freshness with the
   pin authority's provenance. A missing expiry is `unknown`, not current.
4. **Activation freshness** is current only when the activation authority's
   own observation/validity contract says so. Inspecting a shim link now does
   not prove that an external selector database or target metadata is fresh.
5. **Provenance freshness** describes the age/validity of origin records, not
   the age of the installed candidate. Installed presence remains observable
   even when provenance is stale, absent, or unverifiable.

If an adapter uses a bounded in-process snapshot, all references bound to that
authority must project from the same snapshot and digest. A source that changes
while being read, or whose validity cannot be evaluated, produces an explicit
indeterminate/unknown result rather than a mixed-time projection. A future
implementation must not add a cache to make a source appear fresh; cached
evidence would need its own reviewed receipt, digest, capture time, and expiry
semantics.

## 5. Conflicts and shadowing

The class reports relationships; it never chooses a winner or rewrites an
authority.

### 5.1 Conflict

A conflict is a typed, attributable disagreement that remains after exact
identity and version-scheme rules have been applied. A conflict record includes
the subject, kind, competing claims, authority ids, comparison basis, and
`resolution: none`. Candidate kinds include:

- `installed_vs_pin`: an installed candidate does not satisfy a comparable
  declared pin;
- `authority_disagreement`: two authorities make unequal comparable claims
  for one subject;
- `multiple_active`: more than one activation authority claims an active
  selection for the same scope; and
- `identity_collision`: distinct records claim the same logical identity while
  differing on a field the prescription declares identity-defining.

Different project scopes may declare different pins without being one global
conflict. The scope is part of the conflict subject. A stale pin remains stale
even when it happens to match an installed version, and a missing provenance
record is not a conflict with an installed record.

If values cannot be compared under an admitted normalizer, the result records
`comparison: incomparable` with the two provenance records. It must not call
that agreement or manufacture a conflict merely because the strings differ.

### 5.2 Shadowing

Shadowing is a selection relationship, not a conflict by itself. It is reported
when an installed candidate is present but an authoritative activation/shim map
selects a different candidate for the same prescribed subject and scope. A
shadowing record names:

- the shadowed candidate's identity, version, and provenance;
- the selected candidate and the activation authority that selected it;
- the exact scope in which the selection applies; and
- the assurance and snapshot digest supporting the relationship.

Side-by-side installed versions are not automatically shadowed: one becomes
shadowed only when a reviewed activation authority establishes a different
selection. If the map cannot identify a winner, report `multiple_active` or
`unverifiable` as appropriate. Hostctl must not infer precedence from discovery
order, directory order, lexical version order, or the order of authority entries.

Status/inventory-style reads may return a complete projection containing these
findings. A future doctor may report a required conflict or shadowing condition,
but it must preserve the underlying observations and must never repair them.

## 6. Deterministic read behavior

An implementation candidate must inherit the read-only rules of the contract
kernel and add the following toolchain-specific guarantees:

- resolve the reviewed prescription and authority ids before any source probe;
- use only compiled adapters for the admitted authority kinds;
- enumerate each authority once per observation and project every bound
  reference from that bounded snapshot;
- never execute a candidate tool, source a shell file, invoke a configured hook,
  refresh a manager catalog, or edit the source document;
- bound source bytes, records, child wall time, and output, with no silent cap;
- emit deterministic ordering for authorities, references, versions, claims,
  conflicts, and shadowing records;
- re-check the prescription/config digest after observation and refuse a mixed
  source; and
- create, remove, or modify no config, cache, receipt, lock, manager metadata,
  pin document, shim, shell state, or observation file.

Read-only commands must also avoid hidden network access. If a native authority
normally refreshes or contacts a remote service, the adapter must disable that
behavior or report the authority unavailable; a successful local-looking result
is not permission to refresh metadata.

The future result must distinguish a complete empty projection from an
uninspected one. A complete authority with no matching candidate is `absent`.
An authority that was not looked at is `uninspected`. A source that was looked
at and could not be parsed is `parse_failure`. These distinctions are required
both in per-reference results and in aggregate coverage.

## 7. Comparison, vocabulary gaps, and admission

This candidate is not admitted to the command contract until the evidence below
exists. A design document, unit fixture, or green local test is not a recorded
real-host comparison.

### 7.1 Vocabulary-gap gate

Before adding any scope, selection, authority, candidate-kind, or freshness
member, record a gap analysis against an actual incumbent requirement. The
analysis must state:

1. the incumbent observation or policy and its exact subject;
2. why the existing closed vocabulary cannot express it without ambiguity;
3. the proposed typed member and candidate kind;
4. its bounded input, assurance basis, timeout/permission behavior, and
   indeterminate result;
5. fixtures for present, absent, malformed, and boundary cases;
6. why it preserves conjunction, monotonicity, and the no-executable rule; and
7. how an omitted member preserves existing prescription meaning.

If the behavior can be expressed by existing members, add no member. If it
requires `or`, `not`, a host branch, an executable, a hook, an unbounded parser,
or cross-class precedence, it is rejected as a design failure rather than added
to this class.

### 7.2 Required platform recipes

Commit the recipes before recording either comparison. At minimum:

1. A headed macOS recipe compares the toolchain projection against the direct
   platform package-manager and language/toolchain-manager authorities, plus
   the exact declared-pin and activation/shim sources named by the prescription.
2. A headless Linux recipe compares the same typed contract against independent
   native authorities and fixture declarations in a host with no GUI or TTY
   dependency.
3. Both recipes include every predeclared reference and every evidence axis,
   not merely present names. They cover multiple installed versions, missing
   candidates, absent and stale pins, malformed pin input, inactive and
   unverifiable shims, missing/unverifiable provenance, and conflict/shadowing
   cases.
4. Each bundle records complete, equal, unequal, incomparable, unavailable,
   and indeterminate fields explicitly. An absent class, omitted field, or
   skipped authority is not an empty successful result.
5. A before/after snapshot proves that the read commands changed no filesystem,
   config, manager metadata, process state beyond the bounded child, network
   state, activation map, or shell state. The native authority remains usable
   and authoritative throughout the window.

The headed and headless recipes must use the same envelope and evidence-state
semantics. Platform-specific facts belong in typed capability constraints and
provenance, not in a Darwin-only or Linux-only command shape.

### 7.3 Admission and eventual graduation

Admission to implementation requires the vocabulary-gap record, two materially
independent authority shapes, both platform recipes, the required fixture matrix,
and review of the resulting comparison bundles. For this candidate, materially
independent means that at least one manager inventory and one declaration,
activation, or provenance source have independently observable records and
failure modes; two wrappers over one source do not count. Any unexplained
disagreement or uninspected authority blocks admission.

Read-only graduation additionally requires complete real-host bundles on at
least one headed macOS host and one headless Linux host, `make ci`, the real
binary read-only mutation gate, and a documented decision for every incumbent
surface that remains native-owned. The class does not need a plan/apply or
mutation milestone because mutation is an explicit non-goal; that does not lower
the comparison bar.

No part of this PR satisfies those implementation or graduation gates. It only
records the candidate boundary and the evidence required to earn it.

## 8. Explicit non-goals

The first toolchains milestone must not include:

- package installation, upgrade, downgrade, removal, repository changes, or
  transaction locking;
- language/toolchain manager installation or version selection;
- shell activation, environment export, profile editing, or shell startup files;
- arbitrary executable discovery, execution, command output parsing, or hooks;
- creating, repairing, deleting, or rewriting shims or symlinks;
- automatic conflict resolution, precedence selection, deduplication, or
  reconciliation;
- network catalog refresh, remote provenance lookup, telemetry, or implicit
  source checkout/update;
- downloading artifacts, checking their security, or claiming reproducible
  builds without an authority that directly proves that claim;
- replacing package, language, activation, declaration, or provenance authority;
- a generic `available` boolean that merges installed, pinned, active,
  provenance, freshness, conflict, or shadowing evidence; or
- a new plugin runtime, executable hook mechanism, user-defined predicate, or
  second desired-state store.

Future installation or activation work, if ever proposed, must be a separate
design that names the incumbent authority, proves its safety and ownership
boundary, and does not retroactively widen this read-only class.
