# Maintenance noise reconciliation — 2026-10-13

Source authority was confirmed from hostctl-config's
`shared/maintenance-monitor/README.md`: hostctl owns the reader and sibling,
the config repo owns the caller/prescriptions, and fleetctl deploy owns Air's
wrapper. This landing changes no live scripts, cron, config, or services.

The installed monitor's SHA-256 at capture was
`97fd0834b8bc91bf0e0f9b56da618181c517e7bc0084d308bb1c81394d734d9e`.
It matched `fix/alert-noise-policy` (`33df1be`) byte-for-byte and differed from
main (`e4c7840`). This change ports that delta plus `fix/alert-noise-v2`
(`7330793`) onto main, preserving main's unrelated storage/readiness fixes.
V2's 48-check escalation has been replaced with a continuous 48-hour clock.
No freshness prescriptions were changed.

## Retained evidence

`scripts/testdata/maintenance-noise-20261013.json` freezes the 50 retained cron
outputs from 2026-10-11 10:33:23 through 2026-10-13 11:34:01 (+07:00).
Only emitted maintenance lines were exported, plus eight separately captured
current bounded wrapper receipts. No credentials, command output, candidate
paths, or raw transcripts were copied.

The outputs contain 16 ALERT, 2 ROLLUP, and 1 RECOVERY lines. After independent
review tightened the quiet-path proof, counterfactual replay keeps **all 16
alerts**. The original 16-to-13 reduction was incorrect: bare
`whole_host:partial:blocked` means blocked execution, not proven retention.
The captured messages cannot establish safe retention, so none are suppressed.
Historical stale receipts also stay actionable: today's green receipts cannot
prove that a historical stale receipt was green. New explicit retention and
verified green-stale behavior are tested separately with receipt tests.

This is **not a complete chronological monitor replay**: silent runs contain no
host snapshots or previous policy state. The replay conditions each emitted
alert on the confirmation already established by the installed policy; emitted
transport-only alerts hold their recorded confirmation fixed. Silent runs
cannot establish the actual historical consecutive-dark streak. It does not fabricate
healthy observations for silent runs, recalculate rollup/recovery messages, or
predict a weekly page rate.

The captured Swift receipt is `failed` / `native_apply_failed`, native exit 3,
zero failed/uncertain counters, and one skip. A reader test replays that receipt
through source classification and two confirmation checks: it still alerts.
Counters alone therefore never retroactively turn this failure into safe work.

## Reproduce without touching the fleet

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_maintenance*.py'
PYTHONDONTWRITEBYTECODE=1 python3 scripts/replay_maintenance_noise.py scripts/testdata/maintenance-noise-20261013.json
python3 scripts/check_maintenance_identity.py --installed-dir "$HOME/.hermes/scripts"
```

The identity check should report drift before installation. Source reconciliation
and deployment remain separate steps. Hostctl should use its normal reviewed PR
landing; fleetctl's companion branch lands through its direct-main convention.
After both reviews, install the reader/sibling first, verify byte identity, then
replace only the reviewed Air wrapper while its incumbent job is idle. Preserve
all existing schedule, state, and lock identities, and verify the next natural
receipt and monitor result. No gateway restart is required.

## Validation

- Targeted maintenance suite: 51 tests passed; full script suite: 62 passed.
- `make ci`: all Darwin gates passed (builds, vet, Go tests, race tests,
  comparison-bundle validation, and tracked-text secret scan). The final
  `test-linux` gate could not run because the local Docker/OrbStack socket was
  unavailable. No daemon was started; native Linux validation remains required
  before landing.
- Companion fleetctl branch `ecoopt/maintenance-skips`, commit `6272b27`:
  `make check` passed, shell syntax passed, and all 41 isolated wrapper tests
  passed. The wrapper tests use a fake hostctl and temporary HOME.
- The read-only installation identity probe reported drift for both deployed
  reader files against this candidate, as expected before deployment.

## Independent review corrections

- Untyped wrapper partials (including post-mutation capacity and journal faults)
  retain both wrapper-outcome and native-exit faults. They never recover an
  active alert merely because failed/uncertain counters are zero.
- Only `partial:clear:retention:safety_retained|budget_deferred|safety_and_budget`
  is digest-only. Every blocked execution and no-progress streak remains
  actionable, even if it also carries a retention suffix.
- The companion wrapper requires every action to account for its summary and
  every skip reason to be proven retention. Probe failures/timeouts and missing
  actions cannot acquire a quiet typed reason.
- Fleetctl's branch started from remote main `3bc6c0f`, which GitHub still
  reported as main during this review. At review start local main `672232b` was older; concurrent fleet work may
  advance it independently. The
  unrelated staging commit is an ancestor, not part of the maintenance diff.
  If landing onto that older local base, cherry-pick only `6272b27` and the
  review-fix commit; do not merge the entire branch range. No history was
  rewritten and no unrelated staging proposal was reverted.

Review-fix validation: all 54 targeted maintenance tests and all 65 script tests
passed. `make ci` again passed every Darwin gate, then stopped solely at the
unavailable Docker socket for Linux execution. Fleetctl's full `make check`
and all 45 isolated wrapper tests passed; companion fix commit is `78102e4`.
For an exact maintenance-only landing, cherry-pick `6272b27` followed by
`78102e4` onto the coordinator's current fleetctl main. This excludes any
unrelated ancestor content and preserves concurrent main changes.

## PR landing review follow-ups

GitHub review found a pending-only fleet could receive a GREEN rollup. Rollups
now require explicit completed-green evidence and disclose truncated summaries.
Matching exit-2 typed budget deferrals stay classified as retention; mismatched
native exits still page. Transport escalation uses its own consecutive-dark
counter, reset by reachable/pending observations, rather than inheriting unrelated
maintenance failures. Targeted maintenance tests: 58 passed. The replay still
preserves all 16 emitted alerts, with transport confirmation held fixed rather
than inferred from silent-run history.
