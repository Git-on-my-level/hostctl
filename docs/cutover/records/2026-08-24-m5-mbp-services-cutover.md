# m5 retained native services cutover — 2026-08-24

This record transfers the five-unit service-health projection to hostctl.
launchd remains the lifecycle authority; hostctl does not load, unload, start,
stop, or rewrite any native unit through the services class.

## Evidence

- `m5-mbp-services-v1-20260824T203000Z.bundle.json` is complete and agrees with
  direct `launchctl print` observations for all five exact units.
- `m5-mbp-services-ownership-v1-20260824T212007Z.bundle.json` records hostctl
  observation, exact aggregate-incumbent park, exact plist reversal, second
  park, and an unchanged healthy five-unit projection throughout.
- The final incumbent state is parked. Its exact plist remains present and
  re-loadable. No other launchd unit was touched by the ownership window.

## Acting owner and reversal

Hostctl owns only the prescribed observation and health decision. launchd and
the reviewed native source plists own lifecycle. The frozen aggregate
`com.dazheng.mac-health` unit is not an active second observer.

To reverse, first verify the five native units directly and verify no competing
aggregate observer is loaded. Bootstrap only the retained exact incumbent
plist, repeat the direct five-unit projection, and record the owner change.
Forward cutover bootouts only that exact incumbent label and repeats
`hostctl services doctor`.

The ownership reversal has already been exercised on the real host. The
incumbent remains installed and re-enableable; deletion is outside this record.
