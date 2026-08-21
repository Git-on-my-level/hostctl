# Finding: the incumbent's scratch classes are not provably disjoint

Recorded 2026-08-21, from an attempt to close the second of Host B's two
missing classes.

## What happened

Host B's incumbent prescribes an unlabelled-scratch review class alongside a
labelled-disposable auto class. Both name the same scratch directory as a root.
Translating the review class into `hostctl`'s v2 schema and running
`storage doctor` against it produced, immediately:

```
config_cross_class_root_overlap
classes "labelled-trash" and "scratch-unlabelled" declare overlapping roots
```

The prescription is refused as `malformed` and no command will act on it.

## The overlap is real, not a validator artifact

- The labelled class claims the scratch root to depth 5 and selects by a name
  glob.
- The unlabelled class claims the same root at depth 1 with `all_children`.

A directory at depth 1 whose name matches the labelled glob is therefore
claimed by both: by the labelled class through its glob, and by the unlabelled
class through `all_children`. One class is automatic and the other is review, so
the same path is simultaneously auto-reclaimable and hold-for-review.

The incumbent resolves this implicitly — a name that matches the labelled
pattern is understood not to be "unlabelled". That understanding lives in the
reader's head, not in the document.

## Why `hostctl` cannot simply copy it

`hostctl` has no cross-class ordering, precedence, or fallthrough, and §2 makes
that an enforced hard-stop rather than an unimplemented feature. Class
precedence is exactly the "first matching rule wins" semantics that turns a
prescription into a program, and it is the mechanism by which a reviewer can no
longer tell what a document does by reading it. So the disjointness that the
incumbent leaves implicit has to become explicit, or the two classes cannot
coexist.

## What is missing from the vocabulary

Scope can exclude by exact name (`exclude_names`) but not by pattern. The
unlabelled class needs to say "every child of this root **except** those whose
names match the labelled patterns", and today it cannot.

The natural fix is an `exclude_globs` member on a root, mirroring the existing
`name_globs` selection syntax. It is Scope, not Gates, so §10.2's monotonicity
rule is untouched: it narrows what is discovered, is enumerable, and is
auditable in the same flat region a reviewer already reads. It is a small
addition and it belongs in the v3 major (SPEC §11.4) rather than in a later
one.

## Status

Blocked pending that vocabulary addition. The prescription change was reverted
rather than committed, because a committed prescription that no command will
accept is worse than an absent one.

This is direction-2 machinery working as intended: the overlap has presumably
existed on that host for as long as both classes have, and nothing surfaced it
until a second implementation tried to state the same policy explicitly.

## Update, 2026-08-21: `exclude_globs` was necessary but not sufficient

With `exclude_globs` implemented, the translated class was re-linted and is
**still refused**, correctly.

The labelled class selects by name glob *and* by disposable marker. Marker
selection is unbounded: a marker may appear on any child of the root, so no
name-based exclusion can prove the two classes cannot claim the same entry. The
overlap is real — under the incumbent's own policy a marked directory at depth 1
is simultaneously auto-reclaimable and held for review.

The vocabulary-shaped answer is `exclude_markers` on a root, mirroring
`exclude_globs` and reusing the marker machinery that already exists for
`protect_markers` and `disposable_markers`. The unlabelled class then states
"every child except those bearing the disposable marker", the two classes become
provably disjoint, and no policy changes on either side — an implicit
disjointness becomes explicit, which is the same move `exclude_globs` made.

Like `exclude_globs` it is Scope rather than Gates, purely additive, and
therefore minor under §10.5.

The alternative — dropping marker selection from the labelled class — changes
what that class reclaims and is an owner policy decision. The vocabulary
addition changes nothing about what either class does and is not.
