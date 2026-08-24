# Headless Linux native services comparison

The committed `linux-services-v1` recipe ran inside a disposable Debian systemd
container with a real per-user systemd manager. The acceptance run is
`linux-services-v1-20260824T203100Z`; the earlier `202300Z` run is retained as
the pre-hardening observation.

All 13 declared fields agree with an independently compiled direct-systemctl
observer. Both paths report three exact references: one running unit, one
loaded dormant unit, and one authoritatively absent unit. Counts agree at three
total, two loaded, one absent, and two satisfied. Per-reference name, state, and
normalised activity also agree.

The absent fixture matters: it proves the adapter distinguishes an
authoritative `LoadState=not-found` answer from a command failure. The class
reports the former as absent and doctor fails for that reference; the latter
makes the whole observation indeterminate. No systemd unit state was mutated by
either observer. The disposable container was stopped and removed after its
bundle was copied and validated.
