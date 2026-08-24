# m5 native services read comparison

The committed `m5-mbp-services-v1` recipe compared the candidate services class
with independent exact `launchctl print` observations on the headed reference
host. The recorded bundle is complete and structurally quiescent.

The acceptance run is `m5-mbp-services-v1-20260824T203000Z`; the earlier
`202000Z` run is retained as the pre-hardening observation. All 19 declared
fields agree. Both paths observed five loaded units, zero absent units, and five
satisfied expectations. The per-reference name, loaded state, and normalised
activity agree for encrypted-volume unlock, the application gateway, two
dormant model launchers, and the active power assertion.

No ownership moved in this comparison. Launchd remained the lifecycle authority
and neither observer loaded, unloaded, started, stopped, enabled, or disabled a
unit. The independent headless-Linux comparison is recorded separately.
Together the two acceptance runs graduate the read boundary; parking the
incumbent aggregate health wrapper still requires the live config-source update
and an exercised reversal window.
