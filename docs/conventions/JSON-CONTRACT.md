# Machine-output contract (draft v0)

Status: draft v0.1. The envelope below was checked on 2026-11-06 against real
output from agentctl (`agentctl --json version`, a usage error, and a
not-found error). The producer status table at the end records where hostctl
differs. Consumers must not depend on any field that a producer's own status
row does not confirm.

## Envelope

Success, as agentctl prints it:

```json
{"ok": true, "schema_version": 1, "result": {}, "warnings": [], "next_actions": []}
```

Failure, as agentctl prints it:

```json
{"ok": false, "schema_version": 1,
 "error": {"code": "usage", "message": "...", "retryable": false, "exit_code": 2,
           "details": {}, "next_actions": []},
 "warnings": []}
```

`schema` (a `urn:<tool>:schema:<name>:v1` identifier) is optional. agentctl does
not emit it; a producer may add it, and a consumer must not require it.

`error.code` values come from a closed registry in the producer. Each
`next_actions` entry carries `label`, `argv`, `mutates`, `side_effect_class` and
`preconditions`, so an agent can tell whether a suggested command changes
state.

Every machine-output command accepts `--json`, which means `--output json`. It
is refused together with `--output text` rather than letting the last flag win.

## Exit codes

Baseline, taken from agentctl's error schema. A producer may use a subset.

| Exit | Error codes |
| --- | --- |
| 0 | success |
| 1 | degraded or partial result (convention, not an error code) |
| 2 | `usage`, `unsupported_schema` |
| 3 | `not_found`, `cursor_expired` |
| 4 | `ambiguous_reference` |
| 5 | `capability_unavailable` |
| 6 | `dependency_unavailable` |
| 7 | `authentication_required`, `authorization_denied` |
| 8 | `conflict`, `invalid_state` |
| 9 | `timeout` |
| 10 | `attention_required` |
| 11 | `execution_failed`, `remote_failure` |
| 12 | `execution_cancelled` |
| 13 | `execution_unknown`, `unknown_state` |
| 70 | `internal` |

## Producer status

| Producer | Envelope | Exit codes | `--json` | Checksums |
| --- | --- | --- | --- | --- |
| agentctl | Matches this document. Verified 2026-11-06. | Matches the table above. Verified in `internal/output/error.go`. | Added 2026-11-06 | `SHA256SUMS` |
| hostctl | Differs. `schema_version` is the string `"1.0"`. Success documents carry a `result`, and failures use an `errors` array with no `error` object. | Its own table: 1 usage, 2 refusal, 3 partial, 4 config, 5 operational. The table is reported by `hostctl version` as `exit_codes`. Exit 1 means usage in hostctl and degraded in this baseline. | Added 2026-11-06 | `SHA256SUMS` |

Consumers of hostctl read `schema_version` as the string `"1.0"` and the exit
codes from `hostctl version`, not from the baseline table.

Decided 2026-11-07: hostctl keeps its own exit-code table. Remapping it to the
baseline would change what exit 2 and exit 3 mean for existing callers. The
table is discoverable through `hostctl version`, which is enough for a consumer.

Usage errors that occur before a command runs are printed as plain text on
stderr with exit code 1 in hostctl. Machine-output consumers must treat a
non-JSON stdout as a failure of the invocation.

Decided 2026-11-07: this stays. The read-only conformance gate requires an
argv parse failure to write usage to stderr and nothing to stdout, so a parse
failure never looks like an envelope.

## Compatibility rules

- Within a major version a producer may add optional fields, warnings and
  `error.details` keys. It never removes or retypes a field.
- A breaking change gets a new `schema_version`. The producer may keep the old
  version available for one release.
- Consumers ignore fields they do not know.
- Consumers check `schema_version` before reading. An unsupported version is
  `unsupported_schema`, exit 2, and the consumer uses no partial data.
- A consumer must not reject a whole document because one closed-vocabulary
  value is unknown. It marks that item `unknown`, counts it, and keeps the rest.
  A strict loader that fails the whole report on one new value turns a producer
  upgrade into an outage for the consumer.
- A consumer states the minimum producer version it needs, in its own config or
  README.

## Discovery

`<tool> schema` lists the schemas a producer emits. hostctl already has this
command, so other tools extend their own `schema` command rather than adding a
second one.

## Vendoring

A consumer copies the schema file it depends on into its own repository, with a
PROVENANCE note recording the source repository, tag and commit. There is no
shared schema repository.

## Tests

- Each producer keeps golden JSON that validates against its own schema, and
  runs that check in `make check`.
- Each consumer keeps a test that feeds it a malformed or unsupported-version
  response and checks that it fails closed.

## First contracts, ordered by number of consumers

1. agentctl envelope, for delegate, inbox and await results. A coordination
   tool reads these.
2. fleetctl `status --format json`. A sync tool reads it over ssh.
3. hostctl `context` and `config source status`. Config repositories and
   operators read these.

File formats shared between tools (ledgers, TSV tables, plist and unit files)
follow the same versioning rule. The writing tool owns the format and documents
it in its own repository. They are not part of this JSON contract.
