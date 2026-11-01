# Candidate design: session hygiene — a read-only report of leaked session state

**Status: design candidate only.** This document proposes a read-only report.
It does not add a command, schema, result code, adapter, or implementation to
`hostctl`. Any implementation must first land its contract, its conformance
tests, and the recorded comparison §7 requires, before it reaches the command
surface.

**This report never acts.** It never signals, kills, closes, detaches, or
renices anything. "Read-only" here describes this candidate, not `hostctl` as a
whole. Who acts on what it reports is §8's subject.

Examples use role names. Real host names, private paths, and private tool names
belong in the host configuration repository or in recorded comparison evidence.

## 0. Motivation

An always-on agent host runs many short-lived sessions. Each one is supposed to
leave nothing behind. Evidence from one headed macOS agent host, gathered in a
single afternoon:

| Leak | Count | How long it went unnoticed |
|---|---|---|
| GUI terminal windows left open after the script they ran had exited | 193 | days |
| Wait loops that could never terminate, because the pattern they waited on matched their own command line | 4 | about 21 hours |
| An embedded database server left running from a worktree whose session had ended | 1 | 11 hours |
| A follow-the-log process orphaned by its session | 1 | 3 hours |

Storage maintenance on the same host was healthy by its own definition the whole
time. Nothing asked about these resources, so nothing reported them. That is the
recurring failure this project exists to prevent: **a green host that did not
look**.

Every leak above is a fact about the machine (a window, a process holding a
path, a session that outlived its parent). None of them required knowing what
the work was. That is what makes the report possible without crossing §2.

## 1. Boundary and ownership

SPEC §2 divides the host: an agent supervisor owns *what work is running*, and
`hostctl` owns *what the machine is*. This report sits on hostctl's side of that
line only if it reports machine facts and never interprets work. Concretely:

| Observation | What hostctl may report | Authority that remains in control |
|---|---|---|
| `orphaned_under_root` | Processes whose parent is the platform's reaper and whose working directory, executable, or an open descriptor lies under a prescribed root | The process's owner. For agent work, the agent supervisor that started it |
| `idle_long_lived` | Process trees older than a prescribed age whose cumulative CPU per elapsed second is below a prescribed ratio | The same |
| `finished_terminal_windows` | GUI terminal windows whose every tab has no foreground process | The user's GUI session, through the terminal application itself |

The report MUST NOT:

- name, recognise, or special-case any program. No command-line pattern
  matching, and no list of known waiters, shells, or agent tools. The binary
  that scans for tools it recognises has broken the model (AGENTS.md). The
  self-matching wait loop in §0 is caught as `idle_long_lived`, not as "a
  `pgrep` waiter";
- emit a process's argument vector or environment. Arguments routinely carry
  secrets. Items carry the executable's basename, its working directory when it
  lies under a prescribed root, and identity and timing fields only;
- infer ownership. It does not say which agent, session, or task a process
  belongs to. A decider can join the report against its own records;
- act, or schedule anything that acts.

hostctl MUST still build and run with no knowledge that any agent supervisor
exists (§2).

## 2. What is observed

### 2.1 Process identity

A process is identified by `(pid, start_time)`. `start_time` is the kernel's
process start instant, read from the same source the platform's own `ps` uses.
A pid reused within one observation window is therefore a different process,
never a continuation. Every item carries both fields.

### 2.2 `orphaned_under_root`

A process is **orphaned** when it was re-parented to the platform reaper (pid 1,
or the user's service-manager instance where the platform re-parents to it)
**and** it is not a job of the platform's service manager. The second condition
is essential. On the reference macOS host, 313 of the 507 user processes whose
parent is pid 1 were supervised service-manager jobs. "Parent is pid 1" alone
mostly reports services.

The supervision fact comes from the service manager itself, without privilege:

- macOS: the job process identifiers of the user's launchd domain, as its own
  job listing reports them;
- Linux: the process's control group. A process in a service unit is
  supervised; one in a session or application scope is not.

If supervision cannot be established, the observation is `partial`, never a
guess in either direction.

A process is reported when all of the following hold:

1. it runs as the prescribed user;
2. it is orphaned as defined above;
3. it has been alive at least `min_age_seconds`;
4. its working directory, its executable, or at least one open descriptor
   resolves to a path at or below a prescribed root. Descriptors are read only
   where the platform exposes them without elevated privilege; otherwise
   coverage is `partial` with a constraint (§5);
5. when `max_cpu_ratio` is prescribed, its tree (§2.3) used less than that much
   CPU per elapsed second. This is an optional conjunct, not a separate gate
   language: it narrows the observation to unsupervised processes that are
   also doing nothing.

An unsupervised orphan has no owner by construction: no process and no service
manager will ever stop it. That is why this observation, not §2.3, carries
doctor health (§6).

### 2.3 `idle_long_lived`

A **tree** is a process plus all its descendants at the instant of
observation. A tree is reported when its root:

1. runs as the prescribed user and has been alive at least
   `idle_min_age_seconds`;
2. has a working directory at or below a prescribed root, or descends from a
   process that does. This roots the observation in the prescription, not in
   the whole user session;
3. together with its descendants, used less than `idle_max_cpu_ratio` seconds
   of CPU per second of the root's elapsed time.

The ratio is computed from one bounded sample of cumulative CPU time. It needs
no sleep and no second sample. A tree that wakes every few seconds only to
check a condition, as a non-terminating wait loop does, has a ratio orders of
magnitude below any working process. The report states the ratio. It does not
call the tree stuck; whether it is stuck is a decider's judgement.

A child that lives only briefly (a sleep, a probe) is usually absent at the
instant of observation. The rule therefore never depends on which children
exist.

**This observation is informational and never drives doctor health.** A tree
that still has a live parent has an owner, and whether its idleness is a fault
is that owner's judgement (§8). Measured on the reference host, idle trees with
a live parent were not reliably faults: the one match was a harness helper
whose parent was still running. Unsupervised orphans under the same thresholds
were all actionable. Health therefore attaches to §2.2. A non-terminating wait
loop is caught either way: under a live harness it appears here as
informational, and once its session dies it becomes an orphan under §2.2.

### 2.4 `finished_terminal_windows`

On a headed macOS host the terminal application can answer, through its
scripting interface, how many windows it has and whether each tab has a busy
foreground process. A window whose every tab is not busy is reported as
finished. It carries no identity beyond its ordinal and title, because the
interface exposes no creation time and no stable id.

This observation needs the platform's automation consent for the process that
asks. A consent prompt cannot be answered on a headless host or from an
unattended supervisor, so an absent or denied consent makes the observation
`unavailable` with constraint `automation_consent_absent`. It is never reported
as zero windows. On Linux the observation is `unavailable` with constraint
`not_supported_on_platform` unless a future adapter states otherwise. A
headless Linux host must never appear to have "no leaked windows".

## 3. Prescription vocabulary

Typed data only. No command, executable, pattern, script, or hook.

```json
{
  "session_hygiene": {
    "user": "self",
    "roots": ["/srv/scratch", "/srv/checkouts"],
    "orphaned_under_root": { "min_age_seconds": 3600, "max_cpu_ratio": 0.001 },
    "idle_long_lived": { "min_age_seconds": 21600, "max_cpu_ratio": 0.001 },
    "finished_terminal_windows": { "enabled": true },
    "health": {
      "max_orphaned": 0,
      "max_finished_windows": 10
    }
  }
}
```

- `user` is `self` (the invoking user) in v1. Reading other users' processes
  needs privileges this report does not ask for.
- `roots` are canonical absolute paths. Overlapping or nested roots are
  rejected, because one item could otherwise be counted twice. Roots must cover
  where sessions *run*, not only where they write. On the reference host the
  non-terminating wait loops ran from a canonical repository checkout, outside
  every worktree root, so a worktree-only prescription would have missed them.
- `health` has no member for `idle_long_lived`: that observation is
  informational by contract (§2.3), and a prescription cannot opt it into a
  verdict.
- Omitting an observation means it is `not_prescribed`. That is distinct from
  `unavailable`, and both are distinct from a complete observation that found
  nothing.
- `health` maxima turn counts into a doctor verdict (§6). Omitted maxima report
  counts without a verdict.

## 4. Result model

```json
{
  "observed_at": "2026-10-20T04:30:00Z",
  "observations": {
    "orphaned_under_root": {
      "coverage": { "state": "complete", "constraints": [] },
      "count": 1,
      "items": [
        { "pid": 41207, "start_time": "2026-10-19T17:13:01Z", "elapsed_seconds": 40500,
          "executable": "postgres", "cwd": "/srv/scratch/worktrees/lane-12/backend",
          "matched_by": "cwd" }
      ]
    },
    "idle_long_lived": {
      "coverage": { "state": "complete", "constraints": [] },
      "count": 4,
      "items": [
        { "pid": 38812, "start_time": "2026-10-19T07:20:44Z", "elapsed_seconds": 75600,
          "executable": "zsh", "cwd": "/srv/scratch/worktrees/lane-07",
          "tree_size": 2, "cpu_seconds": 21.4, "cpu_ratio": 0.00028 }
      ]
    },
    "finished_terminal_windows": {
      "coverage": { "state": "unavailable", "constraints": ["automation_consent_absent"] },
      "count": null,
      "items": []
    }
  },
  "limits": { "limited": false, "reason": null, "vanished": 3 }
}
```

- `count` is `null` whenever coverage is not `complete` or `partial`. A number
  is a claim that the observation looked.
- `partial` carries a lower bound and the constraint naming what it could not
  read, for example `descriptors_unreadable`.
- Items are sorted by `(elapsed_seconds desc, pid asc)`. At most 200 per
  observation are emitted; more sets `limits.limited` with a reason, and
  `count` remains exact.
- `vanished` counts processes that exited between listing and inspection. They
  are not items and not errors.

## 5. Did not look, looked and found nothing

Each observation's `coverage.state` is exactly one of:

| State | Meaning |
|---|---|
| `complete` | Every in-scope fact was read. `count` is exact |
| `partial` | Some facts were read; `count` is a lower bound and `constraints` say what was not read |
| `unavailable` | The platform or session cannot answer. `count` is `null` |
| `not_prescribed` | The prescription did not ask |

Constraint codes are registered like every other code. At least:
`automation_consent_absent`, `not_supported_on_platform`,
`descriptors_unreadable`, `process_table_truncated`, and `probe_timeout`.

## 6. Commands, exit behaviour, side-effect class

- Surface: a read-only class verb. Its name is decided at admission, not here;
  `hostctl processes status` is the working candidate. Side-effect class
  `read_only`. The real-binary no-mutation test (AGENTS.md) applies unchanged:
  no file is created, changed, or removed.
- Exit: 0 when the report was produced, including when it found leaks. A
  report is not a refusal. Exit codes for unreadable prescription or
  configuration follow §8 as for every class.
- Doctor: when `health` maxima are prescribed, doctor rows are `healthy`,
  `unhealthy` (a complete or partial count exceeds its maximum), or
  `indeterminate` (coverage `unavailable` for a prescribed observation).
  Indeterminate is never healthy. Only `orphaned_under_root` and
  `finished_terminal_windows` can carry a verdict. `idle_long_lived` is always
  reported as counts and items.
- Observe: the fleet observer reads counts and coverage states only. Items stay
  on the host.

## 7. Deterministic, bounded reads

- One process-table snapshot per invocation, bounded to 20,000 entries.
  Exceeding it is `process_table_truncated` and `partial`.
- Per-process reads (working directory, descriptors) have a shared deadline of
  10 seconds. Unread processes make coverage `partial`; they never disappear
  silently.
- Path checks compare canonical paths without following a symlink out of a
  root.
- Times come from the kernel's start instant and the observation instant. No
  wall-clock arithmetic on formatted strings.
- No network, no automation request beyond §2.4's single read, and no writes.

## 8. Who acts

This report is evidence. Action stays with the owner:

- **Agent processes:** the agent supervisor. It already knows which execution
  started which process group, and it should terminate the whole group when an
  execution ends. This report is how a missed group becomes visible.
- **Wait loops:** the agent's own instructions (a deadline on every wait, never
  match on one's own command line) and its supervisor.
- **Terminal windows:** the terminal application's own setting to close a
  window when its shell exits cleanly. That is a per-host GUI preference this
  report can flag but must not change.

The motivating leaks all escaped their launcher (§10.1), which is why the
report lives in hostctl and the remedies do not.

If unattended cleanup of reported items is ever wanted, it must arrive as a
separate, mutating class under the authorised-action rule proposed as SPEC §11.6
(Git-on-my-level/hostctl#95): a decider's
attributable answer, bound to `(pid, start_time)`, fresh, and re-checked
immediately before acting. It must never be a flag on this report.

## 9. Comparison recipe (required before specification)

§3 and AGENTS.md require a recorded comparison against the platform's own
authoritative tooling, from a recipe committed before the run, on both a headed
macOS host and a headless Linux host.

| Observation | Headed macOS authority | Headless Linux authority |
|---|---|---|
| process identity, parent, age, CPU | `ps -axo pid,ppid,uid,lstart,etime,time,stat,comm` | `/proc/<pid>/stat` fields 4, 14–17, 22 with boot time; cross-checked by `ps -eo pid,ppid,uid,lstart,etimes,times,stat,comm` |
| working directory | `lsof -a -u <uid> -d cwd -Fpn` | `readlink /proc/<pid>/cwd` |
| open descriptors under a root | `lsof -a -u <uid> -Fpn +D <root>` (bounded) | `readlink /proc/<pid>/fd/*` |
| terminal windows | the terminal's scripting interface: `count windows`, `busy of every tab` | not applicable: must record `unavailable` |

The bundle must include at least one seeded instance of each observation: an
orphan whose working directory is under a root, a sleeping wait loop older than
the threshold, and on macOS a finished window. It must also include a seeded
negative of each: a busy window, a working process, and an orphan outside every
root. A recipe that only observes a quiet host proves nothing.

## 9A. Interaction with claims

The process-cwd claims authority (§11.3) publishes a claim for every
working directory a process holds. A leaked orphan therefore keeps its
worktree "claimed" indefinitely, and storage reclaim correctly refuses it. The
leak blocks disk cleanup as well as holding memory. This report is how that
becomes visible. A claim held solely by unsupervised orphans is a candidate
finding to cross-reference once both are implemented. It is noted here, not
specified.

## 10. Open questions

1. **Placement — resolved: hostctl reports, the owner acts.** A leak is, by
   definition, a process that escaped whatever started it, so only an observer
   that does not depend on knowing the launcher can see it. In the motivating
   evidence, none of the four leak kinds was visible to its launcher:
   - the terminal windows were spawned through the platform's application
     launcher, so their parent is the GUI session, not the agent's tree;
   - the wait loops belonged to an interactive harness that no agent
     supervisor tracked;
   - the database server moved into its own process group and was re-parented
     to the reaper, so killing the agent's process group cannot reach it;
   - the follow-the-log process was re-parented to the reaper with no recorded
     origin.

   An agent supervisor should still terminate its own process groups when an
   execution ends; that prevents the easy cases. It cannot report what escaped
   it, and it cannot see work started by harnesses it does not supervise. The
   facts here are host facts, read without knowing any supervisor exists (§2),
   which is the side of the line hostctl owns. There is precedent: this
   repository already ships a process working-directory observer that publishes
   the `process-cwd` claims authority (§11.3).

   The division of labour is therefore:
   - **hostctl:** this read-only report;
   - **supervisor:** group termination on exit, plus joining this report's
     `cwd` against its own executions to clean up what it can attribute;
   - **human or authorised decider:** everything that remains unattributed.

   The supervisor's maintainer still needs to agree on that join before
   admission.
2. **Automation consent under an unattended supervisor.** An interactive shell
   in the background session could read terminal window state on the reference
   host. Whether the hostctl binary launched by the platform supervisor holds
   that consent is unverified. Until it is, the observation is `unavailable`
   for unattended runs.
3. **The CPU ratio threshold — resolved: `idle_long_lived` is informational.**
   Measured on the reference host across 29 process trees under three roots
   (six-hour age, 0.001 ratio), three trees matched:
   - an unsupervised orphaned emulator, 27 hours old. It was the only process
     in its worktree, and through the process-cwd claims authority it kept that
     worktree claimed, so storage reclaim skipped it;
   - an unsupervised orphaned web server left in a tool directory for 48 hours;
   - a harness helper whose parent was alive.

   The two unsupervised orphans were actionable (stop it, or put it under a
   supervisor). The parented tree was the owner's business. Health therefore
   attaches to unsupervised orphans with an optional idle conjunct (§2.2), and
   `idle_long_lived` stays informational (§2.3). A deliberately long-running
   server under a root is expected to run as a service-manager job, which
   excludes it.
4. **Descriptor reads on macOS without privilege.** `lsof` can read the
   invoking user's descriptors, but the bounded `+D` walk over a large root may
   be slow. Is the working directory plus executable enough for v1, with
   descriptors deferred?
5. **Class name and verb.** `processes`, `sessions`, or a storage doctor
   extension? Storage already owns the open-handle probe used at apply time, so
   reusing it is attractive, but process liveness is not a storage fact.

## 11. Non-goals

- Killing, signalling, closing, or renicing anything.
- Watching continuously, or running as a resident process.
- Classifying work by program name, argument, or pattern.
- Reporting other users' processes.
- Replacing the platform's activity monitor, or an agent supervisor's own view
  of its executions.
