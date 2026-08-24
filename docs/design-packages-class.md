# Design: the packages class — declared tools, not every dependency

## 1. Boundary

The packages class describes packages a host is explicitly prescribed to have.
It does not treat every dependency in a package manager database as desired
state, does not copy a platform bundle file into hostctl, and does not replace
the platform package authority. Homebrew and dpkg remain the mechanisms that
know formulae, casks, Debian packages, versions, dependencies, repositories,
transactions, and privilege.

The first graduated slice is typed read only:

- `capabilities packages` reports what the selected authority can prove;
- `packages status` reports presence for prescribed references;
- `packages inventory` adds the authority's observed version set;
- `packages doctor` checks required presence and the explicit coverage floor.

`plan` and `apply` do not exist in this slice. They land only after recorded
read comparisons on headed Darwin and headless Linux. A green read command may
not install, update, unlink, tap a repository, refresh metadata, accept a
license, elevate privilege, or access the network.

## 2. Two independent authorities

The interface is derived from two real shapes rather than making Linux imitate
a Brewfile.

`packages/homebrew` reads two authority namespaces: formulae and casks. Its
version evidence is the set of installed kegs or cask versions reported by
Homebrew. Multiple versions can be present, so this adapter must never describe
that set as the one active version. Read commands set Homebrew's no-auto-update
and no-analytics environment and invoke only list operations.

`packages/dpkg` reads Debian's installed-status database. Its authority kind is
`deb`, and its version evidence is the selected installed package version. A
multiarch suffix is part of the authority name when the database reports one.
Only records whose status is installed count as present; a residual config-file
record is not presence.

Both adapters enumerate the authority once and project the reviewed references
from that snapshot. A per-reference subprocess would permit a mixed-time
answer, multiply failure modes, and make coverage ambiguous.

## 3. Independent prescription

`packages/packages.json` uses schema version `1.0` and carries its own host
binding and validity window. It is independent of storage and secrets schema
versions.

```json
{
  "schema_version": "1.0",
  "host_id": "darwin:example",
  "reviewed_at": "2026-08-24T00:00:00Z",
  "valid_until": "2027-08-24T00:00:00Z",
  "manager": "homebrew",
  "references": {
    "version-control": {
      "authority": {"name": "git", "kind": "formula"},
      "expect": "present",
      "description": "Version-control client"
    }
  },
  "coverage": {"min_present": 1}
}
```

The logical reference key is stable desired-state identity. `authority.name`
is the package manager's exact data identifier. `authority.kind` is closed by
manager: `formula` or `cask` for Homebrew, `deb` for dpkg. `expect` is only
`present` in v1.

Versions are observations, not desired state in v1. This is deliberate:
Homebrew's installed-keg set and dpkg's selected version are materially
different claims, and a portable `version = X` field would hide that difference
before either update mechanism had been designed. Version pinning belongs in a
later schema revision with manager-specific assurance and transaction rules.

The schema rejects duplicate authority identities, empty descriptions, an
authority kind incompatible with the manager, a coverage floor larger than the
reference set, a host mismatch, and expired or reversed validity windows.

## 4. Capabilities and assurance

The read slice has two capabilities.

`package_list` enumerates one complete authority snapshot. Baseline constraints:

- `authority`: `homebrew` or `dpkg` from a direct executable/database probe;
- `enumeration_scope`: `authority_snapshot_projected_to_prescription`;
- `version_source`: `installed_kegs` or `selected_installed_version`;
- `network_access`: false by implementation guarantee;
- `mutation`: false by implementation guarantee.

`package_presence` projects one prescribed identity from that snapshot.
Baseline constraints:

- `attribute_source`: the authority's installed database;
- `prompt_risk`: false;
- `version_semantics`: `set_of_installed_versions` or
  `selected_installed_version`;
- `network_access`: false;
- `mutation`: false.

An absent authority executable makes both capabilities unavailable. A parser
error, timeout, non-zero authority exit, or malformed record makes the whole
snapshot indeterminate; it never produces a partially healthy result.

## 5. States and output

Each prescribed reference has one of two states after a complete snapshot:

- `present` — the exact authority identity is installed;
- `absent` — the complete authority snapshot was obtained and did not contain
  the identity;

Indeterminacy is snapshot-wide, not a fabricated per-reference observation. If
the authority snapshot is incomplete or untrustworthy, the command refuses
with `package_snapshot_indeterminate` and emits no mixture of presence states.

`status` and `inventory` sort by logical reference. They report manager,
adapter, authority name and kind, state, and a non-null `observed_versions`
array. Status may retain the versions because they are package metadata, not
secret content; inventory additionally reports the snapshot count and exact
capability assurance used to interpret them.

Doctor emits typed findings for absent references and a present count below
`coverage.min_present`. Snapshot indeterminacy refuses before doctor can claim
any finding set. Unprescribed dependencies and
tools are facts outside the class's desired set; v1 neither reports them as
drift nor proposes their removal.

## 6. Read-only and determinism contract

All four commands:

- take a shared lock on the running executable inode without creating it; this
  read-only milestone has no packages mutator, and a fixed packages lock inode
  must be provisioned before any later exclusive mutation surface lands;
- resolve and validate the prescription before invoking an authority;
- use an absolute authority executable selected by the compiled platform
  adapter, never an executable named by config;
- bound output bytes and wall time;
- set a minimal deterministic environment;
- capture stdout, discard bounded non-secret stderr, and emit no raw authority
  output;
- re-check the config digest after the snapshot and refuse if it changed;
- sort every emitted reference and version;
- write no cache, receipt, journal, manager metadata, or hostctl runtime file.

No silent cap is allowed. Output overflow and timeouts are explicit
indeterminate failures.

## 7. Graduation and comparison

Before any mutation surface is specified:

1. Commit a headed-Darwin recipe that compares the incumbent declaration set
   with formula/cask references and compares hostctl presence with Homebrew's
   direct list output in one observation window.
2. Commit a headless-Linux recipe that compares a reviewed fixture prescription
   with direct dpkg installed-status records on an existing Linux host.
3. Explain every missing, extra, kind, and version-set disagreement. An absent
   class in either observation is an error, not an empty list.
4. Prove the real binary's read commands do not change the filesystem, package
   database, manager cache, process set beyond their bounded child, or network
   state.
5. Run `make ci` with both adapters and the real-binary read-only gate.

Only then may a second milestone design `packages plan` and `packages apply`.
That design must distinguish local transaction writes from network/repository
effects, preserve manager locks and privilege boundaries, prohibit unattended
license prompts, and define reversal honestly: uninstalling an added package is
not generally equivalent to restoring the dependency graph that existed
beforehand.

## 8. Mapping the incumbent configuration

A package declaration maps to one typed reference; the bundle file itself does
not become hostctl configuration. Formula and cask declarations are compatible
with the v1 presence shape after they are translated into the independent
prescription and compared. Package-manager orchestration, package installation,
updates, repository metadata, and cleanup are not yet compatible.

This means a newly added compiler package is visible to hostctl only after the
per-host packages prescription advances. It is not silently imported from an
incumbent file, and it is not treated as complete cutover merely because both
files currently happen to name the same package.
