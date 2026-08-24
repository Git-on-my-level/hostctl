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
