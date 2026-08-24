# Design: the secrets class — headed and headless together

Status: implemented and adopted normatively in SPEC §13. The committed m5
comparison records equal names and presence for all prescribed references plus
successful audited verification. Inventory, presence, and verify may therefore
move class-by-class under the reversible cutover plan; attended writes and
external value delivery remain separately gated.

The owner's instruction is that secrets management work in `hostctl` and be
*better* than the incumbent's — the bar is demonstrable improvement, not
parity, and §14 of this document says concretely where the improvement is
rather than asserting it.

SPEC §13's deferral is not waived here; it is the work. The class was deferred
because its incumbent implementation depends on an interactive session that
cannot exist over SSH, and a first cut derived from it alone would encode "a
human is logged in" as an assumption. This document therefore designs the
headed and the headless adapter together, and every interface fact below is
checked against both before it is proposed.

## 1. What the class is for, and what it is not

The secrets class gives `hostctl` a typed way to answer, per host: which
credentials is this host prescribed to hold, are they present, are they
retrievable right now, how well are they protected, and did anything read
them. Its first real consumer already exists: the worktree design's
`change_request_probe` (docs/design-worktree-class.md §5.5) needs a service
credential on an unattended schedule, and currently reports that need as an
unfunded gap.

It is deliberately **not** a general credential broker in v1. `hostctl` does
not export secrets to other tools, does not template them into files, and does
not exec consumers with injected environments. The v1 consumers of a secret
value are `hostctl`'s own compiled probes, in process. §10 states why, and the
external boundary does not weaken it: an outside consumer may read the platform
credential authority directly under that authority's own access policy. That
is consumer-native access, not a hostctl value-delivery surface.

It is also **not** a destructive class in v1: there is no delete verb, and
overwrite — the one destructive thing a write can do — is gated (§9). This is
"earn the right to mutate" applied to a class where the mutation destroys
something that cannot be re-observed: an overwritten secret value is gone in a
way no comparison bundle can check afterward.

## 2. Decision summary

1. **Five capabilities**, refining §13's sketch: `secret_list`,
   `secret_presence` (renaming `secret_probe` for precision), `secret_verify`
   (new: retrievability proven by an audited read-and-discard), `secret_get`
   (in-process consumers only; no CLI surface emits a value, ever), and
   `secret_set` (attended; roundtrip-verified; overwrite-gated). (§4.)
2. **Presence, retrievability, and lock state are three typed answers**, not
   one. A presence check reads attributes only, can never prompt, and is never
   an access; retrievability is a separate, explicit, audited verb; a locked
   store is its own state, not a failure. (§5.)
3. **The headless adapter is designed first-class**, with three honest
   shapes: a hardware-sealed store where the platform offers one, an
   owner-only file store whose weaker assurance is typed rather than hidden,
   and a loud `unavailable` where no non-interactive retrieval exists. (§6.)
4. **Silent-wrong-success is made structurally impossible** by a conformance
   obligation on every adapter: every write is read back and byte-compared in
   the same invocation, no adapter path may bypass it, value-delivery
   channels with unverified capacity are forbidden, and write receipts let
   later reads re-verify integrity. (§9.)
5. **The value never touches anything that persists or prints**: not plans,
   journals, envelopes, capability evidence, error messages, logs, argv, or
   child environments — enforced structurally (the value never enters a
   serializable type), not by output filtering. (§10.)
6. **A minimal access journal exists**: who read which reference, when, from
   which command — never what was read. Presence checks are not accesses.
   Journal write failure fails the access closed. (§11.)
7. **Doctor asserts effects, not mechanisms**: the reference is present, the
   protected store is actually unlocked, the value is actually retrievable
   (where that can be proven without a prompt), and the receipt still
   matches — availability is never reported as assurance. (§12.)
8. **References are named indirection**: a prescription names a reference;
   rotation changes the store, never the prescription digest. (§13.)
9. **Independent schema, `secrets-config` v1** — this class does not ride the
   storage v3 major and shares nothing with it but the §10 skeleton. (§13.)
10. **Outside consumers stay native** — hostctl inventories, verifies, and
    rotates a reference, while an outside process reads the platform authority
    directly. A claimed non-interactive boundary graduates only after an
    independent process proves exact readback without output or a prompt. (§16.)

## 3. The graduation problem, answered honestly

SPEC §3 admits a class only when two independent implementations exist to
derive its interface from. Secrets has one incumbent. This design does not
pretend otherwise; it states what stands in for the second implementation and
what that substitution costs.

The second derivation source is the **headless platform authority**: the
credential facilities a headless host actually offers (kernel-held keys,
hardware-sealed files, plain permission-bounded files), which are independent
of the incumbent in origin, mechanism, and assumptions. §13's own deferral
logic implies this: the danger it names is deriving from the headed incumbent
alone, and the cure it names is designing both adapters together. Every
interface fact in §4–§5 was tested against both shapes: a fact only one shape
can express (an interactive unlock prompt; a hardware seal) appears as a
typed constraint, never as an assumption of the class.

The cost: this is derivation from one incumbent plus one platform, not from
two incumbents, and the compensating controls are the ones `PLAN.md` already
imposes — a recorded real-host comparison against the incumbent before
anything depends on the class, and no mutation until it is earned. The
interface freezes only after both adapters exist and both are recorded on
real hosts.

## 4. Capability surface

Refines §13's sketch. All five are per-adapter capabilities under §4's
assurance rules; the constraint tables below are the required keys — an
adapter cannot omit an inconvenient one and still report `supported`.

**`secret_list`** — enumerate the store's items as references and attributes.
Never reads a value. Constraints: `backing` (basis `probe`),
`enumeration_scope` (whole store vs. prescribed references only, basis
`implementation`).

**`secret_presence`** — does this reference exist? Attributes-only by
contract: it MUST NOT read the value, MUST NOT be able to trigger an
authorization prompt, and is never recorded as an access (§11). Constraints:
`prompt_risk` (MUST be `false` with basis `implementation` for the capability
to be anything but `unavailable` — an adapter that cannot check presence
without prompt risk has no presence capability), `attribute_source`
(basis `probe`).

**`secret_verify`** — is this reference retrievable *right now*, and is the
stored value intact? Performs a full retrieval in process, compares against
the write receipt where one exists (§9), discards the value, and reports only
typed facts: retrievable, value length, receipt match. It is an access and is
journaled (§11). In a context where retrieval would require interaction it
MUST refuse with `would_prompt` rather than prompt — verification never
manufactures a human gate on its own authority. Constraints: `prompt_risk`
(basis `implementation`), `receipt_check` (basis `implementation`),
`requires_interactive_session`.

**`secret_get`** — retrieval for `hostctl`'s own in-process consumers only
(§10). No CLI verb exposes it; it exists as the capability a compiled probe
(the first being `change_request_probe`) draws on, and its assurance is what
that probe relays into its own constraints. Constraints: `backing`,
`hardware_backed`, `encrypted_at_rest`, `access_control` (who else on this
host can read the item: `any_same_user_process` / `caller_scoped` /
`user_presence_required`), `requires_interactive_session`, `unlock_state`
(`unlocked` / `locked` / `not_applicable`, basis `probe`), `prompt_risk`.

**`secret_set`** — attended write, roundtrip-verified (§9), overwrite-gated,
journaled. Constraints: everything `secret_get` carries, plus
`write_verification` (MUST be present with basis `implementation`; an adapter
without it has no `secret_set` at all rather than a degraded one — an
unverified write channel is not a weaker write, it is the measured bug),
`max_value_bytes` (the verified capacity of the write channel, basis `probe`
or `implementation`, never inferred).

Legitimate bases, and the §13 discipline extended: `hardware_backed` and
`encrypted_at_rest` are only ever `probe` or `implementation` — a config or
inferred value for either is the exact silent downgrade §4 exists to refuse,
and `unknown` is permitted but caps the capability at `degraded`.
`requires_interactive_session` is `implementation`. `unlock_state` is `probe`
and expires fast. On a headed host outside an interactive session,
`secret_get`, `secret_verify`, and `secret_set` against a session-bound store
are `degraded` at best and `unavailable` where the store cannot open at all;
none of them is `supported` merely because the CLI accepts the verb.

## 5. Presence versus retrievability versus locked

The incumbent's best property, kept and typed. Three distinguishable claims,
mapped to distinct mechanisms so they cannot blur:

- **`present_unread`** — the reference exists; nobody looked at the value.
  Produced by `secret_presence`. No value read, no prompt possible, no access
  record. This is what routine health checks, `status`, `inventory`, and
  most of `doctor` use; those commands MUST NOT escalate to retrieval.
- **`retrievable_now`** — the reference exists and a full read just
  succeeded, non-interactively, within budget; the value was discarded in
  process. Produced by `secret_verify` only, always journaled, never implied
  by presence.
- **`present_locked`** — the reference exists but the store's current state
  would require an unlock or a human to read it. Produced by combining
  attribute presence with the promptless store-state probe behind
  `unlock_state`. This is a typed state, not an error and not `absent`.
- **`absent`** — the store answered and the reference is not there.
- **`indeterminate`** — the store could not be consulted (timeout, denied,
  ambiguous). Never collapsed into `absent`; VISION principle 4.

Escalation between these states is always an explicit caller decision.
Nothing in the class turns a presence question into a read because a read
"would be more informative", and nothing reports `retrievable_now` from a
cached earlier read — retrievability is a live claim or it is not made.

## 6. The headless adapter — the crux

What a scheduled one-shot with no TTY and no GUI session can honestly do,
stated per host shape. The rule above all: assurance is typed, and where no
honest retrieval exists, the answer is a loud `unavailable` with evidence —
a fiction that unattended runs "probably" have access is precisely the
assumption this class was deferred to avoid.

**Shape 1 — a hardware-sealing facility exists** (a TPM or equivalent the
platform exposes for sealing data to this machine). Adapter
`secrets/linux-sealed` (illustrative id): values stored as files sealed to
the hardware root, decryptable non-interactively by an owner process on this
exact machine, never readable off-machine. `secret_get`: `supported` or
`degraded`, `hardware_backed: true` basis `probe` (the seal is verified by a
seal/unseal roundtrip at probe time, not inferred from device presence),
`encrypted_at_rest: true` basis `implementation`,
`requires_interactive_session: false`. This is the shape that beats the
incumbent outright: non-interactive *and* hardware-backed, a combination the
incumbent cannot produce at all.

**Shape 2 — no hardware facility; an owner-only file store.** Adapter
`secrets/file`: values in owner-only (0600) files under an owner-only
directory. The assurance is honest and weak: `encrypted_at_rest` is whatever
the volume provides (basis `probe` where the volume's encryption is
probeable, else `unknown`), `hardware_backed: false`, `access_control:
any_same_user_process`. The capability is `degraded`, permanently, and that
is correct: a caller demanding `hardware_backed=true` gets a clean refusal
(§4), and a prescription is free to accept the weaker store *knowingly* for
a low-stakes credential. SPEC §4's existing file-backing example is exactly
this shape and needed no new vocabulary — which is evidence the assurance
model was already headless-ready.

**Shape 3 — a session-bound store on a host with no session** (a headed
platform reached over SSH; an unlocked-at-login store on a machine nobody
logged into). `secret_get` and `secret_verify` are `unavailable` with
evidence naming the missing session; `secret_presence` MAY still be
`supported` where attributes are readable without unlock. Nothing degrades
into prompting: a prompt with no human attached is a hang, and a hang inside
a scheduled one-shot is the worst available behaviour. The consumer contract
follows: `change_request_probe` on such a host is indeterminate with the
capability evidence in its envelope, its gate retains, and §8 of the worktree
design's saturation finding makes a persistent such state loud.

What a headless one-shot can never honestly do, stated so no adapter tries:
it cannot satisfy a `user_presence_required` access control, cannot answer an
interactive unlock, cannot hold state between ticks (no agent, no daemon —
SPEC §12's one-shot model applies to this class too), and cannot verify
"a human intended this access" — human gates on this class (§8 envelope
`human_gates`) are `required`-and-unsatisfied in every unattended context,
never inferred satisfied.

## 7. The headed adapter

Adapter `secrets/darwin-keychain` (the id §3 of SPEC already anticipates):
the platform's login credential store, session-bound. Inside an interactive
session: `secret_presence` `supported` (attribute reads, promptless — a
platform claim §16 flags for verification); `secret_get`/`secret_verify`
`degraded` with `requires_interactive_session: true` and `prompt_risk`
typed per item ACL; `secret_set` `degraded` likewise. Outside a session:
shape 3 above, on the same host, from the same adapter — the adapter probes
the session, it does not assume it.

The headed adapter's store MAY offer better-than-incumbent access control
(caller-scoped ACLs, hardware-backed item storage) where the platform
provides it; when it does, that lands as `access_control: caller_scoped` and
`hardware_backed: true` with `probe` basis, and when it does not, the
constraints say so instead of the adapter quietly claiming the platform's
best case. The incumbent's store items are protected by the login password
alone; whether `hostctl`'s can do better on the same platform is a probe
result, not a design assertion (§16).

## 8. Verbs

`status` (presence and store-state summary, attributes only), `inventory`
(references, attributes, receipts' existence — reproducibility facts),
`doctor` (§12), and one write verb, `set`. There is no `plan`/`apply`/`auto`
surface in v1, for a reason worth stating rather than implying: a plan is a
frozen literal artifact, and a secret value can never appear in one — so a
prescription-driven write of a *value* is impossible by construction. The
value is operator input, not desired state; the prescription names what
should exist (§13), and `doctor` reports the drift when it does not, but
convergence is a human running `set`. `auto` has nothing it could do
unattended in v1 and the class declares no auto eligibility.

`set` reads the value from an inherited pipe or descriptor — never argv,
never an environment variable, never a terminal-echoed prompt — and is
`local_operational_write`. On a headed host whose store will prompt, the
prompt is the platform's, typed as a human gate; `set` never suppresses or
fakes it.

## 9. Write integrity — making silent-wrong-success impossible

The failure class that defines this section: a platform store's own tooling
has a *measured* defect on the reference platform in which a value supplied
through one input channel is silently truncated at a fixed byte boundary,
stored without error, and read back as a valid — wrong — credential. That is
the motivating incident of this repository transplanted into secrets: nothing
failed, and what succeeded was not what anyone asked for. `hostctl` will sit
on the same platform tooling, so the defence is specified as **conformance
obligations on every adapter**, not one adapter's habit:

1. **Same-invocation roundtrip verification.** Every `secret_set` MUST read
   the stored value back and byte-compare it against the intended value
   before reporting success. Mismatch is a loud failure (`5`,
   `secret_write_mismatch`) that also reports the store now holds a value
   that must not be trusted. No adapter path — including any future
   provisioning or migration path — may write without this check; a second
   write path that bypasses verification is exactly how an incumbent's good
   habit decays, and conformance tests MUST exercise every path the adapter
   exposes.
2. **Channel capacity is verified, never assumed.** An adapter MUST NOT
   deliver a value through a channel whose accepted length and encoding it
   has not verified on this platform, and `max_value_bytes` reports the
   verified bound. The conformance suite MUST include writes at and beyond
   any known platform boundary, with binary and multi-byte content, proving
   either faithful storage or loud refusal — silent truncation passing the
   suite is impossible because the roundtrip is the assertion.
3. **Write receipts.** A successful `set` records, in the owner-only class
   journal: the reference, the value length, and — by prescription choice —
   a salted digest of the value (`receipt: "salted_digest"`) or the length
   alone (`"length_only"`). Later `secret_verify` re-checks the receipt, so
   a value corrupted, truncated, or replaced *after* the write is also
   caught, not only at write time. Length alone already catches the measured
   truncation shape. The digest option's brute-force exposure for
   low-entropy secrets is an accepted, recorded risk (§15), which is why it
   is a choice and not a default.
4. **Overwrite is gated.** `set` on an existing reference is refused unless
   explicitly flagged; an overwrite destroys the prior value irrecoverably
   and is journaled as an overwrite. There is no delete verb in v1.

The channel rules also answer a design fork the incumbent resolved the other
way: a tool that dodges a lossy input channel by passing the value on the
command line trades a silent failure for a disclosure — argv is visible to
every process of the same user for the write's duration. With roundtrip
verification, the trade is unnecessary: `hostctl` uses the safest channel
the platform offers (a native API where shelling out cannot be made
compliant), and if a channel is lossy, verification makes that a loud
failure instead of either a wrong secret or a disclosed one.

## 10. Value hygiene — never where it can persist or print

The considered question: should `hostctl` retrieve values at all, or only
broker them? The v1 answer is narrower than both: **the only consumers of a
value are `hostctl`'s own compiled probes, in process.** No CLI verb prints a
value; `secret_get` has no command-line surface. Emitting a value to stdout
would put it in the §8 envelope — a serialized, often-piped, sometimes-logged
document — and no redaction rule is as reliable as the value never entering
the envelope's types. General brokering to external consumers (descriptor
handoff, exec-with-injected-environment) is a real future need and is handed
back as an open question (§17) rather than designed casually: an
exec-broker verb edges toward running arbitrary consumers under `hostctl`'s
authority, and deserves its own adversarial review.

Mechanically, "process memory for the invocation only" means:

- the value lives in one buffer, passed by reference to the consuming probe,
  and is best-effort zeroed after use — with the honest caveat recorded in
  §15 that a garbage-collected runtime cannot guarantee no copy survived;
- it MUST NOT be placed in: plan artifacts, journals (the access journal
  records that a read happened, never what was read; receipts hold lengths
  and salted digests, never values), result envelopes, capability evidence,
  error messages or their wrapped causes, debug or trace logs, process argv
  of `hostctl` or any child, or the environment of any child process;
- enforcement is structural: the value's type does not implement
  serialization, does not appear in any envelope-bound struct, and its
  formatter renders a redaction marker — so the failure mode of a lazy
  `printf("%v")` is a marker, not a value. Snapshot tests (the M0
  before/after discipline) extend to asserting no value byte-sequence
  appears in any output, journal, or temp file after a conformance run.

## 11. Audit

The incumbent records nothing. `hostctl` records accesses — minimally,
deliberately, and without recording content:

- One owner-only, append-only access journal per host for the class. Each
  record: UTC timestamp, reference name, capability exercised (`get`,
  `verify`, `set`, `set_overwrite`), outcome, invoking command and
  `request_id`. Never the value, and not even its length outside the receipt
  records of §9.
- **Presence checks are not accesses** and are never journaled as such —
  otherwise routine `status`/`doctor` would bury real accesses in noise and
  re-create the incentive to skip health checks that the incumbent's
  attributes-only rule exists to remove.
- **Journal write failure fails the access closed**, before the read: the
  same rule §6 of SPEC applies to the apply journal (journal failure
  prevents the destructive syscall). An unauditable read does not happen;
  the consuming gate goes indeterminate with that evidence. The cost — a
  full journal volume blocks credentialed gates — is accepted and recorded
  (§15), because the alternative re-opens "did anything read this" as an
  unknowable.

Why audit at all, when the incumbent proves you can live without it: because
this class's whole design routes every read through one process boundary,
which makes an access trail nearly free — and because the first consumer is
an *unattended* network gate, where "what read this credential and when" is
the question an operator asks first when a token leaks. The journal is
operational evidence under SPEC §3's rule: it is never desired state and
overrides nothing.

## 12. Doctor — assurance, not availability

The incumbent's doctor verifies that the unlock mechanism is loaded and the
volume encryption is enabled — mechanism and configuration — and never that
an unlock happened or a value can be read. That is availability mistaken for
assurance, the exact confusion VISION principle 3 rejects. `hostctl`'s
secrets doctor asserts **effects**:

- **Presence, per prescribed reference** (attributes only): an absent
  reference is direction-1 drift with a stable finding code.
- **Store state as a probed fact**: a store prescribed as protected is
  observed unlocked/locked/`indeterminate` now — not "the unlock agent is
  configured". A protected volume prescribed to hold file-backed secrets is
  asserted *mounted and readable at its expected identity*, not "encryption
  is on".
- **Retrievability, where it can be proven without a prompt**: for every
  reference the prescription marks `verify: "non_interactive"`, doctor runs
  `secret_verify` — a real read, discarded, journaled, receipt-checked. On a
  host or in a context where verification would prompt, doctor reports the
  typed answer `retrievability: unverifiable_without_interaction` — which is
  *not healthy and not failed*, it is the honest third state, and a
  prescription that requires proof on such a host has prescribed something
  the host cannot deliver, which doctor says with a finding rather than
  faking either way.
- **Receipt agreement**: a verify whose value no longer matches its receipt
  is `secret_integrity_drift` — the after-the-fact half of §9.
- **Direction-2 drift** for this class: a reference that exists and has
  quietly become unretrievable or wrong — ACL changed, store migrated,
  volume never unlocked, value truncated by an out-of-band writer. The
  verify-and-receipt assertions are what catch it; presence alone never
  can, which is precisely the incumbent gap.

Coverage under §7's class-generic contract: `min_present` over prescribed
references (the floor that catches a store silently emptied or a probe
quietly scoped to nothing), and the standard rule that an indeterminate
probe is indeterminate, nonzero, never healthy.

## 13. References, rotation, schema

A prescription names **references**; the store holds values. Rotation writes
a new value through `set` (roundtrip-verified, new receipt, journaled) and
moves nothing in the prescription — the digest is stable by construction
because no value-derived byte exists in config.

Proposed `secrets-config` schema v1 — **independent of storage v3**, stated
explicitly so no future agent conflates them: different class, different
candidate kind (a *reference*, not a filesystem path), no shared vocabulary
beyond the §10 skeleton, and no reason to couple its freeze to a storage
migration. Illustrative fragment in the shape of §11's class policy block:

```json
{"schema_version": "1.0", "host_id": "...", "reviewed_at": "...", "valid_until": "...",
 "audit": {"record_accesses": true},
 "references": {
   "<name>": {
     "backing": "os_keychain|hardware_sealed|file",
     "item": {"service": "<store item label>", "account": "current_user"},
     "expect": {"min_length": 20},
     "receipt": "salted_digest|length_only|none",
     "verify": "non_interactive|never",
     "require": {"hardware_backed": true},
     "description": "..."
   }
 },
 "coverage": {"min_present": 1}}
```

Skeleton mapping (§10.1): Scope is the stores the adapter consults; Selection
is the named references; Gates are the per-reference `require` assurance
demands (equality-only, refusal-producing, same semantics as `capabilities
--require`) plus the overwrite gate; handler parameters do not exist in v1 (no
algorithmic knobs have earned a place); Coverage is `min_present`. `expect.
min_length` is a typed read-time check feeding §9's integrity net. Consumers
wire in by reference: the worktree class's `remote_change_request.authority`
gains `secret_ref: "<name>"`, and `change_request_probe` relays the secrets
capability's constraints as its `credential_source` assurance — the seven
consumer requirements previously stated to the coordinator are all
discharged by §4, §5, §9, §10, and §11 above.

## 14. What makes this better than the incumbent, concretely

1. **It works headless.** Non-interactive retrieval with honest, typed
   assurance — including, on hosts with a sealing facility, hardware-backed
   *and* unattended, a combination the incumbent cannot produce at all. Where
   no honest headless retrieval exists, a loud typed `unavailable` replaces a
   hang or a fiction.
2. **Silent-wrong-success is a conformance impossibility**, not a habit:
   verification on every write path, verified channel capacity, receipts
   that catch later corruption, and a fixture that reproduces the measured
   platform truncation and proves it cannot pass.
3. **No argv or environment exposure, ever** — removed by construction
   rather than accepted as the price of dodging a lossy channel.
4. **An access trail**: which command read which reference when — a question
   the incumbent cannot answer at all — without ever recording content.
5. **Doctor asserts effects**: actually unlocked, actually retrievable,
   actually intact — where the incumbent asserts that mechanisms are
   configured.
6. **Presence/retrievability/locked as machine-readable typed states**,
   preserving the incumbent's best discipline (attributes-only health
   checks) and making it contract instead of convention.

## 15. Honest weaknesses and accepted risks

- **One incumbent.** §3's graduation rule is met by substitution (§3 of this
  document), not by a second incumbent. The compensating controls are real
  but the risk is the known one: interface facts that look generic and are
  actually one platform's shape. The headless adapter existing before freeze
  is the mitigation; a third store shape (a remote secrets service) would be
  the true test and is explicitly out of scope.
- **A garbage-collected runtime cannot guarantee value erasure.** Zeroing
  the buffer is best-effort; the runtime may have copied it. Recorded as a
  limit, not solved: the alternatives (locked memory via platform calls,
  a non-GC helper process) are real engineering with their own attack
  surface, and v1 does not pretend to them. The structural
  never-serialized rule is the load-bearing defence.
- **The salted-digest receipt is a brute-force oracle for low-entropy
  secrets** to anyone who can read the owner-only journal. Such an attacker
  can usually read the file store too, but not a hardware-sealed or
  session-locked one — so the receipt can genuinely weaken the strongest
  backings, which is why `receipt` is a per-reference choice, `length_only`
  exists, and the default is the safer `length_only`.
- **Fail-closed audit can block credentialed gates** on a full or broken
  journal volume: an operational outage becomes gate indeterminacy. Accepted
  deliberately, same reasoning as the apply journal; the saturation finding
  keeps it loud.
- **Doctor's retrievability assertion is only as good as its `verify`
  coverage.** References marked `verify: "never"` (a human may legitimately
  want a credential no automated read ever touches) get presence-and-receipt
  assurance only, and a quietly-broken ACL on such a reference is found by
  its consumer, not by doctor. The prescription states the trade per
  reference; the design does not hide that it is a trade.
- **No delete verb means the class cannot converge removals.** A reference
  removed from the prescription leaves its item in the store, reported by
  doctor as unprescribed residue (a finding, not an action) until a human
  removes it. Chosen over an automated destructive verb the class has not
  earned.
- **In-process-consumers-only defers real needs.** The incumbent's
  ecosystem exports credentials to other tools; v1 `hostctl` does not
  replace that, so full secrets cutover is explicitly *not* achieved by this
  class alone. Handed back (§17) rather than absorbed.

## 16. Inferred versus verified — what must be dogfooded

Claims about platform behaviour, sorted by evidentiary status. Nothing in
the first list may be treated as fact until a recorded fixture reproduces it.

**Verified by the incumbent's owner, not yet by `hostctl`** (reproduce in
recorded conformance fixtures on the reference platform):

1. The input-channel silent truncation at a fixed byte boundary, stored
   without error and read back valid. This becomes the anchor conformance
   fixture of §9 — at, below, and beyond the boundary.
2. That attribute-level presence reads never trigger an authorization
   prompt, including on ACL-restricted items.

**Resolved by the first implementation and recorded comparison:**

- Direct `SecItemCopyMatching` value reads against incumbent-created login
  Keychain items blocked in the security server despite a no-interaction
  `LAContext`. A sampled stack recorded the block in Keychain decryption. The
  Darwin adapter therefore keeps native, promptless attribute queries and
  native writes, but transports existing value bytes from the platform's own
  `security` authority through a bounded anonymous pipe with a hard deadline.
  Account and service labels are non-secret argv; values never are.
- A native generic-password create initially gives the creating executable a
  caller-scoped decrypt ACL, and an incumbent-created item can retain that
  policy during overwrite. Passing a freshly constructed access object into
  creation did not make independent platform-client readback executable on the
  reference headed platform. Both attended create and overwrite therefore
  inspect the item's live access object, change its decrypt ACL to the class's
  declared `any_same_user_process` assurance only when needed, and install it
  back before changing an existing value. An already-correct ACL is a no-op.
  ACL installation is a real platform authorization gate and may display one
  approval prompt; denial fails a create with exact-item rollback and refuses
  an overwrite before its old value is replaced. The adapter never
  suppresses, simulates, or retries the prompt.
- The caller security session is directly probed. Local graphical non-remote
  sessions are eligible for value access; SSH, remote, and non-graphical
  sessions fail before a write or value read.
- The headed write recipe requires its fixture to invoke an independent platform
  credential client from the caller's Background supervisor domain after the
  attended ACL change. The fixture sends expected bytes through an owner-only
  local socket, captures the authority read on a bounded anonymous pipe inside
  the consumer, compares exact bytes in memory, zeroes both captures, and emits
  only a typed verdict. This is the still-pending real-host graduation gate for
  consumer-native background access; it does not add a get verb or make hostctl
    a broker.
11. **Current and post-write assurance are separate** — an existing item does
    not inherit the adapter's write guarantee. A successful write records its
    non-secret post-write constraints in the receipt; only that receipt may
    upgrade later per-item assurance.
- The reference Linux implementation supports owner-only files and TPM2-only
  `systemd-creds` sealing. Hardware backing is true only after the live
  `has-tpm2` probe; absence never falls back to a plain file.

**Still inferred or host-dependent:**

3. Whether the headed platform's store-lock state can be queried promptlessly
   (the `present_locked` state depends on it; if it cannot, `present_locked`
   collapses into `indeterminate` on that platform and the design should say
   so then, not discover it later).
4. Whether every supported Linux reference host has a usable TPM2 sealing
   facility or lands on the owner-only file shape; nothing assumes either.
7. What access-control and hardware-backing the headed platform can grant
   `hostctl`'s own items, versus what the incumbent's items have — the §7
   claim that this is "a probe result, not a design assertion" cuts both
   ways.
8. That `secret_verify`'s read-and-discard is not observably different from
   `secret_get` to the store's own access-control machinery (if the store
   audits or throttles reads, verification has a cost the design should
   price in).

## 17. Open questions handed back

1. **Remote brokering to external consumers.** Local consumers use
   consumer-native platform access and do not require a hostctl broker.
   Descriptor handoff, remote delivery, or exec-with-environment remains
   forbidden in v1; adding any of them would need a separate adversarial design
   because that is where this class could become a plugin runtime or escape
   hatch.
2. **The remote secrets service shape.** A third backing (a network secrets
   service) would test the interface the way M0L tested storage; whether and
   when to add it is a scope decision, and §10.4's external-fact rules would
   govern its probes.
3. **Migration of incumbent-held items.** Cutover requires either re-keying
   every credential through `set` (clean, laborious) or reading items the
   incumbent wrote (a read of another authority's store — needs its own
   recorded, consent-shaped step). Same structural question as §14.2's
   protection-provenance decision, and it should probably be decided with
   the same care.
4. **Locked-memory hardening** (mlock/non-GC helper) if the §15 GC caveat is
   judged unacceptable for some credential class — priced as real
   engineering, not assumed.
5. **Whether the access journal needs rotation/retention rules** before
   first unattended consumer, given the storage journal's recorded
   single-plan defect — the same class of "works once, fails on tick two"
   should be designed out here from the start.
