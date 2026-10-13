"""Bounded readers of explicitly prescribed incumbent receipts and native jobs.

No execution, supervisor mutation, discovery, or policy inference. These older
receipts do not attest the current prescription or backlog completeness.
"""
import json
import os
from pathlib import Path
import plistlib
import re
import stat
import subprocess
import selectors
import time
from datetime import datetime


# Each native command has its own five-second bound. The overall budget stops
# starting another command; one command already in flight may consume that
# command bound before the remaining scopes are marked explicitly unknown.
NATIVE_OBSERVER_BUDGET_SECONDS = 25


def _iso_text(value):
    # Python 3.9 fromisoformat accepts only 3 or 6 fractional digits.
    text = value.replace('Z', '+00:00')
    match = re.fullmatch(r'(.*)\.(\d+)([+-].*)', text)
    if match:
        text = match.group(1) + '.' + match.group(2)[:6].ljust(6, '0') + match.group(3)
    return text


def timestamp(value):
    try:
        dt = datetime.fromisoformat(_iso_text(value))
        return dt.timestamp() if dt.tzinfo else None
    except (ValueError, AttributeError):
        return None


def read_document(path, limit=8192):
    path = Path(path).expanduser()
    fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | getattr(os, 'O_NOFOLLOW', 0))
    with os.fdopen(fd, 'rb') as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > limit:
            raise ValueError('receipt_not_bounded_regular_file')
        data = stream.read(limit + 1)
    if len(data) > limit:
        raise ValueError('receipt_output_limit')
    return json.loads(data)


def native_command(argv):
    process = subprocess.Popen(argv, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    selector = selectors.DefaultSelector()
    selector.register(process.stdout, selectors.EVENT_READ)
    data = bytearray()
    limit = 256 * 1024
    try:
        deadline = time.monotonic() + 5
        while selector.get_map():
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise subprocess.TimeoutExpired(argv, 5)
            events = selector.select(remaining)
            if not events:
                raise subprocess.TimeoutExpired(argv, 5)
            for key, _ in events:
                chunk = os.read(key.fileobj.fileno(), min(65536, limit + 1 - len(data)))
                if not chunk:
                    selector.unregister(key.fileobj)
                    continue
                data.extend(chunk)
                if len(data) > limit:
                    raise ValueError('native_output_limit')
        return process.wait(timeout=max(0, deadline - time.monotonic())), data.decode('utf-8', errors='strict')
    except BaseException:
        process.kill()
        process.wait()
        raise
    finally:
        selector.close()
        if process.stdout is not None:
            process.stdout.close()


def native_job(spec, run=native_command):
    result = {'authority': spec['manager'], 'unit': spec['unit'],
              'state': 'unknown', 'activity': 'unknown', 'last_exit_code': None,
              'schedule': 'unknown', 'liveness': 'native_snapshot_only'}
    try:
        if spec['manager'] == 'launchd':
            target = spec['domain'] + '/' + str(os.getuid()) + '/' + spec['unit']
            code, output = run(['/bin/launchctl', 'print', target])
            if code == 113:
                result['state'] = 'not_loaded'
                return result
            if code != 0:
                return result
            result['state'] = 'loaded'
            for key, value in re.findall(r'^\t(state|job state|last exit code|last exit reason|runs) = ([^\n]+)$', output, re.M):
                value = value.strip()
                if key == 'state':
                    result['activity'] = value
                    if value.lower().replace(' ', '_') == 'spawn_failed':
                        result['state'] = 'spawn_failed'
                elif key == 'job state':
                    if value.lower().replace(' ', '_') == 'spawn_failed':
                        result['state'] = 'spawn_failed'
                elif key == 'last exit reason':
                    if re.fullmatch(r'OS_REASON_[A-Z0-9_]{1,64}', value):
                        result['last_exit_reason'] = value
                        result['native_reason'] = value
                elif re.fullmatch(r'[0-9]+', value):
                    result['last_exit_code' if key == 'last exit code' else 'runs'] = int(value)
            # Loaded state alone does not establish a configured periodic schedule.
            with open(Path(spec['plist_path']).expanduser(), 'rb') as stream:
                raw = stream.read(65537)
            if len(raw) > 65536:
                raise ValueError('plist_output_limit')
            plist = plistlib.loads(raw)
            if plist.get('Label') != spec['unit']:
                raise ValueError('plist_identity_mismatch')
            result['schedule'] = 'configured' if (plist.get('StartCalendarInterval') or plist.get('StartInterval')) else 'not_periodic'
            result['schedule_assurance'] = 'on_disk_configuration_not_loaded_schedule_attestation'
        else:
            args = ['systemctl'] + (['--user'] if spec['domain'] == 'user' else [])
            code, output = run(args + ['show', spec['unit'], '--property=LoadState,ActiveState,ExecMainStatus,Result'])
            if code != 0:
                return result
            values = dict(line.split('=', 1) for line in output.splitlines() if '=' in line)
            result['state'] = 'loaded' if values.get('LoadState') == 'loaded' else 'not_loaded' if values.get('LoadState') == 'not-found' else 'unknown'
            result['activity'] = values.get('ActiveState', 'unknown')
            if re.fullmatch(r'[0-9]+', values.get('ExecMainStatus', '')):
                result['last_exit_code'] = int(values['ExecMainStatus'])
            code, output = run(args + ['show', spec['timer'], '--property=LoadState,ActiveState,LastTriggerUSec,NextElapseUSecRealtime'])
            if code == 0:
                timer = dict(line.split('=', 1) for line in output.splitlines() if '=' in line)
                result['schedule'] = 'configured' if timer.get('LoadState') == 'loaded' and timer.get('ActiveState') == 'active' else 'not_active'
                result['last_trigger'] = timer.get('LastTriggerUSec') or None
                result['next_trigger'] = timer.get('NextElapseUSecRealtime') or None
    except subprocess.TimeoutExpired:
        result['observation_error'] = 'native_observation_resource_budget_exhausted'
    except ValueError as error:
        result['observation_error'] = ('native_observation_resource_budget_exhausted'
                                       if str(error) == 'native_output_limit' else 'native_job_unavailable')
    except (OSError, TypeError, plistlib.InvalidFileException):
        result['observation_error'] = 'native_job_unavailable'
    return result


def validate_host(host):
    if not isinstance(host, dict):
        raise ValueError('host source must be an object')
    if host.get('receipt_source', 'activity') not in ('activity', 'wrapper_v1'):
        raise ValueError('unknown receipt source')
    if host.get('receipt_source') != 'wrapper_v1':
        return
    if host.get('mode') != 'local':
        raise ValueError('wrapper receipts require a local reader')
    scopes = host.get('scopes')
    receipt_paths = host.get('receipt_paths')
    native_jobs = host.get('native_jobs')
    if (not isinstance(scopes, list) or not scopes or
            any(not isinstance(scope, str) or not scope for scope in scopes) or
            len(set(scopes)) != len(scopes) or
            not isinstance(receipt_paths, dict) or not isinstance(native_jobs, dict) or
            set(receipt_paths) != set(scopes) or set(native_jobs) != set(scopes)):
        raise ValueError('every wrapper scope requires exact receipt and job identities')
    for path in receipt_paths.values():
        if not isinstance(path, str) or not Path(path).expanduser().is_absolute():
            raise ValueError('receipt path must be absolute or home relative')
    for job in native_jobs.values():
        if not isinstance(job, dict):
            raise ValueError('native job identity must be an object')
        if job.get('manager') not in ('launchd', 'systemd') or not isinstance(job.get('unit'), str) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.@-]*', job['unit']):
            raise ValueError('invalid native job identity')
        if job['manager'] == 'launchd':
            if job.get('domain') not in ('gui', 'user') or not isinstance(job.get('plist_path'), str) or not Path(job['plist_path']).expanduser().is_absolute():
                raise ValueError('invalid launchd location')
        elif job.get('domain') not in ('user', 'system') or not isinstance(job.get('timer'), str) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.@-]*\.timer', job['timer']):
            raise ValueError('invalid systemd timer')


def observe_local(host, now, *, monotonic=None):
    faults, pending, rows = [], [], []
    monotonic = monotonic or time.monotonic
    deadline = monotonic() + NATIVE_OBSERVER_BUDGET_SECONDS
    for scope in host['scopes']:
        if monotonic() >= deadline:
            spec = host['native_jobs'][scope]
            job = {'authority': spec.get('manager', 'unknown') if isinstance(spec, dict) else 'unknown',
                   'unit': spec.get('unit', 'unknown') if isinstance(spec, dict) else 'unknown',
                   'state': 'unknown', 'activity': 'unknown', 'last_exit_code': None,
                   'schedule': 'unknown', 'liveness': 'native_snapshot_only',
                   'observation_error': 'native_observer_budget_exhausted'}
        else:
            job = native_job(host['native_jobs'][scope])
        if not isinstance(job, dict):
            job = {'state': 'unknown', 'activity': 'unknown', 'last_exit_code': None,
                   'schedule': 'unknown', 'observation_error': 'native_job_malformed'}
        row = {'scope': scope, 'native_job': job, 'receipt_verified': False,
               'prescription_match': 'not_attested', 'backlog': 'not_attested'}
        rows.append(row)
        state = job.get('state', 'unknown')
        schedule = job.get('schedule', 'unknown')
        if state != 'loaded' or schedule not in ('configured',):
            faults.append(scope + ':schedule_' + str(state) + ':' + str(schedule))
        normalized_state = str(state).strip().lower().replace(' ', '_')
        normalized_activity = str(job.get('activity', '')).strip().lower().replace(' ', '_')
        if normalized_state == 'spawn_failed' or normalized_activity == 'spawn_failed':
            faults.append(scope + ':native_spawn_failed')
        if job.get('native_reason') == 'OS_REASON_CODESIGNING':
            faults.append(scope + ':native_reason:OS_REASON_CODESIGNING')
        pending_exit = None
        if job.get('last_exit_code') not in (None, 0) and job.get('activity') not in ('running', 'active', 'activating'):
            pending_exit = job['last_exit_code']
        try:
            receipt = read_document(host['receipt_paths'][scope])
            if receipt.get('schema_version') != 1 or receipt.get('class') != scope:
                raise ValueError('receipt_identity_invalid')
            for key in ('applied', 'failed', 'skipped_gate', 'uncertain'):
                if type(receipt.get(key)) is not int or not 0 <= receipt[key] <= 1000000:
                    raise ValueError('invalid_counts')
            if type(receipt.get('ok')) is not bool:
                raise ValueError('invalid_ok')
            outcome = receipt.get('outcome')
            if outcome not in ('running', 'succeeded', 'no_work', 'partial', 'failed'):
                raise ValueError('invalid_outcome')
            started = timestamp(receipt.get('attempt_at'))
            if started is None or started > now:
                raise ValueError('invalid_start')
            row.update(receipt_verified=True, outcome=outcome, started_at=receipt['attempt_at'])
            if outcome == 'running':
                if pending_exit is not None:
                    faults.append(scope + ':native_last_exit:' + str(pending_exit))
                if now-started > host['max_run_seconds']:
                    faults.append(scope + ':unfinished_overdue')
                else:
                    pending.append(scope + ':unfinished_liveness_unverified')
                continue
            completed = timestamp(receipt.get('completed_at'))
            if completed is None or completed < started or completed > now:
                raise ValueError('invalid_completion')
            native_exit_code = receipt.get('native_exit_code')
            if native_exit_code is not None and (type(native_exit_code) is not int or not 0 <= native_exit_code <= 255):
                raise ValueError('invalid_native_exit_code')
            row.update(completed_at=receipt['completed_at'], age_seconds=now-completed,
                       native_exit_code=native_exit_code)
            # Exit 3 is the contract code for apply_partial. A partial that
            # applied or skipped with failed=0 and uncertain=0 is not a crash;
            # the wrapper receipt has no gate-reason histogram, so this is the
            # evidence it can attest. failed/uncertain still page.
            typed_deferral = (outcome == 'partial' and receipt['ok'] is False
                              and receipt['failed'] == 0 and receipt['uncertain'] == 0
                              and receipt['skipped_gate'] > 0
                              and ((receipt.get('reason') == 'safe_skips' and native_exit_code == 0)
                                   or (receipt.get('reason') == 'budget_deferred' and native_exit_code in (2, 3))))
            clean_partial = (outcome == 'partial' and receipt['failed'] == 0
                             and receipt['uncertain'] == 0
                             and (receipt.get('native_exit_code') in (None, 3) or typed_deferral)
                             and receipt.get('reason') != 'native_apply_failed')
            if pending_exit is not None and not (pending_exit == 3 and clean_partial):
                faults.append(scope + ':native_last_exit:' + str(pending_exit))
            if now-completed > host['stale_after_seconds']:
                # A stale receipt whose last run was green is schedule drift,
                # not an incident: the class is finishing, just less often
                # than the monitor demands. Tag it so the monitor can treat
                # it as digest-only evidence; an untagged stale_receipt (the
                # last run failed or was partial) stays page-worthy.
                green_receipt = (outcome in ('succeeded', 'no_work') and receipt['ok'] is True
                                 and native_exit_code == 0 and receipt['failed'] == 0
                                 and receipt['uncertain'] == 0)
                suffix = ':green_receipt' if green_receipt else ''
                faults.append(scope + ':stale_receipt' + suffix)
            elif typed_deferral:
                faults.append(scope + ':partial:' + ('clear' if receipt['applied'] else 'blocked'))
            elif clean_partial:
                pass
            elif not (outcome in ('succeeded', 'no_work') and receipt['ok'] is True
                      and type(receipt.get('native_exit_code')) is int and receipt['native_exit_code'] == 0
                      and receipt['failed'] == 0 and receipt['uncertain'] == 0):
                faults.append(scope + ':' + outcome + ':wrapper_outcome')
        except (OSError, ValueError, TypeError, AttributeError):
            row['receipt_verified'] = False
            if pending_exit is not None:
                faults.append(scope + ':native_last_exit:' + str(pending_exit))
            faults.append(scope + ':receipt_unavailable_or_invalid')
    return {'host': host['name'], 'state': 'FAILING' if faults else 'PENDING' if pending else 'GREEN',
            'faults': sorted(set(faults)), 'pending': pending, 'rows': rows,
            'receipt_source': 'wrapper_v1',
            'assurance': 'incumbent_receipt_outcome_and_native_schedule_only; bounded_native_observation; prescription_and_backlog_not_attested'}
