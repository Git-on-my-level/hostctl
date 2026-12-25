# Services class: retained native supervisor health

## Boundary

The `services` class describes exact reviewed units and their required loaded or
running state. The platform supervisor remains the sole lifecycle authority.
This class never writes a unit file, loads, unloads, starts, stops, enables, or
disables a unit, and the existing `supervisor` class continues to own only units
that invoke hostctl itself.

The base service-state capability does not make network requests, consume
credentials, inspect response bodies, or infer application readiness from
process presence. The optional `service_diagnostics` capability adds one
bounded exception: a per-host prescription may name a literal loopback HTTP
health URL, an expected status, and at most one top-level JSON key each for
identity and version. The probe is a credential-free GET with a two-second
deadline, no redirects, and a 64 KiB body cap. It reports endpoint evidence;
the response is not correlated to a native service PID. A later authenticated
health capability must be designed separately around in-process secret
references.
The `service_state` capability exposes that boundary directly as
`observation_scope=native_supervisor_state_only`, with both workload readiness
and external-effect verification set to false. Fleet consumers therefore do not
need to remember prose policy when deciding whether supervisor state is enough.

## Application readiness receipts

A separate optional `application_readiness` capability reads one
application-owned JSON receipt named by the prescription. The contract is
`hostctl.application_readiness/v1` (`docs/examples/application-readiness-receipt.json`).
The receipt is data. Hostctl does not parse a product-specific state file and
does not execute anything named by the receipt.

The observation keeps four facts apart:

- the native unit is loaded or absent, and its activity is running, waiting,
  failed, or not loaded
- `supervisor_pid` is the native job pid, which on launchd may be a wrapper
- the receipt's `pid` plus `pid_started_at` are checked against the kernel
- `verdict` is the readiness conclusion, and `ready` is true only for `ready`

A missing file was looked for. A permission failure, clock skew beyond two
seconds, or an unreadable process start is indeterminate. A symlink, FIFO,
directory, oversized file, unknown field, or wrong schema version is
malformed. Age beyond `max_age_seconds`, a dead pid on an active phase, or a
reused pid is stale. Identity or revision disagreement is mismatch. None of
those are ready.

`context` and each services reference also report prescribed file paths and
the native inspect and recovery argv for the exact unit. `recovery_executed`
is false. Hostctl does not kickstart, restart, or kill the unit.

Prescribing a receipt path before the application publishes that file makes
`services doctor` unhealthy. Activate that prescription only after the
producer is installed. A domain correction does not require the producer.

## Not in this contract

Short host resource samples (CPU, runnable counts, memory pressure, descriptors,
sockets, thermal state) are a separate read-only class. This class does not
sample them, does not interpret load average or summed RSS, and does not stop
processes. Reporting stale test processes with ownership evidence, without a
kill authority, is also a separate follow-on.

## Two platform shapes

On macOS, `services/launchd-user` asks `launchctl print` for each exact label in
the exact per-reference `gui` or `user` domain. The adapter probes the user
bootstrap namespace rather than requiring an Aqua session, so a headless login
can still observe `user/<uid>` units; a prescribed `gui/<uid>` unit remains
indeterminate when that graphical namespace is unavailable. Exit status 113 is
the selected authority's absent answer; every other error makes the complete
observation indeterminate. Prescriptions recorded before the domain field was
added retain their byte representation and decode as `gui`, matching the only
namespace the original adapter queried.
The adapter normalises the outer unit state to `running`, `waiting`, or `other`
and never mistakes a nested event-trigger state for the unit state.

On a headless Linux host, `services/systemd-user` asks `systemctl --user show`
for the exact reviewed service and reads `LoadState` plus `ActiveState`.
`LoadState=not-found` is absent. Command failure, an unknown load state, missing
fields, timeout, or oversized output makes the complete observation
indeterminate.

Both adapters first probe that the relevant user supervisor domain is actually
reachable. Finding an executable or a user id is not enough to claim support.

## System-domain daemons (observe only)

A host may run the privileged half of a watchdog as a launchd daemon in the
`system` domain. A reference names it as
`{"name": "<label>", "kind": "daemon", "domain": "system"}` under the
`launchd_user` manager. `kind` and `domain` must agree: `daemon` goes with
`system` and nothing else, and `agent` never takes `system`. A reviewer can
tell the namespace and the privilege from the prescription alone.

The adapter runs `launchctl print system/<label>` as the unprivileged caller.
On a headed macOS host that answer includes the top-level `state`, `pid` and
`last exit code` lines that a root caller sees. Exit status 113 ("Could not
find service ... in domain for system") means absent. Absence, loaded-not-
running, failed and running map to the same `state`, `activity` and
`satisfied` values as agents, and `doctor` raises the same
`service_absent` and `service_expectation_unmet` findings. The answer must
also report `type = LaunchDaemon` and `domain = system`. A response that omits
either, or names another, makes the whole snapshot indeterminate rather than
counting as the prescribed daemon.

Nested blocks (coalitions, event triggers, endpoints, program arguments)
repeat `state`, `type`, `domain` and `pid` lines, sometimes before the
top-level ones. So for every domain the adapter parses only the top-level job
block:

- The first line must be `<target> = {` for the exact target it queried.
- A block opens only on a line ending in ` = {` or ` => {`. It closes on a
  bare `}` or on launchctl's omitted-value form `key => <tabs>}`.
- Program arguments and environment values are free text and may end in a
  brace. They are content, not structure.
- A field counts only at depth one, which launchctl indents with exactly one
  tab. A depth-one line at any other indent is refused.
- The block must close at column zero with nothing after it.
- `state` must appear exactly once at the top level, and `pid`,
  `last exit code`, `path`, `spawn type`, `type` and `domain` at most once.
- `last exit code` is an integer or `(never exited)`; anything else is
  refused.

On a headed macOS host this parser accepted all 936 loaded gui and system
jobs. The only jobs that `kind: daemon` refuses are the 32 system-domain jobs
whose top-level type is `XPCService` or `Submitted`.

Hostctl never starts, stops, loads, unloads or kickstarts a system daemon,
whether through this class or the `supervisor` class. Orientation reports
`/bin/launchctl print system/<label>` as the inspect argv and
`/usr/bin/sudo /bin/launchctl kickstart -k system/<label>` as the recovery
argv, with `recovery_privilege: "root"` and `recovery_executed: false`. Agent
and systemd-user recovery argv report `recovery_privilege: "user"`.

The `system_service_state` capability carries the assurance:

- `authority`: `launchd_system`, from a probe of `launchctl print system`;
- `privilege`: `unprivileged_read_only`;
- `unit_type_check`: `launchdaemon_in_system_domain`;
- `lifecycle_mutation`: `never`; `recovery_privilege`:
  `root_via_sudo_not_executed`;
- `program_integrity_verified`: false. Supervisor state proves that the root
  job is loaded and what its pid and last exit are. It does not prove that the
  plist or the program it runs are the reviewed bytes. A managed-files
  `root_owned_copy` target is the assurance for that.

The systemd-user adapter does not observe the system manager. Its
unprivileged read surface has not been recorded on a real headless host, so
`system_service_state` is declared unavailable there, and a `systemd_user`
reference that selects any domain is refused at lint. Adding it later needs
its own recorded comparison.

## Prescription and health

The independent `services/services.json` document names one native supervisor,
exact unit identities, an expectation of `loaded` or `running`, and a
`coverage.min_satisfied` floor. A launchd reference also selects its exact
`authority.domain` (`gui` or `user` for an agent, `system` for a daemon); hostctl never searches namespaces and
mistakes a same-labelled unit for the prescribed authority. Names and domains
are data, never executable paths or hooks.
Every reference is observed once; a missing observation invalidates the whole
snapshot rather than becoming an empty or absent answer.

`status` and `inventory` are read-only projections. `doctor` fails closed for an
absent unit, an unmet expectation, or a missed coverage floor. A loaded dormant
one-shot may satisfy `loaded`; only an actively running unit satisfies
`running`. Last-exit metadata is informational and does not substitute for the
reviewed expectation.

The exact domain is exposed as `authority_domain` in the services status and
doctor 1.1 result schemas (`null` for systemd-user, which the
default output omits). That additive member is a
versioned result-shape change on the 0.4 development line rather than an
unannounced reinterpretation of the earlier services result schema.

When diagnostics are configured, each reference includes an additive
`diagnostics` projection. Identity and version comparisons are explicitly
endpoint-reported. On launchd, scheduling reports `configured` from the exact
plist's `ProcessType` and `loaded` from the exact `launchctl print` result's
`spawn type`; only corroborated values are a `match`. A plist value without
loaded authority evidence is `unavailable`, since disk configuration alone
does not establish effective scheduling. Unknown evidence is never reported as
drift. Health and scheduling findings are diagnostic observations only;
hostctl never starts, stops, reloads, installs, updates, or rewrites a
third-party unit.

## Cutover

Graduation requires recorded comparisons against direct launchd and systemd
authority. Ownership does not transfer to hostctl: the cutover parks any
incumbent aggregate health wrapper and routes lifecycle work directly through
the retained native supervisor or application authority. Reversal restores the
aggregate wrapper without changing any native unit.
