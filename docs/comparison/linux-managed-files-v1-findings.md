# Headless Linux managed-files v1 comparison findings

The recorded disposable Linux comparison is complete and agreeing.

- The fixture exercises one current exact link, one absent target, and one
  collision with an unmanaged regular file.
- All three names, source digests, and typed states agree between hostctl and
  independent direct filesystem observations across all 15 predeclared fields.
- Both sides observed three references: one current, one absent, one collision,
  zero wrong links, and zero missing sources.
- The structural Linux storage-inventory digest was identical before and after
  the comparison window.
- The container used a fixed synthetic machine ID, a read-only source authority,
  and a separate clean config repository. It enabled no supervisor or hostctl
  automation.

Together with the headed-Darwin bundle, this accepts the portable managed-files
v1 read contract only. It does not authorize mutation or claim durability from
a disposable container.
