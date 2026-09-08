# Linux system-scope native absence comparison

The 2026-09-08 22:08 UTC comparison on metrics-01 is complete. Both declared
fields (`available`, `loaded`) agree with native systemctl as the nonroot
owner: the manager is readable and both derived timer and service are absent.
The structural filesystem inventory remained unchanged. No services, installed
binary or live enrollment changed; the candidate and config were isolated.

Recipe 485937e was committed before this run. The remote copy was outside Git;
its SHA-256 in the bundle matches the committed recipe:
`100ca72bb1eeac6a7c140668b6a38c9486b2deba46203a192b56072fd05d8957`.
The first harness failure from an inapplicable Darwin inventory pointer is
retained separately; it produced no acceptance bundle.

This proves negative native observation, not positive installed execution,
unit installation/reversal or persistence after reboot. System apply remains
unavailable. The production metrics collector and timers were untouched.
