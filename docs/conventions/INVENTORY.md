# Tool inventory (draft v0)

Snapshot taken on 2026-11-06 from each repository's README, agent instructions
and schema files. Source code was not read for most rows, so the machine-output
column reports what the documentation states. No host names are listed here.

| Tool | Role | Language | Machine output | Config | Release and landing |
| --- | --- | --- | --- | --- | --- |
| hostctl | Operates one host: storage, secrets, supervisor units | Go | Results in a `result` member; `schema` command | `hostctl-config`, a managed checkout | `make release` builds binaries and `SHA256SUMS`; `scripts/install.sh`. Pre-push gate; hosted CI disabled |
| agentctl | Delegates runs to other coding agents (pre-1.0) | Go | JSON Schema files in `schemas/`, each with `schema_version` | `agentctl-config`, managed checkout, one bundle per host | GitHub Release tarballs with `SHA256SUMS`; config changes go by PR |
| fleetctl | Read-only fleet triage | Go | `--format json` on status, drift and explain; `schema/report.md` | TSV tables | No release; commits go straight to `main` |
| coordkit | Message bus over an append-only JSONL file | Python | Not read at code level | `coordkit.toml` | No package release; install from a clone or wheel |
| anx-fleet-sync | Ingests sources into ANX initiatives | Python | Calls `anx --json`; pins `anx` at v0.12.10 or later | JSON | Git clone copied to a stable path |
| agent-nexus (ANX) | CLI and core, with a web UI | Go | `--json` on commands | ANX workspace | GitHub Releases with `checksums.txt` |
| hostctl-config | Reviewed host prescriptions for hostctl | Data | Not applicable | Source of hostctl's config | Direct to `main` behind a pre-push gate |
| agentctl-config | Reviewed agent configuration for agentctl | Data | Not applicable | Source of agentctl's config | Pull request for every change, with a daily judge |

Not yet surveyed for these conventions: zk-relay, tailslip and agent-nexus-saas.
The multica repository is a product fork and is out of scope.

Known cross-tool placements to move: the ZCode launcher kept in `hostctl-config`
belongs to agentctl, and the loop manifests kept there are read by anx-fleet-sync.
