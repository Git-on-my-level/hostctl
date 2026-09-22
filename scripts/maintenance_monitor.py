#!/usr/bin/env python3
"""Receipt consumer for an existing scheduler; fleet facts live in --config.

No discovery walk, cleanup, supervisor changes, or outbound notifications.
Stdout contains deduplicated alert/recovery lines for the incumbent scheduler.
--observe-only --json performs no monitor-state writes or alert delivery.
"""
import argparse
import concurrent.futures
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile


def stamp(value):
    try:
        dt = datetime.fromisoformat(value.replace("Z", "+00:00"))
        return dt.timestamp() if dt.tzinfo is not None else None
    except (ValueError, AttributeError):
        return None


def classify(envelope, host, now):
    if (envelope.get("command") != "storage.activity" or envelope.get("ok") is not True
            or envelope.get("limits", {}).get("limited") is not False):
        return {"host": host["name"], "state": "FAILING", "faults": ["activity_incomplete"]}
    result = envelope.get("result", {})
    rows = result.get("rows", [])
    faults, pending = [], []
    if result.get("coverage") != "prescribed_auto_classes":
        faults.append("coverage_unknown")
    for scope in host["scopes"]:
        label = scope or "whole_host"
        matches = [r for r in rows if r.get("scope") == scope]
        if len(matches) != 1 or matches[0].get("receipt_verified") is not True:
            faults.append(label + ":receipt_unavailable")
            continue
        row = matches[0]
        health = row.get("health", {})
        last = health.get("state", {}).get("last", {})
        # A config update is explicit drift, not permission to certify old work.
        if row.get("prescription_match") != "same":
            faults.append(label + ":prescription_not_current")
        if last.get("outcome") == "running":
            started = stamp(last.get("started_at"))
            if started is None or now < started or now-started > host["max_run_seconds"]:
                faults.append(label + ":unfinished_overdue")
            else:
                pending.append(label + ":unfinished_liveness_unverified")
            continue
        completed = stamp(last.get("completed_at"))
        if completed is None or now < completed or now-completed > host["stale_after_seconds"]:
            faults.append(label + ":stale_or_invalid_time")
        elif health.get("healthy") is not True:
            assessment = health.get("assessment", {})
            faults.append(label + ":" + health.get("status", "unknown") + ":" + assessment.get("execution", "unknown"))
    return {"host": host["name"], "state": "FAILING" if faults else "PENDING" if pending else "GREEN",
            "faults": sorted(set(faults)), "pending": pending}


def gather(host, now):
    if host["mode"] == "local":
        command = [str(Path.home()/".local/bin/hostctl"), "storage", "activity"]
    else:
        command = ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15",
                   "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=2",
                   host["name"], '"$HOME/.local/bin/hostctl" storage activity']
    try:
        # Keep memory bounded even if a transport emits unexpected diagnostics.
        with tempfile.TemporaryFile() as output:
            proc = subprocess.run(command, stdout=output, stderr=subprocess.DEVNULL, timeout=25)
            size = output.tell()
            if proc.returncode != 0 or size > 2**20:
                raise ValueError("command_failed_or_output_limit")
            output.seek(0)
            envelope = json.load(output)
        return classify(envelope, host, now)
    except (OSError, ValueError, subprocess.TimeoutExpired, TypeError, KeyError, AttributeError):
        return {"host": host["name"], "state": "UNREACHABLE", "faults": ["activity_unavailable"]}


def policy(records, state, now):
    lines = []
    hosts = state.setdefault("hosts", {})
    for rec in records:
        old = hosts.setdefault(rec["host"], {})
        bad = rec["state"] in ("FAILING", "UNREACHABLE")
        if rec["state"] == "PENDING":
            # Unfinished is not verified recovery and must not clear an alert.
            # It still breaks a streak of consecutive failing observations.
            old["bad_streak"] = 0
            continue
        if not bad:
            if old.get("alerting"):
                lines.append(f"[hostctl] RECOVERY {rec['host']} -> GREEN")
            old.update(alerting=False, bad_streak=0, failure_signature=None)
            continue
        old["bad_streak"] = old.get("bad_streak", 0)+1
        signature = rec["state"]+":"+",".join(rec["faults"])
        last_alert = stamp(old.get("last_alerted_at"))
        same = old.get("alerting") and old.get("failure_signature") == signature
        if old["bad_streak"] < 2 or same and last_alert is not None and 0 <= now-last_alert < 86400:
            continue
        kind = "DIGEST" if same else "ALERT"
        lines.append(f"[hostctl] {kind} {rec['host']} {signature}")
        old.update(alerting=True, failure_signature=signature,
                   last_alerted_at=datetime.fromtimestamp(now, timezone.utc).isoformat())
    return lines


def load_config(path):
    value = json.loads(Path(path).read_text())
    hosts = value["hosts"]
    if not isinstance(hosts, list) or not 1 <= len(hosts) <= 32:
        raise ValueError("expected 1..32 enrolled hosts")
    names = set()
    for host in hosts:
        name = host["name"]
        if not isinstance(name, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]*", name) or name in names:
            raise ValueError("invalid or duplicate SSH host name")
        names.add(name)
        if host["mode"] not in ("local", "ssh"):
            raise ValueError("invalid host mode")
        scopes = host["scopes"]
        if (not isinstance(scopes, list) or not 1 <= len(scopes) <= 128
                or any(not isinstance(s, str) for s in scopes) or len(scopes) != len(set(scopes))):
            raise ValueError("expected unique explicit receipt scopes")
        for key in ("stale_after_seconds", "max_run_seconds"):
            if type(host[key]) is not int or host[key] <= 0:
                raise ValueError("expected positive cadence/run budget")
    return hosts


def save_state(path, state):
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".monitor-", dir=path.parent)
    try:
        with os.fdopen(fd, "w") as f:
            json.dump(state, f, sort_keys=True)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, path)
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", required=True)
    parser.add_argument("--state", type=Path)
    parser.add_argument("--json", action="store_true")
    parser.add_argument("--observe-only", action="store_true")
    args = parser.parse_args()
    if not args.observe_only and args.state is None:
        parser.error("--state is required unless --observe-only")
    now = datetime.now(timezone.utc).timestamp()
    hosts = load_config(args.config)
    with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
        records = list(pool.map(lambda h: gather(h, now), hosts))
    lines = []
    if not args.observe_only:
        try:
            state = json.loads(args.state.read_text())
            if not isinstance(state.get("hosts"), dict):
                raise ValueError("invalid monitor state")
        except FileNotFoundError:
            state = {"hosts": {}}
        lines = policy(records, state, now)
        save_state(args.state, state)
    if args.json:
        print(json.dumps({"records": records, "alerts": lines}, indent=2))
    elif lines:
        print("\n".join(lines))


if __name__ == "__main__":
    main()
