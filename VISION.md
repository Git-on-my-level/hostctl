# hostctl — what it is for

Status: product intention. `SPEC.md` is the contract, `PLAN.md` is the
sequence, and this document is the reason both are shaped the way they are.
Where this document and `SPEC.md` disagree, `SPEC.md` wins and this document is
wrong and should be fixed.

## The destination

One binary that can be handed any machine you own — a laptop, a headless
hypervisor, a rented box — and asked what is true about it, what it intends to
change, and to make that change within stated bounds. The machine's specifics
live in a private Git repository. The behaviour lives here, and here contains no
machine facts at all.

Concretely, a host adopts `hostctl` by installing one binary and pointing it at
a reviewed prescription repository. From that moment the same commands, exit
codes, JSON envelope, and failure vocabulary apply to it as to every other host,
whatever its operating system, filesystem, or supervisor.

## The problem, restated

The problem was never a shortage of scripts. Every machine has scripts.

The problem is that a machine's *prescriptions* — what is safe to delete, where
secrets live, which services must be running, what "healthy" means here — are
written as prose in READMEs, skills, and memories. Prose drifts. It drifts
silently, because nothing ever asserts that it is still true.

The incident this project was built in response to is worth stating in full,
because every rule below is downstream of it. A disk reaper reported success on
every run for days while matching 2 of the 76 directories it was meant to
manage. Its scope was a hardcoded path list that a build-layout change had
quietly invalidated. Nothing was broken. Nothing was wrong with the prose. The
tool did exactly what it said, and what it said had stopped being what anyone
wanted. A green result and an unattended schedule concealed it.

`hostctl` exists so that prescriptions are executable, assertable, and identical
to call from any host — and so that a tool which has stopped matching reality
says so instead of reporting success.

## Five principles

**1. Behaviour is generic; prescriptions are specific.**

The binary ships algorithms, gates, and safety arguments. The prescription
repository ships roots, thresholds, names, and pins. A rule that can only be
expressed by adding a host-specific branch to the binary is a design failure,
not a feature request — and so is a prescription that has grown into a program.

This principle is load-bearing, and where the line falls is now decided rather
than aspirational: a prescription states safety policy as a closed, conjunctive
vocabulary of typed gates the binary ships, and parameterises compiled
algorithms — it never names an executable, and its gate language is bounded so
that adding a gate can only narrow what may be destroyed. Judgement the
vocabulary cannot express comes from a decider's recorded answer (principle 5),
not from a program the prescription names. `SPEC.md` §10 is the
contract; the review test is that a reviewer reading only the prescription can
tell what will be deleted and why it is safe.

**2. Earn the right to mutate.**

`hostctl` does not write to a host until a recorded comparison on a real host
shows that its observations and its candidate set agree with whatever authority
currently manages that machine. Passing tests is necessary and is not parity.

This bar applies to every class, without exception, and it applies at the point
where `hostctl` would displace an existing authority — not only where it
deletes. A class that merely reads still has to prove it reads correctly before
anything is allowed to depend on it.

**3. Assurance, not availability.**

That an operation can be invoked says nothing about how well it is protected.
Two adapters that both implement `secret_get` may differ completely in whether
the secret is hardware-backed. Every safety-relevant property is a typed value
carrying how it is known — directly probed, guaranteed by this adapter version,
merely configured, inferred, or unknown — so a caller can demand a property and
get a clean refusal instead of a silent downgrade.

**4. Fail closed, and say which way you failed.**

An unavailable, partial, timed-out, or permission-denied probe is not evidence
of absence. "I could not look" and "it is not there" are different answers and
`hostctl` must never collapse them. Every refusal carries a stable code, so the
reason a thing did not happen is as machine-readable as the thing happening.

**5. Decide safety, not value.**

`hostctl` does not decide what is worth keeping. A person, a model, or a
reviewed prescription for content that is never unique does. What `hostctl`
guarantees is that acting on any such answer is safe — attended or unattended —
because the answer names who gave it, is bound to the exact state that was
judged, is fresh, and is checked again against live state immediately before
anything is touched. Deciders will keep getting better; this guarantee does not
need to change when they do. So the contract prefers a few invariants that any
good decider can work within over a growing list of cases where `hostctl`
refuses because it cannot judge. `SPEC.md` §1 and §11.6 state the rule.

## Ownership of scheduling

`hostctl` owns its own scheduling. On install, and on every run, it checks the
supervisor unit that invokes it — a launchd calendar or interval job, a systemd
timer, whatever the host's supervisor is — against the unit it would derive
from the prescription, and repairs it only as a planned, journaled mutation.
Adopting `hostctl` on a machine therefore does not mean hand-writing and
hand-maintaining a unit file per class, and it also does not mean a read-only
command ever silently rewrites one.

That unit invokes a **scheduled one-shot**: the process starts, takes its locks,
does bounded work, journals what it did, and exits. There is no resident
`hostctl` process, no IPC surface, and no supervisor-of-the-supervisor. A crash
can therefore never leave a host half-owned by a daemon nobody is watching, and
the existing lock and journal design carries over unchanged.

Owning the unit is not the same as owning the host's supervisor. `hostctl`
writes, verifies, and removes *its own* units. It reports on other units as
facts and does not adopt, disable, or rewrite them except as an explicit,
recorded, individually authorised step in a cutover from an incumbent it is
replacing.

## Open source, and the split that makes it possible

The intention is for `hostctl` itself to be public. The prescription
repositories never are: they describe real machines, and a document that states
exactly what is safe to delete on a specific host is a document worth keeping
private.

That split is only cheap because it already matches the architecture. This
repository holds behaviour and contains no machine facts; a prescription
repository holds machine facts and contains no behaviour. Publishing is
therefore closer to a licence decision than to an extraction project.

Two honest qualifications:

- **Normative documents are written public-first.** `SPEC.md`, `PLAN.md`,
  `AGENTS.md`, and this document name roles — "the incumbent authority", "the
  reference laptop", "a headless Linux host" — not real machines, real
  hostnames, or real absolute paths. This is not only pre-release hygiene. A
  specification that reaches for a specific machine every time it needs an
  example is usually describing that machine rather than a contract, and the
  constraint is what keeps the interface from being one implementation's shape
  wearing a costume.
- **Recorded evidence is the exception, and it stays private.** Comparison
  bundles are deliberately raw: they embed real command lines, real absolute
  paths, and real incumbent tooling, because that rawness is exactly what makes
  their digests independently checkable. Redacting them would weaken the
  evidence, so a host's bundles live unredacted in its owner's private config
  repository, recorded and re-verified with the public tooling here. This
  repository's tree keeps only a synthetic worked example, and the earlier
  history that held real recordings is private for the same reason
  (`SPEC.md` §14.1).

## Neighbours

`hostctl` is designed to sit next to
[`agentctl`](https://github.com/Git-on-my-level/agentctl) rather than under or
over it. They share a shape on purpose — a typed CLI whose behaviour ships in
the binary and whose specifics live in a separate reviewed config repository —
so learning one teaches you most of the other. The division is clean:
`agentctl` owns what work is running, `hostctl` owns what the machine is.

They earn something from each other in one specific place. A machine that runs
agents accumulates exactly the kind of directory `hostctl` is meant to reclaim,
and the hard ones are alive but quiet — mid-build, mid-computation, waiting on
a review — so their newest write is old and their work is committed, and every
cheap signal says "abandoned". Age and version-control gates catch the rest and
stay the first line; they simply answer what *happened* to a directory rather
than whether anything still depends on it. So `hostctl` gains a gate that asks
the second question, and `agentctl` is the first thing that can answer it.

The dependency runs one way and stays thin. `hostctl` builds, tests, and runs
with no knowledge that `agentctl` exists; the gate names a generic question and
an adapter answers it, so a host that has never heard of either tool reports the
capability unavailable and carries on. `SPEC.md` §10.4 holds the rules, and
they were written before the first adapter rather than after it.

## What this will not become

`hostctl` acts on one host per invocation. It has no cross-class ordering, no
`depends_on`, no templating, no loops, and no conditional composition of its own
configuration. The day a real requirement needs those, `hostctl` is being asked
to be a configuration-management system, and the correct response is to use one
rather than to grow into one badly. `SPEC.md` §2 states this as an enforced
hard-stop, not an aspiration.

It also does not observe fleets. A fleet observer consumes `hostctl`'s typed
output; it is not built into the tool that acts.
