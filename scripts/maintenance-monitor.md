# Maintenance reader source and installation identity

`maintenance_monitor.py` and its sibling `maintenance_sources.py` are owned by
this repository. The config repository supplies the caller and prescriptions;
fleet deployment scripts supply incumbent execution receipts. Neither the Skill
Hub nor the fleet observer owns this reader's behavior.

The reader distinguishes successful work, pending evidence, safety retention,
budget deferral, execution faults, and transport availability. Only partials with clear execution and explicit `safety_retained`,
`budget_deferred`, or `safety_and_budget` retention, plus green-but-stale
receipts, remain degraded rollup evidence. Bare partials, blocked execution
and every no-progress streak still page. Mixed
faults, failed or uncertain mutations, malformed evidence, and native scheduler
failures remain actionable. Four consecutive transport failures escalate once,
then daily. Continuous green-stale evidence escalates after 48 elapsed hours,
then daily. Pending or other observations break that clock; polling frequency
cannot advance it. No fault policy certifies backlog completeness or authorizes
cleanup.

## Verify an installation

After review and an explicitly authorized installation, copy both readers from
the same committed source. Preserve the existing caller, monitor state, cron,
cleanup schedules, and lock identities. Check the installation against that
source checkout:

```sh
python3 scripts/check_maintenance_identity.py --installed-dir "$HOME/.hermes/scripts"
```

The command writes nothing. Its JSON records the expected source commit,
whether either reader differs from HEAD, and expected/observed SHA-256 values.
Exit 0 means both installed files match; exit 1 means drift or unavailable
bytes. Retain that JSON in the existing operation record when installing, and
run the same check before reinstalling. Require a clean committed source for an
installation claim. The check attests file bytes, not a loaded process or an
authenticated release. It does not modify the binary installer.

## Receipt compatibility and rollout order

The fleet wrapper still emits schema 1 receipts and returns exit 3 for partial
work. Additive reasons `safe_skips` and `budget_deferred` identify native-success
safety skips and explicitly limited budget runs. Counts, native exit, observed
bytes, and `ok=false` remain visible. Install the reconciled reader before the
wrapper: older readers may page a native-success or exit-2 deferred receipt.
Do not relabel existing `native_apply_failed` receipts; they still page even
when their counters contain only skips. A subsequent native run must establish
new evidence.

`scripts/replay_maintenance_noise.py` replays retained alert evidence against
the current reader to show which alerts it preserves and which it suppresses.
