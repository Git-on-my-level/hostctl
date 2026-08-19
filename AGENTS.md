# Repository instructions

This repository implements a portable host operation contract.

When changing code or design:

- Preserve existing host authorities. `hostctl` wraps and standardises the
  mechanisms a host already has; it does not replace launchd, APFS, Keychain,
  systemd, or a host's own config repo.
- Do not add a second desired-state store. Desired state lives in the per-host
  config repo. This repository holds behaviour, not machine facts.
- Never claim a capability an adapter can only infer. If the adapter cannot
  verify it on this host, its status is `degraded` or `unavailable`, with a
  constraint saying why.
- Capability constraints must carry assurance, not just availability. Two
  adapters that both "support" a verb with materially different security or
  durability properties must be distinguishable without reading source.
- Make every behaviour deterministic without requiring a model to remember
  policy. If a rule matters, it is a gate in code with a test, not a sentence in
  a document.
- Define JSON shapes, exit behavior, idempotency, and failure semantics
  alongside compact agent-facing text.
- Read-only commands perform no hidden network or filesystem mutation.
- Fail closed. An error, a timeout, or an ambiguous probe means "not safe", never
  "safe to proceed".
- Every destructive step re-verifies its own gates immediately before acting, on
  the exact path it is about to touch.
- No silent caps. A run that stopped early because of a limit, a deadline, or a
  budget says so in its output.

Before accepting a design change, check it against both a headed macOS host and
a headless Linux host. A design that only works where a human can approve a GUI
prompt is not done.

Run `make ci`. Do not claim parity with an existing tool without a recorded
comparison run on a real host.
