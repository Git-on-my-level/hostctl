---
name: Bug report
about: hostctl did something wrong or reported something untrue
labels: bug
---

If this bug could make hostctl delete data it should not, or expose a secret,
do not file it here. Follow `SECURITY.md` instead.

Issues are public. Command output names paths on your machine and carries a
host identifier, so replace anything you would not publish (paths, host ids,
user and repository names) before pasting it. Keep the structure and the
codes: those are what the report needs.

## What happened

<!-- What you ran, what you expected, and what happened instead. -->

## Version and host

Output of `hostctl version --verbose`:

```json
```

Output of `hostctl context`:

```json
```

## Envelope

The JSON envelope of the failing command, redacted as above, and its exit code:

```json
```

## Reproduction

<!-- The smallest prescription and command sequence that shows the problem. -->
