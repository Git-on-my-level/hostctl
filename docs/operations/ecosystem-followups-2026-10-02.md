# Ecosystem usage and follow-up opportunities

Reviewed on 2026-10-02 against hostctl `e72e116` (also the installed native
`v0.5.30` revision on the inspected Mac). Scope: repository integrations,
prescriptions, operational runbooks, open issues, and local read-only version,
context and activity commands. This is not a fleet health certification or a
new incumbent comparison. No production cleanup, secret verification or
configuration deployment was performed.

## Observed integration patterns

| Consumer | Evidence inspected | Implication |
| --- | --- | --- |
| Workspace diagnostics | `omi/bin/omi-workspace`, revision `5302968`: `doctor --host` invokes `hostctl doctor` | Whole-host diagnosis is an agent entry point; subsystem commands need to reproduce the selection being diagnosed. |
| Cleanup execution | `fleetctl/deploy/storage/hostctl-storage-auto`, revision `4a294bb`: resolves config from context and passes that exact root to storage auto; `air-hostctl-class.sh` runs one class through plan/apply | Explicit roots and narrow classes are real integration patterns. Follow-up advice must not silently revert either to defaults. |
| Fleet observation | `fleetctl/deploy/hostctl/observe.py` and its README, revision `4a294bb`: six bounded reads, separate configuredness, verdict and freshness | Keep missing intent, unavailable observation and healthy execution distinct; preserve the external observer's authority. |
| Maintenance alerts | `hostctl-config/shared/maintenance-monitor/README.md` and `fleet.json`, revision `df8efd8`: native activity and incumbent wrapper receipts have different assurance | Do not replace incumbent jobs or treat diagnostic success as a completed maintenance run. |
| Managed configuration | `hostctl-config/README.md` and `shared/managed-git/README.md`, revision `df8efd8`: reviewed source updates and managed-files own installation | Follow-ups must keep the selected config; source management still addresses its enrolled source rather than accepting a host-root override. |

The local installed binary returned exit 0 for version, context and storage
activity; context reported a ready config. Those observations establish the
inspected installation and available read surfaces, not whole-host health.
The source review found no need to add another orchestration or desired-state
authority.

A temporary empty config directory reproduced the first defect in the installed
binary: `services doctor --config DIR` refused with exit 4 and suggested
`["hostctl","services","status"]`. The patched native build returned the same
refusal and suggested `["hostctl","services","status","--config",DIR]`.
This is a regression reproduction, not a comparison-bundle parity claim.

## Ranked opportunities

1. **Preserve the selected prescription across follow-ups — implemented.**
   `App.Run` previously returned most `next_actions[].details.argv` unchanged,
   even when the originating request supplied `--config`. Whole-host doctor's
   subsystem rows likewise used static argv. An agent following that advice
   could inspect the default managed prescription instead of the selected one.
   The shared follow-up projection now retains explicit config selection when
   the destination accepts it, including fallback and declined-doctor rows.

2. **Keep class-specific diagnosis class-specific — implemented.**
   Storage doctor offered `storage plan` after `storage doctor --class NAME`.
   The suggested plan therefore expanded to every class. Follow-ups now retain
   `--class` where accepted, while keeping a producer's already explicit class.
   A journey test follows the emitted doctor action against a two-class fixture
   and verifies a one-class frozen plan. The command-table test covers selector
   support and the conformance matrix checks emitted config continuity.

3. **Make incomplete action templates explicit — follow-up.**
   Source initialization, acknowledgement and saved-plan suggestions still have
   placeholders in argv. A typed declaration of missing inputs would let agents
   distinguish an executable diagnostic from a template without interpreting
   prose. This needs a small schema decision covering all existing templates;
   this change deliberately preserves their current contract and authorization
   gates. It does not auto-execute or auto-approve any suggestion.

4. **Cover manifestless generated build products — separate comparison work.**
   [Issue #69](https://github.com/Git-on-my-level/hostctl/issues/69) records ignored
   Xcode products in registered worktrees that existing sentinels cannot express.
   Its measurements are reported evidence from the issue, not remeasured here.
   This is a meaningful reclaim opportunity, but extending deletion eligibility
   requires the vocabulary audit, safety gates, committed recipe and real-host
   comparison required by SPEC. Do not implement it as a host-specific branch
   or a broadened bounded-tree prescription.

## Contract and verification

The implemented changes are pure argument projection. Command grammar, exit
codes, envelope shape, destructive gates, plan canonicalization and existing
comparison evidence remain unchanged. Only explicit config/class selectors are
inherited; authorizing flags are never copied. Paths with spaces stay one argv
element. An action's own explicit target takes precedence. Config-source
commands still reject `--config`, and class-independent commands gain no class
flag. Calls with no explicit selection retain default resolution.

The same rules apply on headed macOS and headless Linux: the projection uses
the pure parser and needs no GUI, native probe, network request or filesystem
write. Tests cover every declared command, repeated calls with different
config roots, fallback/refusal actions, and the doctor-to-plan journey.
Run `make ci` for native macOS, Linux container, race, conformance and existing
comparison-bundle validation. This PR makes no new platform-parity claim.

Verification completed: `make ci` exited 0 using native Go 1.26.4 on macOS
arm64 and the repository's `golang:1.26` Linux amd64 container on the same
machine. Native and Linux Go suites, all 42 Python tests on each platform,
race checks, grammar/envelope/read-only conformance, existing comparison
bundles and credential scanning passed. The first test run caught an overlapping
root in the new fixture and the old test's unscoped-argv expectation; the fixture
was separated and the expectation was updated to the new SPEC §7 rule before
the successful full run.
