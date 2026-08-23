## M4 supervisor comparison — m5-mbp

Captured 2026-08-23 after recipe commit `48ef868`. This was a read-only run:
the incumbent was not booted out, the derived unit was not installed or loaded,
and no `supervisor apply` command ran. `cmp` proved the captured incumbent plist
was byte-identical to the live file. `plutil -lint` accepted both captured
plists.

Raw evidence:

- incumbent plist: `sha256:c5d1cb5cf87d34881f023f86c9fae3601ba800ba2d890f27acdf806371ff6dd1`
- derived plist: `sha256:3ee9e092f24a30a4f939ad4132cf5139604c297e8b1482fa0e52a11bd711f43a`
- incumbent launchctl state projection: `sha256:6188e20ef992094b19f4c7c4c0814b1fe34c41f0a6ef5c61afccc8def9776f58`

`TestRecordedDarwinArtifactMatchesDerivation` prevents the captured derived
plist from drifting away from the adapter's pure result.

| Field | Incumbent | Derived hostctl unit | Verdict |
| --- | --- | --- | --- |
| Schedule | Daily 04:15 local, `StartCalendarInterval` | Daily 04:15 local, derived from `schedule.hour/minute` | Equal |
| Arguments | `/Users/dazheng/machine-config/macctl cleanup auto --quiet` | `/Users/dazheng/.local/bin/hostctl --config /Users/dazheng/Library/Application Support/hostctl/config-source/checkout/hosts/m5-mbp storage auto` | Deliberately different authority and contract; both are bounded one-shots |
| Environment | Explicit PATH including user and package-manager bins | Explicit system-only PATH | Property retained; narrower value is deliberate because every executable is absolute |
| Working directory | Not declared (launchd default) | `/Users/dazheng` | Derived unit makes the execution context explicit; no relative argv or output path depends on it |
| Priority | `ProcessType=Background`, `LowPriorityIO=true` | Same | Equal |
| Logs | `~/Library/Logs/machine-config/cleanup{,.error}.log` | `~/Library/Logs/hostctl/storage-auto{,.err}.log` | Deliberately separate ownership; hostctl does not write into the incumbent's log tree |

No incumbent property in the comparison set is absent from the derived unit.
The live observation reported `active count = 0` and `state = not running`, but
the unit remains loaded in `gui/501`; therefore the single-authority gate must
and does refuse enabling hostctl today.
