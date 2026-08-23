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
