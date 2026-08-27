# M6 headed write comparison findings

## 2026-08-24T17:48:55Z — attended gate timed out

The committed recipe at branch commit `e390ccf` passed its non-interactive
preflight before reaching Keychain:

- the disposable consumer entered the per-user `Background` audit session;
- it unloaded its exact one-shot definition afterward;
- hostctl and the incumbent both reported 12 prescribed references and 12
  present references;
- the normalized storage inventory digest was unchanged across the window.

The after-only write fixture then reached its first attended create and macOS
displayed the platform authorization dialog for installing the new item's live
decrypt ACL. The dialog was not approved before the recipe's 180-second evidence
deadline. The recorder killed the fixture, marked the bundle incomplete, and did
not run another attended fixture. This is refusal evidence, not acceptance
evidence.

After the recorder returned, an attribute-only platform query found the exact
fixture item absent. No fixture process, secret-set process, SecurityAgent, or
`dev.hostctl.m6-background-probe.*` unit remained. No second Keychain prompt was
created. The bundle and raw sidecars are retained so the failed human gate is
not rewritten as a successful or missing observation.

The headed write class remains uncut. A future recorded attempt requires a new
explicit operator authorization because the one-prompt budget for this attempt
has been consumed. The recipe must still run its non-interactive Background
preflight before any attended mutation, and denial or timeout must continue to
fail closed without a retry.

## 2026-08-24T21:00:00Z — live rotation recipe refused

Bundle `m5-mbp-m6-write-20260824T210000Z.bundle.json` is incomplete and remains
refusal evidence. Its precommitted recipe still required a live same-value GLM
rotation and Background exact read. The attended fixture exited nonzero, so the
recorder marked the after observation uncaptured and did not treat the run as
acceptance. The structural storage digest remained unchanged, and the raw
sidecar contains only the typed capture failure and value-free observations.

The next recipe deliberately narrowed acceptance to a generated disposable
authority. That is a contract correction, not a retry until green: it stops
claiming that an item ACL can erase the login Keychain security-session boundary.

## 2026-08-24T21:12:21Z — promptless authority boundary accepted

Bundle `m5-mbp-m6-write-20260824T211217Z.bundle.json` is complete. The
precommitted recipe compared 12 incumbent references with 12 hostctl
references and found all 12 present on both sides. The storage identity digest
was identical before and after the window.

The write fixture used a generated disposable Keychain and password, neither
of which entered the user's Keychain search list. It proved native create,
overwrite refusal, approved overwrite, and an exact-byte native read from the
per-user Background audit session after that process explicitly unlocked the
disposable authority. Its typed output also recorded no value in output, exact
Keychain deletion, removal of the one-shot launchd unit, and an unchanged user
search list.

This run does not claim that a Background process can unlock the login
Keychain. The earlier live-item attempt established the opposite on this host:
an item-level same-user decrypt ACL does not erase the login Keychain's
security-session boundary. Inventory, attribute-only presence, Aqua-session
verification, and the attended write implementation are accepted together
with the existing headed read bundle. A login-Keychain consumer in the
Background domain remains on its incumbent or native rollback path until it
has separate exact-byte evidence. No live reference was rotated and no
login-Keychain value was changed in this run.
