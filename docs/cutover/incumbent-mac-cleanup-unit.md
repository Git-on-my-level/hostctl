# Incumbent macOS cleanup unit inventory

Recorded on 2026-08-23 from this laptop, read-only.

Incumbent launchd job:

- domain: `gui/501`
- label: `com.dazheng.mac-cleanup`
- plist: `/Users/dazheng/Library/LaunchAgents/com.dazheng.mac-cleanup.plist`
- loaded job state: `not running` between scheduled invocations; `active count = 0`
- loaded job path: `/Users/dazheng/Library/LaunchAgents/com.dazheng.mac-cleanup.plist`
- last observed run: `runs = 1`, `last exit code = 0`

`not running` is the expected idle state for this scheduled one-shot. The job is
still loaded: `launchctl print` shows a watching calendar event channel with
`watching = 1`.

## Field-by-field inventory

“Must” means the derived hostctl unit needs the same behavior or a directly
equivalent adapter representation. It does not mean that hostctl should reuse
the incumbent's label, command, or log file names. “Nice” is useful evidence but
does not block parity. “Omit-with-reason” is intentionally absent from the
incumbent and has no value to carry forward.

| Incumbent field | Observed value | Derived hostctl unit | Reason |
| --- | --- | --- | --- |
| Supervisor domain/type | `gui/501`; `type = LaunchAgent` | **must** | Keep the equivalent user-session placement and LaunchAgent semantics. The derived label and plist path must be hostctl-owned. |
| `Label` | `com.dazheng.mac-cleanup` | **must** | The derived unit needs a stable, hostctl-owned identity in the user supervisor domain. The exact label must differ so hostctl does not claim this incumbent. |
| `Program` | No explicit plist key. `launchctl print` reports `/Users/dazheng/machine-config/macctl`, inferred from `ProgramArguments[0]`. | **must** | Preserve a direct executable invocation. The exact program changes to the derived hostctl binary by design. |
| `ProgramArguments` | `[/Users/dazheng/machine-config/macctl, cleanup, auto, --quiet]` | **must** | Preserve a scheduled one-shot with the intended cleanup verb and non-interactive mode. The derived argv is hostctl's own contract, not this incumbent argv. |
| `StartCalendarInterval` | `{ Hour = 4; Minute = 15 }` — daily at local 04:15. Live event descriptor has `Minute = 15`, `Hour = 4`. | **must** | This is the incumbent schedule and is part of M4 criterion 7. A different schedule requires an explicit prescription-level decision. |
| `EnvironmentVariables` | `PATH=/Users/dazheng/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin` | **must** | Preserve deterministic executable lookup, or provide an equivalent adapter guarantee. Dropping the custom PATH without an equivalent is an M4 blocker. |
| `WorkingDirectory` | No plist key; not printed by `launchctl print`. | **omit-with-reason** | The incumbent declares no working directory. Its executable and all observed arguments are absolute or flags, so there is no cwd behavior to preserve. |
| `Nice` | No plist key; no live value printed. | **omit-with-reason** | No nice adjustment is part of the incumbent. |
| `ProcessType` | `Background` | **must** | Preserve background scheduling/priority semantics in the derived adapter. |
| `StandardOutPath` | `/Users/dazheng/Library/Logs/machine-config/cleanup.log` | **must** | Preserve durable separation of stdout. The derived unit must use an equivalent hostctl-owned destination, not necessarily this incumbent path. |
| `StandardErrorPath` | `/Users/dazheng/Library/Logs/machine-config/cleanup.error.log` | **must** | Preserve durable separation of stderr. The derived unit must use an equivalent hostctl-owned destination, not necessarily this incumbent path. |
| `WatchPaths` | No plist key; no live value printed. | **omit-with-reason** | The incumbent is calendar-triggered only; it has no filesystem watch trigger to reproduce. |
| `ThrottleInterval` | No plist key; no live value printed. | **omit-with-reason** | No explicit incumbent throttle is present. Do not invent one while claiming parity. |
| `RunAtLoad` | No plist key; effective default is false. No load-time run appears in the live event triggers. | **omit-with-reason** | The incumbent does not run immediately when loaded. The derived unit must retain one-shot calendar behavior, but it need not serialize an absent default key. |
| `KeepAlive` | No plist key; effective default is false. The calendar event reports `keepalive = 0`. | **omit-with-reason** | The incumbent is not a resident or restart-kept-alive job. The derived unit must not add keep-alive behavior. |
| `GroupName` | No plist key; no live value printed. | **omit-with-reason** | No process group is requested by the incumbent. |
| `LimitLoadToSessionType` | No plist key; no live value printed. | **omit-with-reason** | No additional session-type restriction is declared. The required equivalent is the user-domain placement (`gui/$UID`), recorded above, not this absent key. |

### Additional observed priority field

The plist also contains `LowPriorityIO = true`. The live job reports
`properties = low priority i/o | inferred program | managed LWCR`, and
`spawn type = background (5)`. This is not one of the requested named rows, but
it is a real incumbent property and is included in the parity decision:

| Incumbent field | Observed value | Derived hostctl unit | Reason |
| --- | --- | --- | --- |
| `LowPriorityIO` | `true` | **must** | Preserve the incumbent's low-priority I/O behavior, or use the target supervisor's documented equivalent. Omitting it without an equivalent would leave a priority difference unexplained and block M4. |

## Evidence excerpts

On-disk plist, from `plutil -p`:

```text
EnvironmentVariables.PATH = /Users/dazheng/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
Label = com.dazheng.mac-cleanup
LowPriorityIO = true
ProcessType = Background
ProgramArguments = [
  /Users/dazheng/machine-config/macctl
  cleanup
  auto
  --quiet
]
StandardErrorPath = /Users/dazheng/Library/Logs/machine-config/cleanup.error.log
StandardOutPath = /Users/dazheng/Library/Logs/machine-config/cleanup.log
StartCalendarInterval = { Hour = 4; Minute = 15 }
```

Live `launchctl print gui/501/com.dazheng.mac-cleanup`:

```text
path = /Users/dazheng/Library/LaunchAgents/com.dazheng.mac-cleanup.plist
type = LaunchAgent
state = not running
program = /Users/dazheng/machine-config/macctl
stdout path = /Users/dazheng/Library/Logs/machine-config/cleanup.log
stderr path = /Users/dazheng/Library/Logs/machine-config/cleanup.error.log
environment.PATH = /Users/dazheng/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin
event trigger stream = com.apple.launchd.calendarinterval
event trigger descriptor = { "Minute" => 15, "Hour" => 4 }
event channel watching = 1
spawn type = background (5)
properties = low priority i/o | inferred program | managed LWCR
```

The live print also showed supervisor-supplied values that are not declared by
this plist: inherited `SSH_AUTH_SOCK`, default `PATH=/usr/bin:/bin:/usr/sbin:/sbin`,
`OSLogRateLimit=64`, and `XPC_SERVICE_NAME=com.dazheng.mac-cleanup`. Those are
launchd/runtime context rather than incumbent desired-state fields and should
not be copied as derived-unit configuration. `minimum runtime = 10` and `exit
timeout = 5` were also reported as supervisor defaults, not plist keys.

## M4 blocking conclusion

The derived unit must not lack an equivalent for any of these incumbent
behaviors: the daily 04:15 local calendar trigger, the scheduled cleanup argv
contract, the custom PATH (or an equivalent deterministic executable
resolution), background execution, low-priority I/O, and separated stdout and
stderr logging. Any one of those omissions is an unexplained field difference
and blocks M4 criterion 7.

The absent fields (`WorkingDirectory`, `Nice`, `WatchPaths`, `ThrottleInterval`,
`RunAtLoad`, `KeepAlive`, `GroupName`, and `LimitLoadToSessionType`) do not block
M4 because the incumbent declares none of them; the derived unit must still
avoid adding `RunAtLoad`, `KeepAlive`, or a filesystem-watch trigger that would
change its one-shot calendar semantics.

No launchd state or plist was changed, and no hostctl unit was installed,
loaded, unloaded, or enabled.
