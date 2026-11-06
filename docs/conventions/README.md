# Shared tool conventions

This directory holds the cross-tool conventions for the agent tooling family:
the rules that CLIs in these repositories share, and the JSON contract that
one tool may rely on from another.

| File | Purpose |
| --- | --- |
| [CONVENTIONS.md](CONVENTIONS.md) | Layout, flags, config, install, landing and secret rules |
| [JSON-CONTRACT.md](JSON-CONTRACT.md) | Machine-output envelope, exit codes, compatibility rules |
| [INVENTORY.md](INVENTORY.md) | Which tools exist, what they produce, and what reads them |

Status: draft v0. Each repository adopts these documents by its own pull
request. Adopting a rule never requires another tool to be installed.

These documents are operational, not normative for any one tool. A tool's own
README and specification still win for that tool's behaviour.
