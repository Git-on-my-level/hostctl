# VM storage cutover / reversal rehearsal

This is a **rehearsal**, not a Host B cutover.

It proves the ordered pair on a disposable guest:

1. Mutating `storage apply` against a frozen plan
2. Dry-run replay is `already_absent`
3. Reverse: the fixture can be restored; `hostctl` auto is **not** scheduled;
   no incumbent cleanup unit is disabled

It does **not**:

- disable `macctl cleanup` on any laptop
- enable a `hostctl` supervisor unit
- reclaim `/var/tmp` or any live OS temp class
- run on Host B

## Order (SPEC §12)

Forward: record candidate set → apply frozen plan → verify targets gone.
Reverse: do not enable `hostctl` auto → restore the fixture → leave any
incumbent unit (if one existed) enabled. Reversal changes acting authority,
not journals. On a guest with no incumbent there is nothing to re-enable;
the proof is that we never scheduled `hostctl` auto and never touched the
laptop's `macctl`.

## How to run

On the host, with `TART_HOME` set and `hostctl-linux-01` running, copy a
current `hostctl` into the guest and run:

```
sh scripts/cutover/vm-rehearsal.sh
```

The script writes `docs/cutover/records/` only when invoked with
`RECORD=1` from a checkout. Default is guest-local evidence on stdout.
