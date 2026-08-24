# Secrets class cutover plan

This cutover is deliberately split by capability. The headed incumbent is
being retired as a product, but it remains installed and re-enableable until
hostctl replaces every secrets sub-surface. A green names comparison does not
authorize deleting the incumbent or pretending external loaders have moved.

## Authority map

| Surface | Authority after M6 comparison | Cutover condition |
|---|---|---|
| Reference inventory and promptless presence | hostctl | Recorded real-host name and state equality with no omitted or indeterminate reference |
| Read-and-discard integrity verification | hostctl | Every prescribed non-interactive reference is audited, retrievable, and meets its receipt/minimum checks without a value in output |
| New writes and rotation | hostctl, attended only | Native write fixture proves exact roundtrip, boundary refusal, overwrite gate, and local graphical session gate |
| External shell loaders and service probes | incumbent | Remains until hostctl has a separately reviewed external-brokering design; v1 has no value delivery surface |
| Pre-push content scanning | incumbent mechanism | Remains until an equivalent hostctl class is separately specified and compared |
| Delete | no hostctl authority | v1 has no delete verb |

## Forward sequence

1. Commit the comparison recipe before the run. Record attribute-only incumbent
   and hostctl inventories plus audited hostctl doctor output on the same headed
   host. Any missing name, changed ordering, prompt, timeout, journal failure,
   or secret-shaped byte in raw output blocks cutover.
2. Mark inventory, presence, and verification documentation and agent skills as
   hostctl-owned. Do not change or remove credential values; hostctl reads the
   incumbent-created Keychain items in place.
3. Keep existing-item receipts as `none` until each item is deliberately
   rotated through hostctl. A rotation is one reference, one attended invocation,
   with exact input on an inherited descriptor and `--overwrite` explicit.
4. Leave external loaders, service probes, and scanning routed through the
   incumbent. Their continued ownership is a named incomplete cutover, not two
   permanent products.
5. Re-run the recorded comparison and CI after any adapter, config schema,
   Keychain access, journal, or loader-boundary change.

## Reversal

Inventory and verification cutover mutates no credential, so reversal is to
stop invoking hostctl's secrets read surface and restore the preserved previous
hostctl binary if the adapter regresses. For a failed hostctl rotation, the
stored item is explicitly untrusted unless same-invocation verification
succeeded; recovery uses the credential issuer or operator-held recovery path,
never a value copied from hostctl output. The incumbent executable and its
loaders remain present throughout and can resume their previous read surface.

No forward or reverse step enables a supervisor, changes another host, clones a
host config repository elsewhere, or gives a fleet observer mutation authority.
Removing the incumbent is a later owner decision after external brokering and
scanning have their own hostctl implementations and recorded comparisons.
