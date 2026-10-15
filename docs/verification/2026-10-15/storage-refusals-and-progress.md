# Storage refusal persistence and cross-class progress

## Incident evidence and access limits

The report concerns main `22dc484925f0c597f931d809a58997eb6c33e301` installed
on m5. User-supplied evidence:

- 40 removal-refusal records, including 36 volatile claims, measurement-limit
  failures and timeouts. These stayed bound to unchanged candidate digests.
- Receipt `2026-10-15T09:26:15Z`: 559 matched / 133 eligible worktrees;
  32,999 eligible go-build-cache candidates; 375 applied actions, no removed
  worktree roots, zero observed bytes; `infra_error` / `inspect_no_progress`.
- Three preceding passes removed 18–25 roots with approximately 520 actions.
- Automatic item limit 500, byte limit 200 GiB, largest-candidate selection,
  plan lifetime 30 minutes.

Read-only SSH attempts from the m1 workspace could not resolve aliases `m5`
or `m5-mbp`. The configured Tailnet roles document identified the laptop
endpoint and account; that endpoint was reachable but rejected authentication
(`Permission denied (publickey,password,keyboard-interactive)`). No runtime
state or host configuration was changed. Receipts and logs were not obtained.
These counts are supplied incident evidence, not an independently recorded
host comparison or a claim of tool parity.

## Findings verified against code

1. Apply wrote every judged removal error except recognized context timeouts
   into the content-digest ledger. A late active claim, traversal failure or
   unavailable authority therefore became a durable veto unrelated to content.
2. Planning resets item/byte accounting for each class. Cache admission does
   **not** consume the worktree class's 500-item budget. Apply defaults its item
   allowance to the complete artifact's action count.
3. Largest-first previously sorted candidates only within a class. The planner
   appended classes lexicographically and apply consumed the resulting list
   under one plan-expiry deadline. Consequently small cache actions could run
   before all worktrees and spend that deadline. This is a verified starvation
   mechanism, not a proven reconstruction of the inaccessible receipt.

The revised fix classifies typed source codes, with an explicit transient-code
allowlist and persistent unknowns. Ledger schema 2 never reclassifies diagnostic
text. Schema 1 migration ignores only unambiguously transient rows, without
filesystem mutation. Post-native-command failure retains mutation uncertainty.
Largest-first plans now order complete action groups across classes by their
frozen planned byte charge; per-class admission ceilings remain unchanged.
A new batch order identifier preserves validation of historical artifacts.
No hostctl-config change is needed for these defects.

## Regression evidence

- Legacy and new ledger records: claims, open handles, deadlines, traversal
  limits and judgment/authority outages do not persist when explicitly coded.
  Unknown codes and uncoded errors persist. Credential, ignored-content, salvage
  keepers, unsupported untracked file types and dirty non-force Git refusals do.
- Legacy read is byte-for-byte nonmutating. Evaluation and apply-time recheck
  admit an unchanged tree despite old transient records.
- Actual dirty-worktree removal refusal retains content and registration and records a
  persistent refusal.
- A synthetic plan with 133 leftover worktree roots and 501 cache files admits
  all 133 roots plus 500 cache files, executing all roots first.
- Global ordering preserves tree-before-administrative actions. Validator
  accepts the new byte order and rejects a cache-first rearrangement.
- Automatic execution with a shared deadline expiring at the second action
  removes the larger directory candidate and reports positive measured bytes
  before the cache action is deferred. This tests execution, not just sorting.

## Evidence still needed for exact incident attribution

Read the complete receipt for the timestamp above and its enclosing run, the
corresponding apply journal/action reasons and rotated journals, and the
storage-auto logs from `~/Library/Logs/hostctl/`. In particular compare
per-class planned counts, action order, `skipped_gate` / `skipped_in_use` reasons,
apply budget stop reason, and action timestamps against plan expiry. Those
would distinguish deadline starvation from late claims or other rechecks in
that particular run. Eligible does not override a fresh safety refusal.

## Local validation

`go test -p 4 ./...` passed on the native Darwin toolchain. `make ci` passed
its Darwin build, Linux cross-build, format, vet, Go tests, script tests, race
suite, recorded-bundle validation and secret scan. It then failed at the Linux
container suite because the configured Docker daemon socket was absent. Linux
runtime validation remains outstanding; no compatibility shim was used.
The final full pre-push result is recorded in the pull request.


## Structured refusal redesign after review

The initial text allowlist was insufficient: it dropped credential/salvage
keepers, let words inside paths override content refusals, and reclassified
512-byte truncated diagnostics on read. It has been replaced rather than
extended. `internal/removalrefusal` carries typed source codes through `%w`
wrappers and `errors.As`. Native Git removal, patch/index/filter/salvage keepers,
ignored-content capture and final gates preserve their codes; deadline sentinels
and bounded traversal errors retain dedicated transient codes. Existing coded
gate-protocol results are decoded at the producer boundary, independently of
paths or diagnostics inside their detail.

Only the explicit transient-code allowlist is deferred. Unknown errors and
unknown codes are sticky. Schema 2 stores the code independently of bounded
human-readable detail. Schema 1's absent/generic code receives conservative
migration: recognized persistent phrases veto expiry; only a leading transient
gate code after known wrappers or the specific traversal-limit diagnostic may
expire. Ambiguous or already-truncated legacy records remain sticky. No read
rewrites the ledger.

Additional regressions exercise every allowed transient code, unknown codes,
legacy rows with absent/generic codes, wrapper preservation on delivered and
patch-salvage paths, source codes for index/filter/staged-content keepers, and a
real non-force Git refusal at a path longer than 512 bytes containing `timeout`
and `open file`. An apply integration test introduces an ignored credential
after salvage, proves the judgment digest did not change, and verifies that the
next exact-target recheck consumes its persistent credential refusal.

The follow-up native test run uses a `.noindex` temporary fixture directory.
An earlier CI attempt's lsof diagnostic identified Spotlight's
`mdworker_shared` holding a fixture file open; the native gate correctly kept
the tree. The fixture directory avoids indexing without replacing native
Git/lsof or changing any safety gate. `go test -p 4 ./...` passed there with
the final source. Final CI/pre-push results are recorded in the pull request.
