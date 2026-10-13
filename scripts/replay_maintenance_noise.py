#!/usr/bin/env python3
"""Counterfactual replay of emitted alerts; silent runs remain unobserved."""
import argparse
from collections import Counter
from datetime import datetime, timezone, timedelta
import json
from pathlib import Path

import maintenance_monitor as monitor


def replay(fixture):
    before, after = Counter(), Counter()
    preserved, suppressed = [], []
    for run in fixture['runs']:
        # Filenames use the recorded local timezone (+07:00).
        now = datetime.strptime(run['file'][:-3], '%Y-%m-%d_%H-%M-%S').replace(
            tzinfo=timezone(timedelta(hours=7))).timestamp()
        for line in run['lines']:
            kind = line.split()[1]
            before[kind] += 1
            if kind != 'ALERT':
                continue
            _, _, host, signature = line.split(' ', 3)
            state_name, fault_text = signature.split(':', 1)
            unavailable = state_name == 'UNREACHABLE'
            rec = {'host': host, 'state': state_name, 'faults': fault_text.split(','),
                   'availability': 'unknown' if unavailable else 'available',
                   'maintenance_state': 'UNKNOWN' if unavailable else state_name}
            # Hold the recorded policy's confirmation fixed. Silent files
            # cannot prove consecutive dark observations; this is not a
            # reconstruction of the actual historical confirmation streak.
            state = {'hosts': {host: {'bad_streak': 3 if unavailable else 1,
                                      'dark_streak': 3 if unavailable else 0}}}
            lines = monitor.policy([rec], state, now)
            if any(candidate.startswith('[hostctl] ALERT ') for candidate in lines):
                after['ALERT'] += 1
                preserved.append({'file': run['file'], 'host': host, 'faults': rec['faults']})
            else:
                suppressed.append({'file': run['file'], 'host': host, 'faults': rec['faults']})
    return {'scope': 'confirmed_emitted_alert_counterfactual',
            'limitation': fixture['limitation'], 'runs': len(fixture['runs']),
            'recorded_counts': dict(before), 'candidate_alerts': after['ALERT'],
            'preserved': preserved, 'suppressed': suppressed}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('fixture', type=Path)
    args = parser.parse_args()
    print(json.dumps(replay(json.loads(args.fixture.read_text())), indent=2, sort_keys=True))


if __name__ == '__main__':
    main()
