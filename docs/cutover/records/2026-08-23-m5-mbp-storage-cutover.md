# Host B storage-authority cutover — 2026-08-23

Owner named `hostctl` as the single storage cleanup authority on m5-mbp.
This record is the executed, reversible cutover. Hermes, models, VMs, Tailnet,
and machine-config apply were not transferred.

## Before

- Incumbent loaded: `gui/501/com.dazheng.mac-cleanup`
- Plist: `~/Library/LaunchAgents/com.dazheng.mac-cleanup.plist`
- Program: `~/machine-config/macctl cleanup auto --quiet` daily 04:15
- Last observed idle (`state = not running`), last exit 0
- hostctl unit absent

## Actions (in order)

1. Installed derived unit only (not loaded): `dev.hostctl.storage-auto.plist`
2. Enable while incumbent loaded: refused (`previous authority is still enabled`)
3. Applied frozen cutover plan `sha256:ca45ce9b5ee480950d29263ac2a26ddf4a3a60a990487ad5a08ec530d023b359`
   - bootout incumbent
   - parked plist at `~/Library/LaunchAgents/com.dazheng.mac-cleanup.plist.hostctl-cutover-disabled`
   - bootstrap `gui/501/dev.hostctl.storage-auto`

## After

- `launchctl print gui/501/com.dazheng.mac-cleanup` → not found
- Incumbent plist not in the auto-load path
- `gui/501/dev.hostctl.storage-auto` loaded, `state = not running`, calendar 04:15
- Program: `~/.local/bin/hostctl --config …/hosts/m5-mbp storage auto`
- Logs: `~/Library/Logs/hostctl/storage-auto{,.err}.log`
- `capabilities supervisor`: incumbent enabled=false; hostctl installed+loaded, not active

Binary: `0.3.0-dev` at `~/.local/bin/hostctl` (`hostctl-0.3.0-dev-eff00f64be7d`).
Prescription: hostctl-config `d27b85f`. Behaviour: `b4c5044`.

## Reverse

```sh
hostctl supervisor plan --operation reverse > /tmp/hc-sup-reverse.env.json
# write result object to a plan file, then:
hostctl supervisor apply --plan /tmp/hc-sup-reverse.plan.json
```

Reverse bootouts hostctl, restores the parked incumbent plist, and bootstraps
`com.dazheng.mac-cleanup`. Journals and the parked-file suffix are the
ownership evidence; reversal does not delete them beyond restoring the plist name.

## First real storage-auto ticks — 2026-08-24

The loaded hostctl unit has now run twice. These are real unit invocations from
`~/Library/Logs/hostctl/storage-auto.log`, not a manually pasted dry run.

The scheduled 04:15 invocation failed closed. One prescribed temporary root
contained `TemporaryItems`, which the launchd session could not traverse
(`operation not permitted`). The `all_roots_present` assertion failed, the
class became `indeterminate`, and `storage.auto` emitted
`storage_class_not_plannable`. It planned and removed nothing. No gate was
weakened to turn that refusal green.

After the prescription was corrected and applied at clean config commit
`19c65661c8015301692d5a8fcf5809d24235f250`, the 11:01 local unit invocation
succeeded. It evaluated `labelled-trash` and `os-temp-omi`, produced a complete
untruncated in-process plan, found zero eligible candidates, performed zero
actions, closed and reconciled the journal, and reported `mutated: false` with
exit 0. The error log remained empty. Live launchd state then reported
`runs = 2`, `last exit code = 0`, incumbent absent, and hostctl loaded but idle.

This proves the scheduled path really executes and that both refusal and
healthy-zero-work are loud typed outcomes. It does not prove useful reclaim;
that still requires a later tick with honestly eligible candidates.

## Live reversal exercise — 2026-08-24T17:56Z

The real reference host, not only the disposable VM, completed a reverse and
forward ownership cycle while both units were idle:

1. `supervisor plan --operation reverse` produced plan
   `sha256:089eee13c05df253744569912240340299001b76aa0f77208beb55b8d8a083e6`.
2. Applying it returned `mutated: true`, hostctl installed but unloaded, and
   the incumbent enabled but inactive. The apply envelope digest was
   `sha256:58cc457e7a8b7b28ccc980743e11f046253171715dd7f4824fbf774548c7b835`.
   A direct launchd snapshot found the incumbent and did not find hostctl.
3. A new `cutover` plan produced the original forward digest
   `sha256:ca45ce9b5ee480950d29263ac2a26ddf4a3a60a990487ad5a08ec530d023b359`.
4. Applying it returned `mutated: true`, hostctl installed and loaded but idle,
   and the incumbent disabled and inactive. The apply envelope digest was
   `sha256:d2b8fdbcf17246f27395b0e2febbde12bfeac3f2ac727ae19394b29aa6b3e863`.
   A direct launchd snapshot found hostctl and did not find the incumbent.

The final state is the same single-owner state as before the exercise: hostctl
is the loaded storage authority and the incumbent plist is parked, installed,
and re-enableable. At no point were both units loaded. Reloading the hostctl
unit reset launchd's live `runs` counter to 0 and `last exit code` to
`never exited`; the two earlier tick envelopes remain the durable run evidence
in the hostctl log.
