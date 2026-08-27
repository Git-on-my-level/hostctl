# m5 secrets class cutover — 2026-08-24

This record transfers the prescribed secrets metadata and attended-write class
to hostctl. Darwin Keychain remains the value authority. The record does not
turn hostctl into a value broker, environment injector, or file templater.

## Evidence admitted before ownership moved

- `m5-mbp-m6-20260824T045700Z.bundle.json` is complete: the incumbent and
  hostctl agree on all 12 names and presence states, and the audited
  read-and-discard doctor verified all 12 without recording a value.
- `linux-headless-m6-20260824T172213Z.bundle.json` is complete: owner-only file
  roundtrip and cleanup pass, while unavailable TPM2 sealing fails closed
  without substituting plaintext.
- `m5-mbp-m6-write-20260824T211217Z.bundle.json` is complete: a generated
  disposable Keychain records create, overwrite refusal, approved overwrite,
  exact Background-domain read after explicit unlock, unchanged user search
  list, and exact cleanup without emitting a value.
- Darwin and Linux CI passed after the accepted write fixture was committed.

Earlier incomplete write bundles remain refusal evidence. They are not counted
as acceptance and were not reinterpreted after the fact.

## Live ownership split

| Surface | Acting route | Retained authority |
|---|---|---|
| names and attributes | `hostctl secrets inventory` | Keychain item metadata |
| promptless presence | `hostctl secrets status` | Darwin Keychain |
| audited verification | `hostctl secrets doctor` | in-process read and discard in the Aqua security session |
| value read | no CLI surface | in-process adapter use only |
| create or rotate | `hostctl secrets set --ref NAME --attended [--overwrite]` with an inherited pipe | Darwin Keychain write and same-invocation exact readback |
| shell loader delivery | retained reviewed loader, invoked explicitly | consumer shell and Darwin Keychain |
| service liveness probes | direct reviewed probe after owner authorization | external service |
| Background login-Keychain delivery | unavailable in hostctl v1 | application-owned secure channel or attended Aqua launch |

The live prescription at config-source commit
`2c630a305fc423ab727c8a3ddd4da49dadd286ef` keeps the GLM access-control
claim at its measured assurance. The managed non-interactive shell is
secret-free. The former mode-600 plaintext compatibility file was removed and
new Background shells were verified to receive no GLM value.

## Reversal

Reversal parks hostctl secrets decisions and restores the installed incumbent
secret route for the exact class. It does not rewrite or delete Keychain items:
both routes name the same native authority. Before reversal, verify no
`secrets set` process holds the exclusive class lock; after reversal, compare
the complete 12-name presence projection again. Moving forward repeats the
hostctl doctor under the reviewed prescription.

The incumbent binary remains installed and re-enableable. Its deletion is not
part of this record. No secret value was rotated, copied to a file, logged, or
placed in argv or an environment by the cutover.
