# Machine-output contract (draft v0)

Status: draft. The error shape is taken from agentctl's
`schemas/error.schema.json`, which already exists. The success shape is a
proposal that still has to be checked against real command output in each
producer. Until a producer confirms it, consumers must not depend on the
success shape beyond the fields named here.

## Envelope

Success:

```json
{"ok": true, "schema": "urn:<tool>:schema:<name>:v1", "schema_version": 1, "result": {}, "warnings": []}
```

Failure:

```json
{"ok": false, "schema_version": 1,
 "error": {"code": "usage", "message": "...", "retryable": false, "exit_code": 2,
           "details": {}, "next_actions": []}}
```

`error.code` values come from a closed registry in the producer. Each
`next_actions` entry carries `label`, `argv`, `mutates` and
`side_effect_class`, so an agent can tell whether a suggested command changes
state.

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
