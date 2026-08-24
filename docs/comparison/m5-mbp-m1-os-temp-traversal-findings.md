# m5 os-temp traversal follow-up

The first scheduled `storage auto` run failed closed because the platform-owned
`TemporaryItems` directory below the Darwin user temp root was visible but
could not be opened. The incumbent's `os.walk` traversal silently omitted that
subtree. Hostctl does not generalise that behavior into “ignore permission
errors”: the reviewed m5 prescription at commit `19c6566` excludes the exact
authority-owned name before descent.

After applying that prescription, an invocation through the actual LaunchAgent
completed at `2026-08-24T15:01:37Z` with exit 0. It planned both automatic
classes, reported no indeterminate root, had no truncation, and found zero
eligible actions. That run proves the supervisor environment and traversal fix;
because it reclaimed nothing, it is not evidence of effective reclaim.

Two comparison windows were then recorded and retained:

- `m5-mbp-m1-os-temp-traversal-20260824T150252Z` was indeterminate because one
  short-lived Omi runtime directory disappeared between plan A and plan B.
- `m5-mbp-m1-os-temp-traversal-20260824T150340Z` was indeterminate because one
  runtime directory disappeared and another appeared during the window.

Both windows preserved structural APFS identity, and neither reported the
protected subtree as a traversal error. They do not establish incumbent parity:
the class remained live and the candidate-atomic comparison gate correctly
refused a verdict. A later quiet window is still required for that claim.
