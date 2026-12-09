#!/usr/bin/env python3
"""Receipt consumer for existing schedulers; fleet facts live in --config.

No discovery walk, cleanup, supervisor changes, or outbound notifications.
Configured wrapper receipts and optional hostctl supervisor capability probes
are read-only observations; transport and maintenance health stay separate.
Stdout is one short, phone-readable delivery message for the incumbent
scheduler; the stable `[hostctl]` alert/recovery lines for replay are carried
by --json (`alerts`).
--observe-only --json performs no monitor-state writes or alert delivery.
"""
import argparse
import concurrent.futures
from datetime import datetime, timezone
import json
import math
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time


# Observation imports must not create __pycache__ beside the installed reader.
sys.dont_write_bytecode = True

MAX_CAPTURE_BYTES = 2**20
COMMAND_TIMEOUT_SECONDS = 25


def _iso_text(value):
    """Normalize RFC3339Nano so Python 3.9 fromisoformat can parse it.

    3.9 accepts only 3 or 6 fractional digits. hostctl emits variable width
    (for example 5), and a parse failure is classified as a stale receipt.
    """
    text = value.replace("Z", "+00:00")
    match = re.fullmatch(r"(.*)\.(\d+)([+-].*)", text)
    if match:
        text = match.group(1) + "." + match.group(2)[:6].ljust(6, "0") + match.group(3)
    return text


def stamp(value):
    try:
        dt = datetime.fromisoformat(_iso_text(value))
        return dt.timestamp() if dt.tzinfo is not None else None
    except (ValueError, AttributeError):
        return None


def iso_at(now):
    return datetime.fromtimestamp(now, timezone.utc).isoformat()


def _verified_record(host, state, faults, now):
    """Create a record for a completed, parseable hostctl observation.

    ``state`` remains the historical top-level field used by the alert policy.
    ``availability`` and ``maintenance_state`` make its two meanings explicit
    to JSON consumers without changing the existing alert text contract.
    """
    return {
        "host": host["name"],
        "state": state,
        "maintenance_state": state,
        "availability": "available",
        "availability_fault": None,
        "observation_status": "verified",
        "observed_at": iso_at(now),
        "faults": sorted(set(faults)),
        "pending": [],
    }


def _age(seconds_at, now):
    parsed = stamp(seconds_at)
    if parsed is None or now < parsed:
        return None
    return int(now - parsed)


def _scope_evidence(rows, now):
    """Keep bounded, receipt-age evidence without retaining full result rows."""
    evidence = []
    for row in rows[:128]:
        if not isinstance(row, dict):
            continue
        receipt_verified = row.get("receipt_verified") is True
        health = row.get("health") if isinstance(row.get("health"), dict) else {}
        state = health.get("state") if isinstance(health.get("state"), dict) else {}
        last = state.get("last") if isinstance(state.get("last"), dict) else {}
        completed_at = (row.get("completed_at") or last.get("completed_at")) if receipt_verified else None
        outcome = (row.get("outcome") or last.get("outcome")) if receipt_verified else None
        evidence.append({
            "scope": row.get("scope"),
            "receipt_verified": receipt_verified,
            "outcome": outcome,
            "completed_at": completed_at,
            "age_seconds": _age(completed_at, now),
        })
    return evidence


LOCK_STARVED_AFTER = 3


def _safe_admission_code(value):
    if isinstance(value, str) and re.fullmatch(r"[a-z][a-z0-9_]{0,127}", value):
        return value
    return "unknown"


def _admission_observation(label, row, completed_at, now, enabled):
    """Inspect admission independently of execution receipt health."""
    if not enabled:
        return [], None
    admission = row.get("admission")
    if row.get("admission_verified") is not True or not isinstance(admission, dict):
        return [label + ":admission_unavailable"], {
            "scope": label, "verified": False, "outcome": None, "code": None,
        }
    outcome = admission.get("outcome")
    code = _safe_admission_code(admission.get("code"))
    evidence = {
        "scope": label, "verified": True, "outcome": outcome,
        "code": code if outcome == "refused" else None,
        "started_at": admission.get("started_at"),
        "completed_at": admission.get("completed_at"),
    }
    faults = []
    # Contention skips exit 0 but are counted by hostctl; a sustained streak
    # (hostctl's LockStarvedAfter, also storage doctor's threshold) means no
    # admitted run is happening. A single skip remains a normal race.
    skips = admission.get("consecutive_lock_skips")
    if isinstance(skips, int) and not isinstance(skips, bool):
        evidence["consecutive_lock_skips"] = skips
        if skips >= LOCK_STARVED_AFTER:
            faults.append(label + ":admission_lock_starved")
    started = stamp(admission.get("started_at"))
    if started is None:
        return faults + [label + ":admission_invalid_time"], evidence
    if outcome in ("admitted", "refused", "skipped"):
        completed = stamp(admission.get("completed_at"))
        if completed is None or completed < started or completed > now:
            faults.append(label + ":admission_invalid_time")
        else:
            if outcome == "refused":
                faults.append(label + ":admission_refused:" + code)
            receipt_completed = stamp(completed_at)
            if outcome != "skipped" and receipt_completed is not None and started > receipt_completed:
                faults.append(label + ":admission_newer_than_receipt")
    elif outcome == "attempted":
        if admission.get("completed_at") not in (None, ""):
            faults.append(label + ":admission_invalid_time")
        receipt_completed = stamp(completed_at)
        if receipt_completed is not None and started > receipt_completed:
            faults.append(label + ":admission_newer_than_receipt")
    else:
        faults.append(label + ":admission_invalid_outcome")
    return faults, evidence


def _unverified_record(host, fault, *, availability, availability_fault=None,
                       returncode=None):
    """Create a bounded diagnostic for an unavailable/unverified observation."""
    record = {
        "host": host["name"],
        # Preserve the pre-existing state vocabulary for the Hermes policy.
        # Consumers must use maintenance_state to avoid treating this as health.
        "state": "UNREACHABLE",
        "maintenance_state": "UNKNOWN",
        "availability": availability,
        "availability_fault": availability_fault or fault,
        "observation_status": "unverified",
        "observed_at": None,
        "faults": [fault],
        "pending": [],
    }
    if returncode is not None:
        record["command_exit_code"] = returncode
    return record


def _terminate(proc):
    """Stop a bounded probe and reap it, including an SSH child process."""
    try:
        if os.name == "posix":
            os.killpg(proc.pid, signal.SIGKILL)
        else:
            proc.kill()
    except (OSError, ProcessLookupError):
        pass
    try:
        proc.wait(timeout=2)
    except (OSError, subprocess.TimeoutExpired):
        proc.kill()
        proc.wait()


def run_bounded(command, *, timeout=COMMAND_TIMEOUT_SECONDS,
                max_bytes=MAX_CAPTURE_BYTES):
    """Run a probe with bounded disk capture and no diagnostic output capture.

    The caller receives either a completed ``(returncode, bytes)`` tuple or a
    small failure reason. Stderr is intentionally discarded because host
    output can contain paths, provider details, or credentials.
    """
    try:
        with tempfile.TemporaryFile() as output:
            kwargs = {"stdout": output, "stderr": subprocess.DEVNULL}
            if os.name == "posix":
                kwargs["start_new_session"] = True
            proc = subprocess.Popen(command, **kwargs)
            deadline = time.monotonic() + timeout
            failure = None
            while proc.poll() is None:
                size = os.fstat(output.fileno()).st_size
                if size > max_bytes:
                    failure = "activity_output_limit"
                    _terminate(proc)
                    break
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    failure = "ssh_timeout" if command and command[0] == "ssh" else "hostctl_timeout"
                    _terminate(proc)
                    break
                time.sleep(min(0.05, remaining))
            returncode = proc.returncode
            if failure is not None:
                return None, failure
            size = os.fstat(output.fileno()).st_size
            if size > max_bytes:
                return None, "activity_output_limit"
            output.seek(0)
            return returncode, output.read(max_bytes + 1)
    except OSError:
        return None, "ssh_unavailable" if command and command[0] == "ssh" else "hostctl_unavailable"


def classify(envelope, host, now):
    if not isinstance(envelope, dict):
        return _unverified_record(host, "activity_invalid_envelope", availability="available")
    limits = envelope.get("limits")
    result = envelope.get("result")
    if (envelope.get("command") != "storage.activity" or envelope.get("ok") is not True
            or not isinstance(limits, dict) or limits.get("limited") is not False
            or not isinstance(result, dict) or not isinstance(result.get("rows"), list)
            or any(not isinstance(row, dict) for row in result.get("rows", []))):
        return _unverified_record(host, "activity_invalid_envelope", availability="available")
    rows = result.get("rows", [])
    faults, pending = [], []
    all_receipts_verified = True
    admission_evidence = []
    admission_coverage = result.get("admission_coverage")
    admission_ready = admission_coverage == "eligible_auto_attempts_after_ready_and_claim_gates"
    if result.get("coverage") != "prescribed_auto_classes":
        faults.append("coverage_unknown")
    for scope in host["scopes"]:
        label = scope or "whole_host"
        matches = [r for r in rows if r.get("scope") == scope]
        if len(matches) != 1:
            faults.append(label + ":receipt_unavailable")
            all_receipts_verified = False
            continue
        row = matches[0]
        health = row.get("health", {})
        completed_at = None
        if isinstance(health, dict):
            health_state = health.get("state", {})
            if isinstance(health_state, dict):
                last = health_state.get("last", {})
                if isinstance(last, dict):
                    completed_at = last.get("completed_at")
        admission_faults, admission_record = _admission_observation(
            label, row, completed_at, now, admission_ready)
        faults.extend(admission_faults)
        if admission_record is not None:
            admission_evidence.append(admission_record)
        if row.get("receipt_verified") is not True:
            faults.append(label + ":receipt_unavailable")
            all_receipts_verified = False
            continue
        if not isinstance(health, dict):
            return _unverified_record(host, "activity_invalid_envelope", availability="available")
        health_state = health.get("state", {})
        if not isinstance(health_state, dict):
            return _unverified_record(host, "activity_invalid_envelope", availability="available")
        last = health_state.get("last", {})
        if not isinstance(last, dict):
            return _unverified_record(host, "activity_invalid_envelope", availability="available")
        if scope == "" and host.get("storage_slo"):
            faults.extend(storage_slo_faults(health_state, host["storage_slo"], now))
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
        if completed is None or now < completed:
            faults.append(label + ":stale_or_invalid_time")
        elif now-completed > host["stale_after_seconds"]:
            # Same distinction as the wrapper path: a stale receipt whose
            # last run was green is schedule drift (digest-only downstream);
            # stale evidence of a failing run still pages.
            assessment = health.get("assessment", {})
            clean_execution = (health.get("healthy") is True or
                               isinstance(assessment, dict) and assessment.get("execution") == "clear")
            if last.get("outcome") in ("succeeded", "no_work") and clean_execution:
                faults.append(label + ":stale_receipt:green_receipt")
            else:
                faults.append(label + ":stale_or_invalid_time")
        elif health.get("healthy") is not True:
            assessment = health.get("assessment", {})
            if not isinstance(assessment, dict):
                return _unverified_record(host, "activity_invalid_envelope", availability="available")
            fault = label + ":" + health.get("status", "unknown") + ":" + assessment.get("execution", "unknown")
            retention = assessment.get("retention", "unknown")
            if retention in ("safety_retained", "budget_deferred", "safety_and_budget"):
                fault += ":retention:" + retention
            faults.append(fault)
    state = "FAILING" if faults else "PENDING" if pending else "GREEN"
    record = _verified_record(host, state, faults, now)
    if not all_receipts_verified:
        # The alert state is failing, but execution health is unknown until
        # every expected receipt is observed. Do not fabricate health from a
        # stale or missing sibling receipt.
        record["maintenance_state"] = "UNKNOWN"
    record["pending"] = pending
    record["scope_evidence"] = _scope_evidence(rows, now)
    if admission_coverage is not None:
        record["admission_coverage"] = admission_coverage
        record["admission_evidence"] = admission_evidence[:128]
    return record


def storage_slo_faults(state, slo, now):
    """Receipt-backed SLOs page even if the last stale receipt was green.

    Unknown capacity is a breach, never zero deficit. Scoped receipts cannot
    satisfy these checks because the caller supplies only the whole-host row.
    """
    faults = []
    last = state.get("last", {})
    free = last.get("free_bytes_after")
    if type(free) not in (int, float) or not math.isfinite(free) or free < slo["target_free_gib"] * 2**30:
        faults.append("storage_slo:free_below_target_or_unknown")
    success = stamp(state.get("last_success_at"))
    if success is None or now < success or now-success > slo["success_within_seconds"]:
        faults.append("storage_slo:successful_run_overdue")
    failures = state.get("consecutive_failures")
    if type(failures) is not int or failures > slo["max_consecutive_failures"]:
        faults.append("storage_slo:failed_run_streak_or_unknown")
    return faults


def _supervisor_command(host):
    if host["mode"] == "local":
        return [str(Path.home()/".local/bin/hostctl"), "capabilities", "supervisor"]
    return ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15",
            "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=2",
            host["name"], '"$HOME/.local/bin/hostctl" capabilities supervisor']


def observe_supervisor(host):
    """Read optional hostctl-owned scheduling evidence without mutating it."""
    command = _supervisor_command(host)
    returncode, payload_or_fault = run_bounded(command)
    if returncode is None:
        fault = payload_or_fault
        return {
            "status": "unverified",
            "availability": "unavailable" if fault in ("ssh_timeout", "ssh_unavailable") else "available",
            "faults": ["scheduler:" + fault],
        }
    if returncode != 0:
        availability = "available" if host["mode"] == "local" else "unknown"
        fault = "scheduler_command_failed" if host["mode"] == "local" else "scheduler_ssh_or_command_failed"
        return {"status": "unverified", "availability": availability,
                "faults": ["scheduler:" + fault], "command_exit_code": returncode}
    try:
        envelope = json.loads(payload_or_fault)
        limits = envelope.get("limits")
        result = envelope.get("result")
        state = result.get("state") if isinstance(result, dict) else None
        if (not isinstance(envelope, dict) or envelope.get("command") != "capabilities.supervisor"
                or envelope.get("ok") is not True or not isinstance(limits, dict)
                or limits.get("limited") is not False or not isinstance(state, dict)
                or type(state.get("available")) is not bool
                or type(state.get("installed")) is not bool
                or type(state.get("loaded")) is not bool
                or not isinstance(state.get("drift"), list)):
            raise ValueError("scheduler_invalid_envelope")
    except (TypeError, ValueError, AttributeError):
        return {"status": "unverified", "availability": "available",
                "faults": ["scheduler:invalid_envelope"]}
    faults = []
    if state["available"] is not True:
        faults.append("scheduler:unavailable")
    if state["installed"] is not True:
        faults.append("scheduler:not_installed")
    if state["loaded"] is not True:
        faults.append("scheduler:not_loaded")
    if state["drift"]:
        faults.append("scheduler:drift")
    return {"status": "verified", "availability": "available",
            "state": "GREEN" if not faults else "FAILING", "faults": faults,
            "available": state["available"], "installed": state["installed"],
            "loaded": state["loaded"], "drift": state["drift"],
            "evidence": str(state.get("evidence", ""))[:1024],
            "evidence_truncated": len(str(state.get("evidence", ""))) > 1024}


def _actionable_scheduler_faults(record, scheduler):
    """Drop the known system-adapter false fault.

    launchctl print emits nested ``state =`` lines for calendar intervals.
    The system adapter treats a second line as ambiguous execution state and
    sets available=false even when the unit is loaded and the receipt is
    green. A real not-loaded, drift, or non-green receipt still pages.
    Remove this filter once every enrolled host runs a binary that ignores
    nested calendar state.
    """
    faults = list(scheduler.get("faults") or [])
    evidence = str(scheduler.get("evidence") or "")
    if (faults == ["scheduler:unavailable"]
            and "ambiguous native execution state" in evidence
            and record.get("maintenance_state") == "GREEN"):
        return []
    return faults


DIGEST_ONLY_FAULTS = re.compile(
    r"^(?:.+:)?partial:clear:retention:(?:safety_retained|budget_deferred|safety_and_budget)$"
    r"|^(?:scheduler:)?ssh_(?:or_command_failed|timeout|unavailable)$"
    r"|^(?:.+:)?stale_receipt:green_receipt$")


def _digest_only(faults):
    """Degraded-but-working evidence that reports, but never pages.

    Only a partial with clear execution and explicit proven retention is
    maintenance in progress. Blocked execution, unclassified skips and
    no-progress streaks remain actionable. A lone failed SSH probe can be
    a sleeping laptop; confirmed long outages still escalate. Mixed or
    unclassified faults never acquire quiet status from a neighboring retention.
    """
    return bool(faults) and all(DIGEST_ONLY_FAULTS.match(f) for f in faults)


def _failing_hosts(records):
    # A rollup may claim green only from explicit completed-green evidence.
    # Pending/unknown observations are not execution faults, but not healthy.
    return [r for r in records
            if r.get("state") != "GREEN"
            or r.get("maintenance_state", r.get("state")) != "GREEN"
            or r.get("availability", "available") != "available"]


def _rollup_faults(faults):
    text = ",".join(faults)
    return text if len(text) <= 80 else text[:80] + " [truncated]"


def rollup(records, severity):
    total = len(records)
    if severity == "GREEN":
        return f"[hostctl] ROLLUP fleet=GREEN {total}/{total} hosts green"
    failing = _failing_hosts(records)
    names = "; ".join(
        r["host"] + " " + r["state"] + ":" + _rollup_faults(r.get("faults", []))
        for r in failing)
    return (f"[hostctl] ROLLUP fleet=DEGRADED {total-len(failing)}"
            f"/{total} hosts green; failing: {names}")


def maybe_rollup(records, state, now):
    """Publish one bounded fleet line per day, or when severity changes.

    After the noise policy below, hourly silence means "no page-worthy
    change", which is indistinguishable from a dead cron job; the daily
    line makes known-good observable without resuming per-fault chatter.
    """
    snapshot = state.setdefault("rollup", {})
    severity = "DEGRADED" if _failing_hosts(records) else "GREEN"
    last = stamp(snapshot.get("last_sent_at"))
    if (last is not None and 0 <= now-last < 86400
            and snapshot.get("last_severity") == severity):
        return None
    snapshot.update(last_sent_at=iso_at(now), last_severity=severity)
    return rollup(records, severity)


def _attach_supervisor(record, host):
    scheduler = observe_supervisor(host)
    record["scheduler"] = scheduler
    faults = list(record.get("faults", []))
    scheduler_faults = _actionable_scheduler_faults(record, scheduler)
    faults.extend(scheduler_faults)
    if scheduler_faults:
        record["faults"] = sorted(set(faults))
        # Scheduler evidence is an independent gate. A pending receipt cannot
        # mask an unloaded or drifting hostctl unit. Keep the maintenance
        # dimension intact so callers can see that the receipt itself was
        # green/pending while the scheduler gate failed.
        record["state"] = "FAILING"
    return record


def gather(host, now):
    if host.get("receipt_source", "activity") == "wrapper_v1":
        try:
            from maintenance_sources import observe_local
            source_record = observe_local(host, now)
            state = source_record["state"]
            if state not in ("GREEN", "FAILING", "PENDING"):
                raise ValueError("wrapper_invalid_state")
            record = _verified_record(host, state, source_record.get("faults", []), now)
            record["pending"] = source_record.get("pending", [])
            for key in ("rows", "receipt_source", "assurance"):
                if key in source_record:
                    record[key] = source_record[key]
            record["scope_evidence"] = _scope_evidence(source_record.get("rows", []), now)
            if any(item.get("receipt_verified") is not True
                   for item in source_record.get("rows", []) if isinstance(item, dict)):
                record["maintenance_state"] = "UNKNOWN"
            return record
        except (ImportError, OSError, TypeError, ValueError, KeyError, AttributeError):
            return _unverified_record(host, "wrapper_observation_failed", availability="available")
    if host["mode"] == "local":
        command = [str(Path.home()/".local/bin/hostctl"), "storage", "activity"]
    else:
        command = ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15",
                   "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=2",
                   host["name"], '"$HOME/.local/bin/hostctl" storage activity']
    returncode, payload_or_fault = run_bounded(command)
    if returncode is None:
        fault = payload_or_fault
        return _unverified_record(
            host,
            fault,
            availability="unavailable" if fault in ("ssh_timeout", "ssh_unavailable") else "available",
        )
    if returncode != 0:
        # A completed local process proves local availability. SSH's 255 is
        # deliberately reported as unknown: it can mean transport refusal or
        # a remote command that chose the same exit code.
        availability = "available" if host["mode"] == "local" else "unknown"
        fault = "activity_command_failed" if host["mode"] == "local" else "ssh_or_command_failed"
        return _unverified_record(host, fault, availability=availability,
                                  returncode=returncode)
    try:
        envelope = json.loads(payload_or_fault)
    except (TypeError, ValueError):
        return _unverified_record(host, "activity_invalid_envelope", availability="available")
    try:
        record = classify(envelope, host, now)
        if host.get("supervisor_source") == "hostctl":
            return _attach_supervisor(record, host)
        return record
    except (TypeError, KeyError, AttributeError):
        return _unverified_record(host, "activity_invalid_envelope", availability="available")


def policy(records, state, now):
    lines = []
    hosts = state.setdefault("hosts", {})
    for rec in records:
        old = hosts.setdefault(rec["host"], {})
        # Keep the last parseable receipt separate from the current probe.
        # A transport failure can show this historical observation for
        # diagnosis, but it can never turn the current record green.
        if (rec.get("observation_status") == "verified"
                and rec.get("maintenance_state") in ("GREEN", "FAILING", "PENDING")):
            snapshot = {
                "state": rec["maintenance_state"],
                "monitor_state": rec["state"],
                "maintenance_state": rec["maintenance_state"],
                "faults": list(rec.get("faults", [])),
                "observed_at": rec.get("observed_at"),
                "scope_evidence": rec.get("scope_evidence", []),
            }
            old["last_verified_observation"] = snapshot
            rec["last_verified_observation"] = dict(snapshot, age_seconds=0,
                                                      historical=False)
        else:
            snapshot = old.get("last_verified_observation")
            if isinstance(snapshot, dict) and stamp(snapshot.get("observed_at")) is not None:
                age = max(0, int(now - stamp(snapshot["observed_at"])))
                historical = dict(snapshot, age_seconds=age, historical=True)
                evidence = []
                for item in snapshot.get("scope_evidence", []):
                    if isinstance(item, dict):
                        current = dict(item)
                        current["age_seconds"] = _age(current.get("completed_at"), now)
                        evidence.append(current)
                historical["scope_evidence"] = evidence
                rec["last_verified_observation"] = historical
        availability = rec.get("availability", "available")
        maintenance_state = rec.get("maintenance_state", rec.get("state"))
        old["dark_streak"] = (old.get("dark_streak", 0)+1
                              if availability in ("unavailable", "unknown") else 0)
        # A record can only recover when both transport and maintenance are
        # current and verified. Keep the old state field in the fallback so
        # records produced by the previous monitor remain valid.
        bad = (rec.get("state") in ("FAILING", "UNREACHABLE")
               or maintenance_state in ("FAILING", "UNKNOWN")
               or availability in ("unavailable", "unknown"))
        scheduler_faults = rec.get("scheduler", {}).get("faults", [])
        if (maintenance_state == "PENDING" and availability == "available"
                and not scheduler_faults):
            # Unfinished is not verified recovery and must not clear an alert.
            # It still breaks a streak of consecutive failing observations.
            old["bad_streak"] = 0
            old.pop("green_stale_since", None)
            continue
        if not bad and maintenance_state == "GREEN" and availability == "available":
            if old.get("alerting") or old.get("escalated"):
                lines.append(f"[hostctl] RECOVERY {rec['host']} -> GREEN")
            old.update(alerting=False, escalated=False, bad_streak=0, failure_signature=None)
            old.pop("green_stale_since", None)
            continue
        old["bad_streak"] = old.get("bad_streak", 0)+1
        signature = rec["state"]+":"+",".join(rec["faults"])
        last_alert = stamp(old.get("last_alerted_at"))
        same = old.get("alerting") and old.get("failure_signature") == signature
        # Digest-only evidence (a clean partial, a lone failed SSH probe)
        # never opens an incident and silently closes a paged one -- a
        # narrowing fault is not a recovery worth a message. It still ticks
        # bad_streak; a mixed or page-worthy fault then needs two
        # consecutive bad checks before it pages. Only hosts that stay
        # unreachable (not merely partially cleared) escalate at 4+
        # consecutive checks, once, then daily -- a sleeping laptop must
        # not page, but a host that stays dark is the thing to surface.
        if _digest_only(rec["faults"]):
            if old.get("alerting"):
                old.update(alerting=False, failure_signature=None)
            stays_dark = rec.get("availability") in ("unavailable", "unknown")
            if stays_dark:
                old.pop("green_stale_since", None)
            if stays_dark and old["dark_streak"] >= 4:
                last_alert = stamp(old.get("last_alerted_at"))
                if not (old.get("escalated") and last_alert is not None
                        and 0 <= now-last_alert < 86400):
                    lines.append(f"[hostctl] ALERT {rec['host']} {signature}")
                    old.update(escalated=True, failure_signature=signature,
                               last_alerted_at=datetime.fromtimestamp(now, timezone.utc).isoformat())
                continue
            # Use elapsed time, not invocation count: callers may poll faster
            # than hourly or miss ticks. Only continuous green-stale evidence
            # starts the 48-hour clock; mixed faults remain page-worthy.
            green_stale = (not stays_dark and rec["faults"]
                           and all(f.endswith(":stale_receipt:green_receipt") for f in rec["faults"]))
            if green_stale:
                since = stamp(old.get("green_stale_since"))
                if since is None or since > now:
                    since = now
                    old["green_stale_since"] = iso_at(now)
                if now-since >= 48*3600 and not (
                        old.get("escalated") and last_alert is not None
                        and 0 <= now-last_alert < 86400):
                    lines.append(f"[hostctl] ALERT {rec['host']} {signature}")
                    old.update(escalated=True, failure_signature=signature,
                               last_alerted_at=iso_at(now))
            else:
                old.pop("green_stale_since", None)
            continue
        old.pop("green_stale_since", None)
        if old["bad_streak"] < 2 or same and last_alert is not None and 0 <= now-last_alert < 86400:
            continue
        kind = "DIGEST" if same else "ALERT"
        lines.append(f"[hostctl] {kind} {rec['host']} {signature}")
        old.update(alerting=True, failure_signature=signature,
                   last_alerted_at=datetime.fromtimestamp(now, timezone.utc).isoformat())
    return lines


def load_config(path):
    try:
        from maintenance_sources import validate_host
    except ImportError:
        validate_host = None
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
        if "storage_slo" in host:
            slo = host["storage_slo"]
            expected = {"target_free_gib", "success_within_seconds", "max_consecutive_failures"}
            if (not isinstance(slo, dict) or set(slo) != expected
                    or any(type(slo[k]) is not int or slo[k] <= 0 for k in expected)
                    or "" not in scopes):
                raise ValueError("invalid storage SLO or missing whole-host scope")
        if validate_host is not None:
            validate_host(host)
        elif host.get("receipt_source", "activity") == "wrapper_v1":
            raise ValueError("wrapper receipt reader unavailable")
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


# Delivery text is for a phone. policy() and rollup() stay machine-stable
# so replay and tests can keep parsing [hostctl] ALERT / ROLLUP lines.
_FAULT_PHRASES = {
    "admission_lock_starved": "cleanup keeps skipping, storage lock busy",
    "admission_invalid_outcome": "admission result unrecognized",
    "admission_invalid_time": "admission time invalid",
    "admission_unavailable": "admission evidence missing",
    "admission_newer_than_receipt": "admission newer than the receipt",
    "coverage_unknown": "coverage unknown",
    "receipt_unavailable": "receipt missing",
    "receipt_unavailable_or_invalid": "receipt missing or unreadable",
    "prescription_not_current": "prescription out of date",
    "unfinished_overdue": "cleanup still running past its budget",
    "stale_or_invalid_time": "receipt stale or time invalid",
    "stale_receipt": "receipt stale",
    "stale_receipt:green_receipt": "receipt stale, last run was green",
    "partial:failed": "cleanup run failed",
    "partial:blocked": "cleanup blocked",
    "partial:clear": "cleanup finished unclean",
    "partial:uncertain": "cleanup result uncertain",
    "partial:wrapper_outcome": "cleanup partial",
    "failed:wrapper_outcome": "cleanup failed",
    "no_progress:clear": "no bytes reclaimed",
    "no_progress:blocked": "no progress, blocked",
    "blocked:blocked": "cleanup blocked by an error",
    # Clear execution with proven retention is the one benign retention shape
    # (the digest-only one). Every other retention is appended to its
    # execution diagnosis by _run_phrase, never substituted for it.
    "partial:clear:retention:safety_retained": "kept for safety",
    "partial:clear:retention:budget_deferred": "deferred, budget full",
    "partial:clear:retention:safety_and_budget": "kept for safety and budget",
    "scheduler:unavailable": "scheduler down",
    "scheduler:not_installed": "scheduler not installed",
    "scheduler:not_loaded": "scheduler not loaded",
    "scheduler:drift": "scheduler config drifted",
    "scheduler:invalid_envelope": "scheduler report unreadable",
    "scheduler:ssh_timeout": "scheduler check timed out",
    "scheduler:ssh_unavailable": "scheduler host unreachable",
    # observe_supervisor prefixes a name that already says scheduler, and
    # run_bounded's local faults arrive either bare (activity) or prefixed.
    "scheduler:scheduler_command_failed": "scheduler check failed",
    "scheduler:scheduler_ssh_or_command_failed": "scheduler check failed",
    "scheduler:hostctl_timeout": "scheduler check timed out",
    "scheduler:hostctl_unavailable": "scheduler check unavailable",
    "scheduler:activity_output_limit": "scheduler report too large",
    "ssh_timeout": "host check timed out",
    "ssh_unavailable": "host unreachable",
    "ssh_or_command_failed": "host check failed",
    "hostctl_timeout": "activity check timed out",
    "hostctl_unavailable": "activity check unavailable",
    "activity_output_limit": "activity report too large",
    "activity_command_failed": "activity check failed",
    "activity_invalid_envelope": "activity report unreadable",
    "activity_unavailable": "activity check unavailable",
    "wrapper_observation_failed": "local receipt check failed",
    "wrapper_invalid_state": "local receipt state invalid",
    "storage_slo:free_below_target_or_unknown": "free space below target, or unknown",
    "storage_slo:successful_run_overdue": "no successful cleanup in the window",
    "storage_slo:failed_run_streak_or_unknown": "failed-run streak, or unknown",
}
_SCOPE_BODY_PREFIXES = (
    "admission_", "partial:", "failed:", "no_progress:", "no_work:", "succeeded:",
    "stale_", "receipt_", "prescription_", "native_last_exit:", "unfinished_",
    "coverage_", "schedule_", "native_",
)
_MAX_SHOWN_FAULTS = 6


# Store.Health() status and Run.Assess() execution / retention, as the
# activity path joins them: <status>:<execution>[:retention:<retention>].
_RUN_STATUS = {
    "partial": "cleanup partial",
    "blocked": "cleanup blocked",
    "failed": "cleanup failed",
    "no_progress": "no progress",
    "stale": "receipt stale",
    "indeterminate": "receipt unreadable",
    "unavailable": "no run recorded",
    "unfinished": "cleanup unfinished",
}
_RUN_EXECUTION = {
    "clear": None,
    "failed": "items failed",
    "uncertain": "result uncertain",
    "blocked": "blocked by an error",
    "unknown": "details unknown",
}
_RETENTION = {
    "safety_retained": "kept for safety",
    "budget_deferred": "deferred, budget full",
    "safety_and_budget": "kept for safety and budget",
}


def _run_phrase(text):
    """Execution diagnosis first, retention appended. None if any part is unknown."""
    parts = text.split(":")
    if len(parts) not in (2, 4) or len(parts) == 4 and parts[2] != "retention":
        return None
    status, execution = parts[0], parts[1]
    if status not in _RUN_STATUS or execution not in _RUN_EXECUTION:
        return None
    base = _FAULT_PHRASES.get(status + ":" + execution)
    if base is None:
        detail = _RUN_EXECUTION[execution]
        base = _RUN_STATUS[status] + (", " + detail if detail else "")
    if len(parts) == 2:
        return base
    kept = _RETENTION.get(parts[3])
    return base + "; " + kept if kept else None


def _pattern_phrase(text):
    if text.startswith("admission_refused:"):
        return "admission refused (" + text.split(":", 1)[1].replace("_", " ") + ")"
    if text.startswith("native_last_exit:"):
        return "last native exit " + text.split(":", 1)[1]
    if text.startswith("native_reason:"):
        return "native job refused (" + text.split(":", 1)[1] + ")"
    if text == "native_spawn_failed":
        return "native job failed to spawn"
    if text.startswith("schedule_") and text.count(":") == 1:
        state, schedule = text[len("schedule_"):].split(":")
        return "native job " + state.replace("_", " ") + ", schedule " + schedule.replace("_", " ")
    if text.endswith(":wrapper_outcome") and text.count(":") == 1:
        outcome = text.split(":", 1)[0]
        if outcome in ("failed", "partial"):
            return "cleanup " + outcome
        # A wrapper fault on succeeded/no_work means the receipt was not
        # clean (exit code, ok flag or counts); never phrase it as success.
        return "cleanup reported " + outcome.replace("_", " ") + " but was not clean"
    if text.startswith("scheduler:"):
        return "scheduler " + text.split(":", 1)[1].replace("_", " ")
    return _run_phrase(text)


def _split_scope(fault):
    head, sep, rest = fault.partition(":")
    if not sep or head in ("scheduler", "storage_slo"):
        return None
    if head == "whole_host":
        return None, rest
    if "-" in head or ":" in rest or rest.startswith(_SCOPE_BODY_PREFIXES):
        return head, rest
    return None


def explain_fault(fault):
    """Short English for one fault code. Unknown codes stay readable, never cut mid-word."""
    if not isinstance(fault, str) or not fault:
        return "unknown fault"
    if fault in _FAULT_PHRASES:
        return _FAULT_PHRASES[fault]
    scoped = _split_scope(fault)
    if scoped:
        scope, text = scoped
        phrase = _FAULT_PHRASES.get(text) or _pattern_phrase(text)
        if phrase:
            return phrase if scope is None else scope + ": " + phrase
    # An unrecognized shape is shown verbatim: a phrase guessed from part of
    # a code could read as benign while the code itself is not.
    return _pattern_phrase(fault) or fault


def _render_host(record, name, tag=None):
    bits = [name or "?"]
    state = (record or {}).get("state") or ""
    if tag:
        bits.append(tag)
    if state == "UNREACHABLE":
        bits.append("unreachable")
    elif state == "PENDING":
        bits.append("pending")
    elif state not in ("", "FAILING", "GREEN"):
        bits.append(state.lower())
    lines = [" · ".join(bits)]
    faults = [f for f in ((record or {}).get("faults") or []) if isinstance(f, str)]
    for fault in faults[:_MAX_SHOWN_FAULTS]:
        lines.append("• " + explain_fault(fault))
    extra = len(faults) - _MAX_SHOWN_FAULTS
    if extra > 0:
        lines.append("• +%d more" % extra)
    return "\n".join(lines)


def _render_rollup(records, rollup_line, new_hosts):
    match = re.search(r"fleet=(GREEN|DEGRADED) (\d+)/(\d+) hosts green", rollup_line)
    if not match:
        return rollup_line
    severity, green, total = match.group(1), int(match.group(2)), int(match.group(3))
    if severity == "GREEN":
        noun = "host" if total == 1 else "hosts"
        return "Storage · all %d %s green" % (total, noun)
    failing = _failing_hosts(records)
    failing.sort(key=lambda rec: (rec.get("host") not in new_hosts, rec.get("host") or ""))
    blocks = [_render_host(rec, rec.get("host"), "just started" if rec.get("host") in new_hosts else None)
              for rec in failing]
    header = "Storage · %d/%d green" % (green, total)
    return header + ("\n\n" + "\n\n".join(blocks) if blocks else "")


def _as_notice(word, block):
    title, sep, body = block.partition("\n")
    head = ("Storage alert · " + title) if word == "alert" else ("Storage · " + word + " · " + title)
    return head + ("\n" + body if sep else "")


def _parse_delivery(lines):
    alerts, digests, recoveries, rollup = [], [], [], None
    for line in lines:
        if line.startswith("[hostctl] ROLLUP "):
            rollup = line
        elif line.startswith("[hostctl] RECOVERY "):
            parts = line.split()
            if len(parts) >= 3:
                recoveries.append(parts[2])
        elif line.startswith("[hostctl] ALERT ") or line.startswith("[hostctl] DIGEST "):
            parts = line.split()
            if len(parts) >= 3:
                (alerts if parts[1] == "ALERT" else digests).append(parts[2])
    return alerts, digests, recoveries, rollup


def render_delivery(records, lines):
    """One phone-readable message. A rollup absorbs the per-host lines it already lists."""
    alerts, digests, recoveries, rollup = _parse_delivery(lines)
    by_host = {rec.get("host"): rec for rec in records if isinstance(rec, dict) and rec.get("host")}
    parts = ["Storage · %s recovered" % host for host in recoveries]
    if rollup:
        parts.append(_render_rollup(records, rollup, set(alerts)))
        covered = {rec.get("host") for rec in _failing_hosts(records)}
        alerts = [host for host in alerts if host not in covered]
        digests = []
    for word, hosts in (("alert", alerts), ("still down", digests)):
        if not hosts:
            continue
        blocks = [_render_host(by_host.get(host), host) for host in hosts]
        if len(blocks) == 1:
            parts.append(_as_notice(word, blocks[0]))
        else:
            label = "Storage alert" if word == "alert" else "Storage · still down"
            parts.append(label + "\n\n" + "\n\n".join(blocks))
    return "\n\n".join(part for part in parts if part)


def _delivery_text(records, lines):
    """Readable text, or the raw lines if rendering fails.

    State is already saved as alerting by now, so a renderer bug or an
    unencodable character must not swallow the page.
    """
    raw = "\n".join(lines)
    try:
        text = render_delivery(records, lines) or raw
        encoding = getattr(sys.stdout, "encoding", None) or "utf-8"
        text.encode(encoding)
        return text
    except Exception:  # noqa: BLE001 -- the raw lines are always deliverable
        return raw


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
    state = {"hosts": {}}
    if args.state is not None:
        try:
            state = json.loads(args.state.read_text())
            if not isinstance(state.get("hosts"), dict):
                raise ValueError("invalid monitor state")
        except FileNotFoundError:
            state = {"hosts": {}}
    if args.observe_only:
        # policy only decorates records from a read-only snapshot here. It is
        # intentionally not allowed to mutate or persist that snapshot.
        policy(records, state, now)
    else:
        lines = policy(records, state, now)
        rollup_line = maybe_rollup(records, state, now)
        if rollup_line:
            lines.append(rollup_line)
        save_state(args.state, state)
    if args.json:
        print(json.dumps({"records": records, "alerts": lines}, indent=2))
    elif lines:
        print(_delivery_text(records, lines))


if __name__ == "__main__":
    main()
