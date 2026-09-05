# PR: cooperative agent host lifecycle and operational safety

Date: 2026-09-04.
Base: uploaded `hostctl-main.zip`, archive commit
`cc2bae60f49adbff8e5df8d8344ecf0de27bed89`.
Original archive SHA-256:
`15dbaaeb87271dd1e1db5bd694b7fa88b280f6802ffacdcd5ff72e07c8d3856d`.

## Summary

This change implements the concrete safety fixes from the review and adds a
bounded, cooperative workspace lifecycle, metadata-only native secret resolution,
and durable maintenance health. It preserves the per-host CLI architecture and
native authorities. It does not add a fleet scheduler, a vault, an arbitrary policy
execution language, a hard disk quota, or authenticated human approval.

The source archive is the updated repository, not only changed files. The patch
is a normal `git apply` patch against the uploaded baseline. Neither artifact
includes a test-only standard-library compatibility shim or a compiled release.

## Review findings addressed

| Finding | Implementation | Scope / remaining boundary |
|---|---|---|
| F1: Darwin release disabled native Keychain | Native CGO release target; signed artifact feature smoke; truthful no-CGO capabilities; native CI job | Native macOS build and real Keychain use still require execution on macOS. Intel Darwin is included in the version-result schema. |
| F2: discovery depended on storage | Class-independent managed discovery, optional strict host manifest, class-specific config resolution, conflict/dedup tests | Legacy storage validation/lint is retained; the manifest is not a replacement for every class's validator. |
| F3: unbounded secret reads | Descriptor-validated bounded file reads, bounded decrypted/probe output, nofollow/special-file refusal, owned buffer cleanup | Go buffer overwriting is not a proof of erasing all runtime copies. Native consumers of resolve routes provide their own I/O safety. |
| F4: claims observation/reclaim race | Same-lock cooperative admission protocol; live inode attestation; apply-time gating; durable workspace ownership | External harnesses must implement the start/release protocol. Observation-only polling cannot authorize deletion. |
| F5: incomplete operation bounds | Bounded Git/config/supervisor subprocesses, process-group cancellation, bounded directory measurement and removal subprocesses | Independent probe budgets are not a universal end-to-end deadline; uninterruptible kernel I/O remains possible. |
| F6: incomplete secret consumption | `secrets resolve` returns native path/argv selectors and assurance; exact-reference absent-only unattended creation | No secret getter, broker or replacement loader. Native consumption bypasses hostctl journaling. Machine-loss recovery is not managed. |
| F7: attendance vs authorization | Explicit result/docs semantics for caller assertions, overwrite and recovery scope | `--attended`, owner IDs and coordinated-publisher assertions are not independently authenticated approvals. |
| F8: maintenance installation vs success | Durable starts/completions under storage lock; last success/progress, interruption and backlog streaks; doctor freshness | Freshness is currently 26 hours. Pre-lock refusals cannot record a run. Scoped runs cannot assert whole-host success. |
| F9: context projection drift | Storage human-gate availability derived from validated adapter capability, not a hardcoded unavailable entry | Context remains discovery, not authority for a later operation. Apply revalidates. |

## New operational workflows

**Workspaces.** `workspace acquire`, `renew`, `release`, and `status` provide
canonical placement, per-execution ownership, reservation admission and retention.
The first acquisition requires an empty prescribed root. Active ownership survives
heartbeat expiry. Release never deletes data. Existing directories are never
adopted, owner collisions and inode replacement are refused, and lost/corrupt
ownership state does not become permission to reclaim. Reservations coordinate
participants but do not prevent unrelated processes from filling a filesystem.

**Credentials.** Resolve never invokes `Get`, proven by an end-to-end test whose
retrieval method panics. Native selectors report whether subsequent output contains
a value and whether hostctl journals that native access. A reviewed
`create_policy: unattended_if_absent` allows creation of an exact file/sealed
reference, never overwrite. Atomic no-clobber publication protects a competing
non-hostctl writer between presence check and publication. Default policy and
Keychain writes remain attended.

**Maintenance.** Successful no-work, blocked, partial, failed, unfinished, stale
and repeated-no-progress states are distinct. A started record is persisted before
work and completed before the cleanup lock is released. Partial is tied to the
actual contract exit code 3, not usage code 1. Scoped and unscoped runs report their
actual released lock state, but only unscoped runs establish scheduled freshness.

See [the setup and migration guide](agent-host-lifecycle.md), the
[claims writer contract](claims-authority-contract.md#coordinated-admission-and-reclamation),
and the schema-validated examples under `docs/examples/agent-lifecycle/`.

## Compatibility and rollout

1. **Claims are intentionally stricter.** Quiesce old mutators during upgrade and
   retain the existing preprovisioned lock inode. Every task start, release and
   claim heartbeat must participate in `hostctl-storage-lock-v1`. A periodic
   process/cwd publisher is not sufficient and remains observation-only. Missing
   coordination blocks destructive admission; do not remove gates to restore a
   successful exit. Claims files must be owned mode-0600 regular files.
2. **Workspaces are opt-in.** Pick an empty canonical root, add and review its
   prescription, then acquire to enroll. No storage deletion policy is installed
   implicitly. A prescribed root with a missing ledger blocks cleanup until
   ownership is initialized or reconciled. Never garbage-collect active leases
   just because they expired. Back up the ledger consistently with its data.
3. **Initial maintenance is unknown.** After inspecting the existing auto policy,
   perform an unscoped run and inspect doctor output. Existing supervisor
   installation does not fabricate a successful maintenance record.
4. **Native releases need native validation.** Darwin release now refuses to run
   on Linux. Build/test on macOS with CGO and the appropriate architecture. The
   native feature field is emitted by new binaries and required by release smoke;
   it is optional in the result schema only to preserve historical evidence.

For a clean checkout matching the base:

```sh
git switch -c hostctl-agent-lifecycle
git apply --check /path/to/hostctl-agent-safety.patch
git apply /path/to/hostctl-agent-safety.patch
```

The source ZIP contains the equivalent updated tree. On a diverged branch review
context conflicts rather than blindly replacing repository files.

## Verification performed

**Required production toolchain: Go 1.26.4. Available here: Go 1.23.2.** The original
`go.mod` was not changed. The required toolchain could not be downloaded. No claim
is made that `make ci` passed under the declared toolchain.

Independent affected packages passed tests, race tests and vet on Go 1.23.2 using
an external temporary modfile, without changing standard-library APIs. This includes
workspace ownership, claims exclusion, bounded execution/measurement, maintenance,
secrets, configuration and local operational state.

The **full suite passed a compatibility run**, including application, schema,
command/codes conformance and read-only/no-mutation tests. Because existing
managed-files code requires `os.Root`, that run used an external test-only Linux
fd-anchored stand-in through Go's source overlay, plus the temporary modfile and
`-vet=off`. Application/conformance race tests also passed in this compatibility
setup. This detects integration failures but is **not production `os.Root`, native
Go 1.26.4, or cross-platform validation**. The stand-in is not included in the patch
or source archive, and no binary built with it is shipped.

Additional checks passed: gofmt, six Python script tests, shell syntax, documented
example schemas, expected Linux refusal of a Darwin native release, and validation
of all 38 historical comparison bundles. Existing comparison evidence and golden
plan digests were not rewritten. These are schema/regression checks, not new
live-host parity recordings. Detailed outputs are under
[`verification/2026-09-04/`](verification/2026-09-04/).

The patch is verified separately against a fresh extraction of the original
archive, and the resulting file contents are compared with the updated source.

## Checks still required before fleet rollout

Run native Go 1.26.4 test/vet/race gates on Linux and macOS. The added GitHub Actions
workflow defines those checks and actual Darwin artifact smoke, but was not run
from this environment. Use the repository's existing comparison harness to record
new disposable-host workflow acceptance evidence before claiming parity.

Exercise a headed Mac's Keychain and the actual headless/remote failure path;
exercise `systemd-creds` with real TPM-backed credentials; exercise the chosen
filesystem/storage pool and coordinated harness on disposable data. Test reboot,
interruption, stale claims and ledger recovery. No live macOS, TPM, Proxmox,
underlying quota or production-fleet validation was performed here.

## Future-agent implementation constraints

Keep ownership separate from heartbeat liveness, and operational ledgers separate
from desired config. Do not weaken fail-closed gates to make a demonstration pass.
Do not claim observation-only publishers solve concurrent admission. Do not expose
raw credentials to model-facing envelopes. Do not treat a reservation as a quota
or an attendance flag as authentication. New commands/flags/codes must update the
machine-readable contract and conformance tests together. Native release feature
parity must be tested on the artifact that will actually be installed.
