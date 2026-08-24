# Headless Linux packages v1 comparison findings

The recorded disposable Debian comparison is complete and agreeing.

- The reviewed fixture prescribed three dpkg identities: certificate roots,
  the version-control client, and the secure-shell client.
- All three logical names, `deb` authority kinds, and presence states agree
  between hostctl and an independent direct `dpkg-query` projection.
- Both sides observed three present and zero absent references across all 12
  predeclared comparison fields.
- The structural Linux storage-inventory digest was identical before and after
  the comparison window.
- The container received a fixed synthetic machine ID solely to exercise the
  host-binding contract. Its config lived in a separate clean Git repository.
- No package installation, metadata refresh, network-bearing package command,
  supervisor unit, or hostctl automation was enabled.

Together with the headed-Darwin bundle, this accepts the packages v1 read
contract only. It does not authorize package mutation or claim that a
disposable container proves durability properties of a long-lived Linux host.
