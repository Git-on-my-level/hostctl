# Headless Linux M6 secrets findings

The isolated Linux guest is evidence for the headless half of M6; it is not a
new managed host and no hostctl supervisor or automatic storage run was enabled.
The current binary was installed through the ordinary plan-then-install path,
which preserved the previous binary as the installer rollback target.

## Runs

- `linux-headless-m6-20260824T172059Z` is intentionally retained with
  `complete: false`. The platform's `systemd-creds has-tpm2` probe truthfully
  exited nonzero for partial TPM2 support, but the first recipe treated every
  nonzero evidence command as an observation failure.
- `linux-headless-m6-20260824T172213Z` used the committed typed probe wrapper and
  is `complete: true`. All six status fields agree with direct filesystem
  metadata, and the structural storage inventory digest is unchanged across the
  window.

The disposable runner was captured both before and after the comparison. Each
run proved owner-only file creation, same-invocation byte comparison, refusal of
an ungated overwrite, a verified gated overwrite, a verified length receipt,
no value bytes in captured output or the hostctl journal, and exact-item
cleanup. The platform reported only partial TPM2 support; the
`hardware_sealed` reference therefore failed closed with
`secret_requirement_unsatisfied`, and no sealed or plaintext fallback item was
created.

This graduates the file backing on a headless Linux host and records the sealed
adapter's honest unavailable state on this host. It does not claim that a real
TPM2 seal/unseal roundtrip has been exercised; that requires a host whose live
`systemd-creds has-tpm2` result is usable.
