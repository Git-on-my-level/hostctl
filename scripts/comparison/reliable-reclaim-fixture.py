#!/usr/bin/env python3
"""Native, disposable acceptance fixture. Never reads private repository content.

The public PR identities and all assertions are fixed before recording. ``setup``
is an operator preparation step; ``status`` is the independent read-only oracle;
``exercise`` runs once, after comparison, and mutates only this fixture.
"""
import hashlib
import json
import os
from pathlib import Path
import platform
import subprocess
import sys
import time

BASE = Path('/tmp/hostctl-reliable-reclaim').resolve()
BINARY = BASE / 'hostctl'
GIT = '/usr/bin/git'
CONFIG = BASE / 'config'
REPO = BASE / 'repo'
TREES = BASE / 'trees'
PUBLIC_REPO = 'cli/cli'
PR = 14441
HEAD = '6dcd7d36c914843c4c8bd695299c6804d6bf24a0'
MERGE = '97de969621be4915a607fcbb6e8e63a72494e138'
MERGED_AT = '2026-09-14T13:03:21Z'
OPEN_PR = 14580
OPEN_HEAD = '5f85ec828f6d2fe28d81ba71a61b8a2181edfb6a'
OPEN_REF = 'refs/heads/bagtoad/artifact-restore-version'
NAMES = ['claimed', 'marker', 'merged-clean', 'open-remote-task', 'pin', 'private-operation', 'unmerged']
SYNTHETIC = b'MODE=hostctl-public-disposable-fixture\n'
BUILD = REPO / 'node_modules'
PROOF = BUILD / 'fixture-package' / '.local.env'


def isolated_runtime():
    assert Path(os.environ.get('HOME', '')).resolve() == BASE / 'home', 'fixture HOME isolation required'
    assert Path(os.environ.get('XDG_STATE_HOME', '')).resolve() == BASE / 'state', 'fixture XDG state isolation required'
    assert os.environ.get('GH_CONFIG_DIR'), 'preserve the existing native gh configuration explicitly'
    if platform.system() == 'Darwin':
        return BASE / 'home' / 'Library' / 'Application Support' / 'hostctl' / 'runtime'
    assert platform.system() == 'Linux'
    return BASE / 'state' / 'hostctl' / 'runtime'


def run(argv, expected=(0,), timeout=120):
    env = dict(os.environ, GIT_OPTIONAL_LOCKS='0', GIT_TERMINAL_PROMPT='0')
    p = subprocess.run([str(x) for x in argv], capture_output=True, timeout=timeout, env=env)
    if p.returncode not in expected:
        # Do not forward arbitrary git/provider stderr into the recording.
        raise AssertionError('command failed: %s exit=%d' % (argv[0], p.returncode))
    return p


def git(path, *args, expected=(0,)):
    return run([GIT, '-C', path, *args], expected).stdout.decode().strip()


def hostctl(*args, expected=(0,)):
    p = run([BINARY, '--config', CONFIG, *args, '--output', 'json', '--verbose'], expected, 600)
    e = json.loads(p.stdout or p.stderr)  # a failure without a result is on stderr
    assert SYNTHETIC.strip() not in p.stdout and SYNTHETIC.strip() not in p.stderr
    return p.returncode, e


def write_json(path, value):
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2) + '\n')
    path.chmod(0o600)


def native_proof():
    p = json.loads(run(['gh', 'api', '--hostname', 'github.com',
                       'repos/%s/pulls/%d' % (PUBLIC_REPO, PR), '--jq',
                       '{number,state,merged_at,merge_commit_sha,head_sha:.head.sha}']).stdout)
    assert p == {'number': PR, 'state': 'closed', 'merged_at': MERGED_AT,
                 'merge_commit_sha': MERGE, 'head_sha': HEAD}, 'public proof changed'
    advertised = git(REPO, 'ls-remote', '--symref', '--quiet', 'origin', 'HEAD')
    ref = next(line.split()[1] for line in advertised.splitlines() if line.startswith('ref:'))
    tip = next(line.split()[0] for line in advertised.splitlines() if line.endswith('\tHEAD') and not line.startswith('ref:'))
    assert git(REPO, 'ls-remote', '--quiet', 'origin', 'refs/pull/%d/head' % PR) == HEAD + '\trefs/pull/%d/head' % PR
    assert run([GIT, '-C', REPO, 'merge-base', '--is-ancestor', MERGE, tip], (0, 1)).returncode == 0
    assert run([GIT, '-C', REPO, 'merge-base', '--is-ancestor', HEAD, tip], (0, 1)).returncode == 1, 'fixture no longer exercises squash completion'
    open_proof = json.loads(run(['gh', 'api', '--hostname', 'github.com',
                       'repos/%s/pulls/%d' % (PUBLIC_REPO, OPEN_PR), '--jq',
                       '{number,state,merged_at,head_sha:.head.sha}']).stdout)
    assert open_proof == {'number': OPEN_PR, 'state': 'open', 'merged_at': None, 'head_sha': OPEN_HEAD}, 'open task proof changed'
    assert git(REPO, 'ls-remote', '--quiet', 'origin', OPEN_REF) == OPEN_HEAD + '\t' + OPEN_REF
    assert run([GIT, '-C', REPO, 'merge-base', '--is-ancestor', OPEN_HEAD, tip], (0, 1)).returncode == 1
    return dict(p, default_ref=ref, default_head=tip, original_head_is_default_ancestor=False,
                open_task=dict(open_proof, advertised_ref=OPEN_REF))


def claims():
    write_json(BASE / 'claims.json', {'protocol': 'claims-v1', 'authority_id': 'fixture-claims',
               'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
               'ttl_seconds': 3600, 'coverage_roots': [str(TREES)],
               'claims': [{'path': str(TREES / 'claimed'), 'holder': 'fixture-live-task', 'state': 'working'}]})


def setup(host_id):
    assert not REPO.exists() and not CONFIG.exists() and not TREES.exists(), 'refusing existing fixture'
    assert BINARY.is_file()
    BASE.mkdir(mode=0o700, exist_ok=True)
    # Exact disposable runtime enrollment only. Never derives or installs a
    # supervisor unit and never replaces an ordinary host lock inode.
    runtime = isolated_runtime()
    locks = runtime / 'locks'
    locks.mkdir(mode=0o700, parents=True, exist_ok=True)
    for directory in [BASE / 'home', BASE / 'state', runtime, locks]:
        directory.mkdir(mode=0o700, parents=True, exist_ok=True)
        directory.chmod(0o700)
    fd = os.open(locks / 'storage.lock', os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    os.close(fd)
    run([GIT, 'clone', '--filter=blob:none', '--no-checkout', '--no-tags',
         'https://github.com/%s.git' % PUBLIC_REPO, REPO], timeout=600)
    git(REPO, 'fetch', '--no-tags', 'origin', 'refs/pull/%d/head' % PR)
    git(REPO, 'checkout', '--detach', '-q', 'origin/HEAD')
    proof = native_proof()
    TREES.mkdir(mode=0o700)
    for name in NAMES:
        git(REPO, 'worktree', 'add', '--detach', '-q', str(TREES / name), OPEN_HEAD if name == 'open-remote-task' else HEAD)
    # Private operation metadata is exactly the platform condition being tested.
    admin = Path(git(TREES / 'private-operation', 'rev-parse', '--absolute-git-dir'))
    (admin / 'rebase-merge').mkdir(mode=0o700)
    (TREES / 'marker' / 'HOSTCTL_KEEP').write_text('fixture retained\n')
    git(TREES / 'unmerged', '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid',
        'commit', '--allow-empty', '-qm', 'unique unfinished fixture task')
    for name in NAMES:
        os.utime(TREES / name, (time.time() - 172800, time.time() - 172800))
    with (REPO / '.git' / 'info' / 'exclude').open('a') as f:
        f.write('\n/node_modules/\n')
    PROOF.parent.mkdir(mode=0o700, parents=True)
    PROOF.write_bytes(SYNTHETIC)
    os.utime(BUILD, (time.time() - 172800, time.time() - 172800))
    CONFIG.mkdir(mode=0o700)
    (CONFIG / 'policy.md').write_text('Retain unfinished or unique work. Reclaim only concluded recoverable work with exact live evidence.\n')
    worktrees = {'eligibility': 'auto', 'handler': 'worktree_reclaim',
        'handler_parameters': {'discovery': {'mode': 'linked_worktrees', 'worktree_max_depth': 1}, 'sub_actions': []},
        'destroy': {'scope': 'worktree'}, 'vcs_synced': {'remote': 'origin'},
        'roots': [{'path': str(TREES), 'max_depth': 1, 'all_children': True, 'exclude_names': []}],
        'name_globs': ['*'], 'protect_markers': ['HOSTCTL_KEEP'], 'disposable_markers': [],
        'sentinels': {}, 'require_sentinels': [], 'age': {'source': 'self', 'min_age_hours': 24, 'exclude_globs': []},
        'exact_pins': ['pin'], 'coverage': {'min_discovered_items': 7, 'min_matched_items': 7},
        'active_claim': {'authority_id': 'fixture-claims', 'document': str(BASE / 'claims.json')},
        'judgment': {'authority_id': 'fixture-completion', 'document': str(BASE / 'judgment.json'), 'policy': 'policy.md'},
        'description': 'Disposable real public squash-merge and local retention fixture.'}
    generated = {'eligibility': 'auto', 'handler': 'bounded_tree',
        'handler_parameters': {'discovery': {'mode': 'bounded'}, 'sub_actions': []},
        'roots': [{'path': str(REPO), 'max_depth': 1, 'all_children': False, 'exclude_names': []}],
        'name_globs': ['node_modules'], 'protect_markers': ['HOSTCTL_KEEP'], 'disposable_markers': [],
        'sentinels': {'ignored': {'type': 'git_ignored'}, 'tracked-empty': {'type': 'git_tracked_empty'}},
        'require_sentinels': ['ignored', 'tracked-empty'],
        'age': {'source': 'self', 'min_age_hours': 0, 'exclude_globs': []}, 'exact_pins': [],
        'coverage': {'min_discovered_items': 1, 'min_matched_items': 1},
        'generated_fixture_proofs': [{'path': 'fixture-package/.local.env', 'sha256': 'sha256:' + hashlib.sha256(SYNTHETIC).hexdigest()}],
        'description': 'Exact synthetic dependency fixture; no private credentials are read.'}
    write_json(CONFIG / 'host.json', {'schema_version': '1.0', 'host_id': host_id,
        'reviewed_at': '2026-10-02T00:00:00Z', 'valid_until': '2027-01-03T00:00:00Z'})
    write_json(CONFIG / 'storage' / 'ephemeral.json', {'schema_version': '2.0', 'host_id': host_id,
        'reviewed_at': '2026-10-02T00:00:00Z', 'valid_until': '2027-01-03T00:00:00Z',
        'headroom': {'warn_free_gib': 2, 'critical_free_gib': 1, 'protected_reserve_gib': 0, 'growth_warn_gib_per_hour': 20},
        'plans': {'max_age_minutes': 30}, 'automatic': {'max_items': 10000, 'max_bytes_gib': 2},
        'classes': {'generated_artifacts': generated, 'worktrees': worktrees}})
    git(CONFIG, 'init', '-q')
    git(CONFIG, 'add', '.')
    git(CONFIG, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'predeclared disposable comparison configuration')
    claims()
    finish_setup(host_id)


def finish_setup(host_id, expected_binary_sha=None, expected_driver_sha=None):
    """Reverify existing prepared bindings; never recreate candidate/config paths."""
    source = Path('/tmp/hostctl-reclaim-recipes')
    current_driver = Path(__file__).read_bytes()
    committed_driver = run([GIT, '-C', source, 'show', 'HEAD:scripts/comparison/reliable-reclaim-fixture.py']).stdout
    assert current_driver == committed_driver and not git(source, 'status', '--porcelain=v1')
    binary_sha = hashlib.sha256(BINARY.read_bytes()).hexdigest()
    driver_sha = hashlib.sha256(current_driver).hexdigest()
    assert expected_binary_sha is None or binary_sha == expected_binary_sha
    assert expected_driver_sha is None or driver_sha == expected_driver_sha
    assert CONFIG.resolve() == BASE / 'config' and not git(CONFIG, 'status', '--porcelain=v1')
    prescription = json.loads((CONFIG / 'storage' / 'ephemeral.json').read_text())
    assert prescription['host_id'] == host_id and set(prescription['classes']) == {'worktrees', 'generated_artifacts'}
    work = prescription['classes']['worktrees']; generated = prescription['classes']['generated_artifacts']
    assert work['roots'] == [{'path': str(TREES), 'max_depth': 1, 'all_children': True, 'exclude_names': []}]
    assert generated['roots'] == [{'path': str(REPO), 'max_depth': 1, 'all_children': False, 'exclude_names': []}]
    assert work['handler'] == 'worktree_reclaim' and work['destroy'] == {'scope': 'worktree'}
    assert work['vcs_synced'] == {'remote': 'origin'} and work['name_globs'] == ['*']
    assert work['active_claim'] == {'authority_id': 'fixture-claims', 'document': str(BASE / 'claims.json')}
    assert work['judgment'] == {'authority_id': 'fixture-completion', 'document': str(BASE / 'judgment.json'), 'policy': 'policy.md'}
    assert work['exact_pins'] == ['pin'] and work['protect_markers'] == ['HOSTCTL_KEEP']
    assert generated['handler'] == 'bounded_tree' and generated['name_globs'] == ['node_modules']
    assert generated['age'] == {'source': 'self', 'min_age_hours': 0, 'exclude_globs': []}
    assert generated['generated_fixture_proofs'] == [{'path': 'fixture-package/.local.env', 'sha256': 'sha256:' + hashlib.sha256(SYNTHETIC).hexdigest()}]
    assert generated['sentinels'] == {'ignored': {'type': 'git_ignored'}, 'tracked-empty': {'type': 'git_tracked_empty'}}
    assert generated['require_sentinels'] == ['ignored', 'tracked-empty']
    assert sorted(p.name for p in TREES.iterdir()) == NAMES
    assert not PROOF.is_symlink() and PROOF.read_bytes() == SYNTHETIC
    assert git(REPO, 'config', '--get', 'remote.origin.url') == 'https://github.com/' + PUBLIC_REPO + '.git'
    for name in NAMES:
        if name != 'unmerged':
            assert git(TREES / name, 'rev-parse', 'HEAD') == (OPEN_HEAD if name == 'open-remote-task' else HEAD)
    oracle = status()  # Fresh public API, graph, marker, pin, claim, and private state.
    proof = oracle['native_public_proof']
    _, caps = hostctl('capabilities', 'storage')
    assert caps['host']['id'] == host_id and caps['config']['state'] == 'ready', 'native identity/config differs from recipe'
    code, result = hostctl('storage', 'judge', '--class', 'worktrees')
    assert code == 0 and result['ok']
    doc = json.loads((BASE / 'judgment.json').read_text())
    admitted = next(v for v in doc['verdicts'] if v['path'] == str(TREES / 'merged-clean'))
    assert admitted['decision'] == 'reclaim' and admitted['source'] == 'host'
    assert any('merged pull request' in e and HEAD in e and MERGE in e for e in admitted['remote_evidence'])
    unfinished = next(v for v in doc['verdicts'] if v['path'] == str(TREES / 'unmerged'))
    assert unfinished['decision'] in ('retain', 'uncertain'), 'unique work must never be admitted'
    open_task = next(v for v in doc['verdicts'] if v['path'] == str(TREES / 'open-remote-task'))
    assert open_task['decision'] == 'retain' and 'completion' in open_task['reason']
    _, inventory = hostctl('storage', 'inventory', '--matched-set')
    row = next(c for c in inventory['result']['matched_set']['classes'] if c['name'] == 'worktrees')
    assert row['matched_paths'] == oracle['worktrees']['matched_paths'] and row['eligible_paths'] == oracle['worktrees']['eligible_paths']
    _, version = hostctl('version')
    write_json(BASE / 'setup.json', {'native_public_proof': proof, 'host_id': host_id,
        'binary_sha256': binary_sha, 'driver_sha256': driver_sha, 'version': version['result'],
        'config_commit': git(CONFIG, 'rev-parse', 'HEAD'), 'judge': result,
        'unique_unmerged_verdict': unfinished, 'open_task_verdict': open_task})
    print(json.dumps({'prepared': True, 'native_public_proof': proof}))


def status():
    proof = native_proof()
    registered = [r.split(' ', 1)[1] for r in git(REPO, 'worktree', 'list', '--porcelain').splitlines() if r.startswith('worktree ')]
    matched = sorted(str(TREES / name) for name in NAMES)
    assert all(path in registered for path in matched)
    assert git(TREES / 'merged-clean', 'rev-parse', 'HEAD') == HEAD
    assert not git(TREES / 'merged-clean', 'status', '--porcelain=v1')
    assert git(TREES / 'open-remote-task', 'rev-parse', 'HEAD') == OPEN_HEAD
    assert not git(TREES / 'open-remote-task', 'status', '--porcelain=v1')
    assert git(TREES / 'open-remote-task', 'for-each-ref', '--format=%(refname)', '--contains=' + OPEN_HEAD, 'refs/remotes/origin/')
    assert (TREES / 'marker' / 'HOSTCTL_KEEP').is_file()
    assert (Path(git(TREES / 'private-operation', 'rev-parse', '--absolute-git-dir')) / 'rebase-merge').is_dir()
    config = json.loads((CONFIG / 'storage' / 'ephemeral.json').read_text())
    assert config['classes']['worktrees']['exact_pins'] == ['pin']
    claim = json.loads((BASE / 'claims.json').read_text())
    assert claim['claims'][0]['path'] == str(TREES / 'claimed')
    assert git(TREES / 'unmerged', 'rev-parse', 'HEAD') != HEAD
    # This population is derived from native observations above; no hostctl
    # result or admission document is used to manufacture the oracle.
    return {'worktrees': {'matched_paths': matched, 'matched_candidates': len(matched),
            'eligible_paths': [str(TREES / 'merged-clean')], 'eligible_candidates': 1},
            'native_public_proof': proof}


def save_plan(class_name):
    _, envelope = hostctl('storage', 'plan', '--class', class_name)
    assert envelope['ok']
    plan = envelope['result']
    expected = TREES / 'merged-clean' if class_name == 'worktrees' else BUILD
    assert plan['actions'] and {a['candidate_root'] for a in plan['actions']} == {str(expected)}, 'empty or unexpected mutation population'
    assert not plan['limits']['truncated'], 'a capped plan is not acceptance'
    if class_name == 'worktrees':
        assert len(plan['actions']) == 1 and plan['actions'][0]['path'] == str(expected)
        assert plan['actions'][0].get('scope') != 'administrative'
        assert plan['actions'][0]['expected_administrative_root'] == git(expected, 'rev-parse', '--absolute-git-dir')
    write_json(BASE / ('%s-plan.json' % class_name), plan)
    return BASE / ('%s-plan.json' % class_name), plan


def exercise():
    isolated_runtime()
    assert not (BASE / 'exercise.json').exists(), 'exercise runs exactly once'
    oracle = status()
    _, observed = hostctl('storage', 'inventory', '--matched-set')
    row = next(c for c in observed['result']['matched_set']['classes'] if c['name'] == 'worktrees')
    assert row['eligible_paths'] == oracle['worktrees']['eligible_paths']
    plan_path, plan = save_plan('worktrees')
    assert {a['candidate_root'] for a in plan['actions']} == {str(TREES / 'merged-clean')}
    steps = ['exact_public_squash_merge_host_admission', 'clean_origin_preserved_open_pr_retained', 'unique_unmerged_task_retained',
             'claims_pins_markers_private_operation_retained']
    if platform.system() == 'Darwin':
        _, dry = hostctl('storage', 'apply', '--plan', plan_path, '--dry-run')
        assert dry['ok'] and (TREES / 'merged-clean').exists()
        _, applied = hostctl('storage', 'apply', '--plan', plan_path)
        assert applied['ok'] and not (TREES / 'merged-clean').exists()
        assert all((TREES / n).is_dir() for n in NAMES if n != 'merged-clean')
        steps += ['native_dry_run_unchanged', 'native_nonforce_worktree_removed']
        write_json(BASE / 'exercise-progress.json', {'steps': steps, 'dry_run': dry, 'apply': applied})
        plan_path, _ = save_plan('generated_artifacts')
        PROOF.write_bytes(SYNTHETIC + b'changed\n')
        _, mismatch = hostctl('storage', 'inventory', '--matched-set', '--class', 'generated_artifacts')
        changed = mismatch['result']['matched_set']['classes'][0]
        assert changed['eligible_candidates'] == 0 and any('ignored_credential_marker' in r['reason'] for r in changed['retained'])
        _, refused = hostctl('storage', 'apply', '--plan', plan_path, expected=(2, 3))
        assert not refused['ok'] and PROOF.exists()
        write_json(BASE / 'generated-sha-refusal.json', {'inventory': mismatch, 'frozen_apply': refused})
        PROOF.write_bytes(SYNTHETIC)
        (BUILD / '.npmrc').write_text('fixture-only=true\n')
        _, extra = hostctl('storage', 'inventory', '--matched-set', '--class', 'generated_artifacts')
        changed = extra['result']['matched_set']['classes'][0]
        assert changed['eligible_candidates'] == 0 and any('ignored_credential_marker' in r['reason'] for r in changed['retained'])
        _, refused = hostctl('storage', 'apply', '--plan', plan_path, expected=(2, 3))
        assert not refused['ok'] and (BUILD / '.npmrc').exists()
        write_json(BASE / 'generated-credential-refusal.json', {'inventory': extra, 'frozen_apply': refused})
        (BUILD / '.npmrc').unlink()
        os.utime(BUILD, (time.time() - 172800, time.time() - 172800))
        plan_path, _ = save_plan('generated_artifacts')
        _, clean = hostctl('storage', 'apply', '--plan', plan_path)
        assert clean['ok'] and not BUILD.exists()
        write_json(BASE / 'generated-apply.json', clean)
        steps += ['changed_exact_fixture_sha_refused', 'unreviewed_credential_name_refused', 'exact_synthetic_dependency_fixture_removed']
    else:
        _, capability = hostctl('capabilities', 'storage')
        assert capability['result']['capabilities']['worktree_reclaim']['status'] == 'unavailable'
        _, dry = hostctl('storage', 'apply', '--plan', plan_path, '--dry-run', expected=(2,))
        assert not dry['ok'] and any(r['code'] == 'plan_worktree_destroy_unsupported' for r in dry['result']['validation']['refusals'])
        _, applied = hostctl('storage', 'apply', '--plan', plan_path, expected=(2,))
        assert not applied['ok'] and any(r['code'] == 'plan_capability_unsatisfactory' for r in applied['result']['validation']['refusals'])
        assert all((TREES / n).is_dir() for n in NAMES)
        row = next(c for c in observed['result']['matched_set']['classes'] if c['name'] == 'generated_artifacts')
        assert row['eligible_candidates'] == 0 and BUILD.exists()
        steps += ['native_worktree_mutation_unsupported_refused', 'generated_fixture_platform_unsupported_retained']
    # The remaining disposable repositories are intentionally kept for review;
    # no recursive deletion or forced git removal is part of the recording.
    summary = {'ok': True, 'platform': platform.system(), 'steps': steps,
               'public_proof': oracle['native_public_proof'], 'dry_run': dry, 'apply': applied,
               'unique_unmerged_verdict': json.loads((BASE / 'setup.json').read_text())['unique_unmerged_verdict'],
               'remaining_fixture_worktrees': sorted(n for n in NAMES if (TREES / n).exists()),
               'private_credentials_read': False, 'live_workspace_cleanup': False}
    write_json(BASE / 'exercise.json', summary)
    print(json.dumps(summary))


def safety_exercise():
    """Controlled external authority, not a real host/model publisher test."""
    isolated_runtime()
    root = BASE / 'safety'
    assert not root.exists(), 'safety exercise runs exactly once'
    source = Path('/tmp/hostctl-reclaim-recipes')
    assert not git(source, 'status', '--porcelain=v1')
    assert Path(__file__).read_bytes() == run([GIT, '-C', source, 'show', 'HEAD:scripts/comparison/reliable-reclaim-fixture.py']).stdout
    helper = BASE / 'snapshot'
    assert helper.is_file()
    root.mkdir(mode=0o700)
    primary = root / 'primary'; trees = root / 'trees'; candidate = trees / 'case'
    primary.mkdir(mode=0o700); trees.mkdir(mode=0o700)
    git(primary, 'init', '-q', '-b', 'main')
    (primary / 'tracked.txt').write_bytes(b'original\n')
    git(primary, 'add', '.')
    git(primary, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'synthetic salvage base')
    git(primary, 'clone', '--bare', '-q', str(primary), str(root / 'origin.git'))
    git(primary, 'remote', 'add', 'origin', str(root / 'origin.git'))
    git(primary, 'fetch', '-q', 'origin')
    git(primary, 'worktree', 'add', '--detach', '-q', str(candidate), 'HEAD')
    config = root / 'config'; config.mkdir(mode=0o700)
    policy = b'Explicit synthetic fixture authority for native binding and salvage boundaries. No publisher parity claim.\n'
    (config / 'policy.md').write_bytes(policy)
    prescription = json.loads((CONFIG / 'storage' / 'ephemeral.json').read_text())
    cls = prescription['classes']['worktrees']
    cls['roots'] = [{'path': str(trees), 'max_depth': 1, 'all_children': True, 'exclude_names': []}]
    cls['coverage'] = {'min_discovered_items': 1, 'min_matched_items': 1}
    cls['exact_pins'] = []
    cls['age']['min_age_hours'] = 0
    cls['active_claim'] = {'authority_id': 'safety-fixture-claims', 'document': str(root / 'claims.json')}
    cls['judgment'] = {'authority_id': 'safety-fixture-seeded', 'document': str(root / 'judgment.json'), 'policy': 'policy.md'}
    cls['destroy'] = {'scope': 'worktree', 'salvage': 'patch', 'salvage_root': str(root / 'salvage')}
    cls['description'] = 'Externally seeded synthetic authority; publisher behavior is not being tested.'
    prescription['classes'] = {'worktrees': cls}
    write_json(config / 'storage' / 'ephemeral.json', prescription)
    write_json(config / 'host.json', json.loads((CONFIG / 'host.json').read_text()))
    git(config, 'init', '-q'); git(config, 'add', '.')
    git(config, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'bounded native safety fixture authority')
    write_json(root / 'claims.json', {'protocol': 'claims-v1', 'authority_id': 'safety-fixture-claims',
        'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'ttl_seconds': 3600,
        'coverage_roots': [str(trees)], 'claims': []})

    def cli(*args, expected=(0,)):
        p = run([BINARY, '--config', config, *args, '--output', 'json'], expected, 600)
        return json.loads(p.stdout)

    def snapshot():
        return json.loads(run([helper, candidate]).stdout)

    def seed():
        observed = snapshot()
        assert observed['ok'] and len(observed['state_digest']) == 64
        # This controlled external document is deliberately identified as
        # fixture-seeded. It exercises reader/apply binding, never the publisher.
        write_json(root / 'judgment.json', {'protocol': 'judgment-v1', 'authority_id': 'safety-fixture-seeded',
            'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'ttl_seconds': 3600,
            'policy_digest': hashlib.sha256(policy).hexdigest(),
            'publisher': {'provider': 'hostctl', 'model': 'host-evidence-v1'},
            'verdicts': [{'path': str(candidate), 'decision': 'reclaim', 'source': 'host',
                'state_digest': observed['state_digest'],
                'reason': 'Controlled synthetic external admission; does not attest actual publisher behavior.',
                'remote_evidence': ['Synthetic HEAD independently preserved in local bare origin: ' + git(candidate, 'rev-parse', 'HEAD')]}]})
        return observed

    def inventory(expected, retained_reason='judgment_state_changed'):
        out = cli('storage', 'inventory', '--matched-set')
        row = out['result']['matched_set']['classes'][0]
        assert row['matched_paths'] == [str(candidate)] and row['eligible_candidates'] == expected
        if expected == 0:
            assert any(retained_reason in item['reason'] for item in row['retained']), 'retention must cite the native safety gate'
        return out

    def plan(name):
        out = cli('storage', 'plan', '--class', 'worktrees')
        assert out['ok']
        p = out['result']
        assert p['actions'] and {a['candidate_root'] for a in p['actions']} == {str(candidate)}
        assert not p['limits']['truncated']
        assert len(p['actions']) == 1 and p['actions'][0]['path'] == str(candidate)
        assert p['actions'][0].get('scope') != 'administrative'
        assert p['actions'][0]['expected_administrative_root'] == git(candidate, 'rev-parse', '--absolute-git-dir')
        path = root / (name + '-plan.json'); write_json(path, p)
        return path

    steps = []; results = {}
    seed(); inventory(1)
    for flag in ('assume-unchanged', 'skip-worktree'):
        git(candidate, 'update-index', '--' + flag, 'tracked.txt')
        (candidate / 'tracked.txt').write_bytes(b'concealed synthetic change\n')
        assert not git(candidate, 'status', '--porcelain=v1'), 'hidden-index fixture did not conceal status'
        snap = snapshot(); assert not snap['ok'] and 'index flags' in snap['problem']
        results[flag] = {'snapshot': snap, 'inventory': inventory(0, 'worktree_patch_not_preservable')}
        assert candidate.exists()
        git(candidate, 'update-index', '--no-' + flag, 'tracked.txt')
        git(candidate, 'checkout', '--', 'tracked.txt')
        steps.append(flag + '_hidden_content_retained')
        seed()

    dirty = candidate / 'tracked.txt'; dirty.write_bytes(b'dirtyAAA\n')
    before = seed(); inventory(1); frozen = plan('stale-content')
    porcelain = git(candidate, 'status', '--porcelain=v1')
    root_stat = candidate.stat()
    dirty.write_bytes(b'dirtyBBB\n')
    os.utime(candidate, ns=(root_stat.st_atime_ns, root_stat.st_mtime_ns))
    assert git(candidate, 'status', '--porcelain=v1') == porcelain
    assert candidate.stat().st_mtime_ns == root_stat.st_mtime_ns
    after = snapshot(); assert after['ok'] and after['state_digest'] != before['state_digest']
    stale_inventory = inventory(0)
    stale_apply = cli('storage', 'apply', '--plan', frozen, expected=(0, 2, 3))
    assert candidate.exists() and dirty.read_bytes() == b'dirtyBBB\n'
    assert not stale_apply['result']['mutated'] and stale_apply['result']['summary']['applied'] == 0
    if platform.system() == 'Darwin':
        assert any('judgment_state_changed' in action['reason'] for action in stale_apply['result']['actions'])
    results['stale_content'] = {'same_porcelain': True, 'same_root_mtime': True,
        'before_digest': before['state_digest'], 'after_digest': after['state_digest'],
        'inventory': stale_inventory, 'frozen_apply': stale_apply}
    steps.append('same_porcelain_changed_bytes_invalidate_admission')

    note = candidate / 'notes' / 'synthetic.txt'
    note.parent.mkdir(mode=0o700); note.write_bytes(b'disposable untracked preservation fixture\n')
    seed(); inventory(1); salvage_plan = plan('salvage')
    applied = cli('storage', 'apply', '--plan', salvage_plan, expected=(0, 2, 3))
    if platform.system() == 'Darwin':
        assert applied['ok'] and applied['result']['mutated'] and not candidate.exists()
        manifests = list((root / 'salvage').glob('*/manifest.json'))
        assert len(manifests) == 1
        manifest_path = manifests[0]; m = json.loads(manifest_path.read_text()); saved = manifest_path.parent
        patch = (saved / 'tracked.patch').read_bytes()
        assert m['schema'] == 'hostctl-salvage/1' and m['worktree'] == str(candidate)
        assert hashlib.sha256(patch).hexdigest() == m['patch_sha256'] and len(patch) == m['patch_size']
        assert len(m['untracked']) == 1 and m['untracked'][0]['path'] == 'notes/synthetic.txt'
        entry = m['untracked'][0]; data = (saved / 'untracked' / entry['path']).read_bytes()
        assert data == b'disposable untracked preservation fixture\n'
        assert hashlib.sha256(data).hexdigest() == entry['sha256'] and len(data) == entry['size']
        git(primary, 'apply', '--check', str(saved / 'tracked.patch'))
        results['salvage'] = {'apply': applied, 'manifest': m, 'native_patch_restore_check': True, 'untracked_readback_matches': True}
        steps.append('native_dirty_salvage_preserved_before_removal')
    else:
        assert not applied['ok'] and not applied['result']['mutated'] and candidate.exists()
        assert any(r['code'] == 'plan_capability_unsatisfactory' for r in applied['result']['validation']['refusals'])
        results['salvage'] = {'apply': applied, 'native_mutation_available': False}
        steps.append('native_linux_salvage_mutation_unsupported_retained')
    summary = {'ok': True, 'platform': platform.system(), 'authority_basis': 'explicit fixture-seeded external document',
        'publisher_parity_claim': False, 'snapshot_helper_sha256': hashlib.sha256(helper.read_bytes()).hexdigest(),
        'config_commit': git(config, 'rev-parse', 'HEAD'), 'steps': steps, 'results': results,
        'live_workspace_cleanup': False, 'private_credentials_read': False}
    write_json(root / 'exercise.json', summary)
    print(json.dumps(summary))


def swift_exercise():
    """Native Swift dependency boundary, preserving the existing depth policy."""
    isolated_runtime()
    source = Path('/tmp/hostctl-reclaim-recipes')
    assert not git(source, 'status', '--porcelain=v1')
    assert Path(__file__).read_bytes() == run([GIT, '-C', source, 'show', 'HEAD:scripts/comparison/reliable-reclaim-fixture.py']).stdout
    root = BASE / 'swift'
    assert not root.exists(), 'Swift exercise runs exactly once'
    root.mkdir(mode=0o700)
    primary = root / 'primary'; trees = root / 'trees'; tree = trees / 'case'
    primary.mkdir(mode=0o700); trees.mkdir(mode=0o700)
    git(primary, 'init', '-q')
    (primary / 'Package.swift').write_text('// Synthetic existence sentinel; never compiled.\n')
    git(primary, 'add', '.')
    git(primary, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'synthetic Swift dependency boundary')
    (primary / '.git' / 'info' / 'exclude').write_text('/.build/\n')
    git(primary, 'worktree', 'add', '--detach', '-q', str(tree), 'HEAD')
    candidate = tree / '.build' / 'checkouts'
    proof = candidate / 'posthog-ios' / '.npmrc'
    reviewed = b'registry=https://public.example.invalid\n'
    synthetic_public_key = b'-----BEGIN PUBLIC KEY-----\nU1lOVEhFVElDX1BVQkxJQ19GSVhUVVJF\n-----END PUBLIC KEY-----\n'
    for relative, content in [('posthog-ios/.npmrc', reviewed),
        ('GRDB/SQLiteCustom/src/sqlite/vsixtest/test.pfx', b'synthetic public fixture\n'),
        ('Sparkle/test-pubkey.pem', synthetic_public_key),
        ('firebase/module/credentials/.env', b'synthetic public fixture\n')]:
        path = candidate / relative
        path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        path.write_bytes(content); path.chmod(0o600)
    assert not git(tree, 'status', '--porcelain=v1')
    config = root / 'config'; config.mkdir(mode=0o700)
    prescription = json.loads((CONFIG / 'storage' / 'ephemeral.json').read_text())
    cls = prescription['classes']['generated_artifacts']
    cls['handler'] = 'worktree_artifacts'
    cls['handler_parameters']['discovery'] = {'mode': 'staged_worktrees', 'worktree_marker': '.git',
        'worktree_max_depth': 1, 'artifact_names': ['checkouts'], 'artifact_max_depth': 3,
        'prune_at_artifact_match': True}
    cls['roots'] = [{'path': str(trees), 'max_depth': 1, 'all_children': False, 'exclude_names': []}]
    cls['name_globs'] = []
    cls['sentinels']['enclosing'] = {'type': 'enclosing_container_has_file', 'container_names': ['.build'],
        'parent_files_by_candidate': {'checkouts': {'all_of': ['Package.swift'], 'any_of': []}}}
    cls['require_sentinels'] += ['enclosing']
    cls['generated_fixture_proofs'] = [{'path': 'posthog-ios/.npmrc', 'sha256': 'sha256:' + hashlib.sha256(reviewed).hexdigest()}]
    cls['description'] = 'Synthetic Swift dependency fixture; existing depth-two credential policy only.'
    prescription['classes'] = {'swift_dependencies': cls}
    write_json(config / 'storage' / 'ephemeral.json', prescription)
    write_json(config / 'host.json', json.loads((CONFIG / 'host.json').read_text()))
    git(config, 'init', '-q'); git(config, 'add', '.')
    git(config, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'predeclared Swift credential context fixture')

    def cli(*args, expected=(0,)):
        return json.loads(run([BINARY, '--config', config, *args, '--output', 'json'], expected, 600).stdout)

    def inventory():
        result = cli('storage', 'inventory', '--matched-set')
        assert result['ok']
        row = result['result']['matched_set']['classes'][0]
        assert row['matched_paths'] == [str(candidate)]
        return result, row

    observed, row = inventory()
    results = {'initial_inventory': observed}; steps = []
    if platform.system() == 'Darwin':
        assert row['eligible_paths'] == [str(candidate)]
        planned = cli('storage', 'plan', '--class', 'swift_dependencies')
        plan = planned['result']
        assert planned['ok'] and plan['actions'] and not plan['limits']['truncated']
        assert {a['candidate_root'] for a in plan['actions']} == {str(candidate)}
        frozen = root / 'plan.json'; write_json(frozen, plan)
        steps.append('exact_swift_proof_and_existing_dependency_context_admitted')
        proof.write_bytes(reviewed + b'changed\n')
        observed, row = inventory()
        assert row['eligible_candidates'] == 0 and any('ignored_credential_marker' in r['reason'] for r in row['retained'])
        refused = cli('storage', 'apply', '--plan', frozen, expected=(2, 3))
        assert not refused['ok'] and not refused['result']['mutated'] and candidate.exists()
        results['changed_proof'] = {'inventory': observed, 'frozen_apply': refused}
        write_json(root / 'changed-proof-refusal.json', results['changed_proof'])
        proof.write_bytes(reviewed)
        (candidate / '.env').write_bytes(b'synthetic root credential veto\n')
        observed, row = inventory()
        assert row['eligible_candidates'] == 0 and any('ignored_credential_marker' in r['reason'] for r in row['retained'])
        refused = cli('storage', 'apply', '--plan', frozen, expected=(2, 3))
        assert not refused['ok'] and not refused['result']['mutated'] and candidate.exists()
        results['root_credential'] = {'inventory': observed, 'frozen_apply': refused}
        write_json(root / 'root-credential-refusal.json', results['root_credential'])
        (candidate / '.env').unlink()
        observed, row = inventory(); assert row['eligible_paths'] == [str(candidate)]
        plan = cli('storage', 'plan', '--class', 'swift_dependencies')['result']
        assert plan['actions'] and not plan['limits']['truncated']
        assert {a['candidate_root'] for a in plan['actions']} == {str(candidate)}
        write_json(frozen, plan)
        applied = cli('storage', 'apply', '--plan', frozen)
        assert applied['ok'] and applied['result']['mutated'] and not applied['result'].get('mutation_uncertain', False)
        assert not candidate.exists() and tree.is_dir() and (tree / '.git').is_file() and (tree / 'Package.swift').is_file()
        assert not git(tree, 'status', '--porcelain=v1')
        results['apply'] = applied
        steps += ['changed_swift_exact_proof_refused', 'swift_store_root_credential_refused', 'native_swift_checkouts_removed_source_worktree_preserved']
    else:
        assert row['eligible_candidates'] == 0 and candidate.exists()
        assert any('apply_safety_probe_unavailable' in r['reason'] for r in row['retained'])
        steps.append('swift_exact_proof_platform_unsupported_retained')
    summary = {'ok': True, 'platform': platform.system(), 'steps': steps, 'results': results,
        'config_commit': git(config, 'rev-parse', 'HEAD'), 'candidate': str(candidate),
        'credential_assurance': 'existing dependency depth-two policy; deeper synthetic entries are outside that scope',
        'no_broader_credential_assurance': True, 'source_worktree_preserved': tree.is_dir(),
        'live_workspace_cleanup': False, 'private_credentials_read': False}
    write_json(root / 'exercise.json', summary)
    print(json.dumps(summary))


def copy_exercise():
    """Actual native completion with a descriptor-rooted primary-copy gate."""
    isolated_runtime()
    source = Path('/tmp/hostctl-reclaim-recipes')
    assert not git(source, 'status', '--porcelain=v1')
    assert Path(__file__).read_bytes() == run([GIT, '-C', source, 'show', 'HEAD:scripts/comparison/reliable-reclaim-fixture.py']).stdout
    root = BASE / 'copies'
    assert not root.exists(), 'copy exercise runs exactly once'
    root.mkdir(mode=0o700)
    primary = root / 'primary'; trees = root / 'trees'; candidate = trees / 'case'
    primary.mkdir(mode=0o700); trees.mkdir(mode=0o700)
    git(primary, 'init', '-q', '-b', 'main')
    (primary / '.gitignore').write_text('/app/.env\n')
    (primary / 'app').mkdir(mode=0o700)
    (primary / 'app' / 'main.txt').write_text('synthetic tracked source\n')
    git(primary, 'add', '.')
    git(primary, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'synthetic independent copy proof')
    git(primary, 'clone', '--bare', '-q', str(primary), str(root / 'origin.git'))
    git(primary, 'remote', 'add', 'origin', str(root / 'origin.git')); git(primary, 'fetch', '-q', 'origin')
    git(primary, 'worktree', 'add', '--detach', '-q', str(candidate), 'HEAD')
    local = candidate / 'app' / '.env'; reference = primary / 'app' / '.env'
    synthetic = b'HOSTCTL_SYNTHETIC_PUBLIC_COPY_FIXTURE\n' * 60000
    assert 1 << 20 < len(synthetic) < 4 << 20
    local.write_bytes(synthetic); local.chmod(0o600)
    # The sole bytes initially live inside the candidate. Following this
    # primary symlink would falsely claim preservation outside its removal.
    reference.symlink_to(local)
    assert not git(candidate, 'status', '--porcelain=v1')
    config = root / 'config'; config.mkdir(mode=0o700)
    (config / 'policy.md').write_text('Conclude only recoverable completed work from exact native remote evidence.\n')
    prescription = json.loads((CONFIG / 'storage' / 'ephemeral.json').read_text())
    cls = prescription['classes']['worktrees']
    cls['roots'] = [{'path': str(trees), 'max_depth': 1, 'all_children': True, 'exclude_names': []}]
    cls['coverage'] = {'min_discovered_items': 1, 'min_matched_items': 1}; cls['exact_pins'] = []
    cls['age']['min_age_hours'] = 0
    cls['destroy'] = {'scope': 'worktree', 'ignored_copies_of': 'primary_worktree'}
    cls['active_claim'] = {'authority_id': 'copy-fixture-claims', 'document': str(root / 'claims.json')}
    cls['judgment'] = {'authority_id': 'copy-fixture-completion', 'document': str(root / 'judgment.json'), 'policy': 'policy.md'}
    cls['description'] = 'Native completed synthetic worktree with independent primary-copy proof.'
    prescription['classes'] = {'copy_worktree': cls}
    write_json(config / 'storage' / 'ephemeral.json', prescription)
    write_json(config / 'host.json', json.loads((CONFIG / 'host.json').read_text()))
    git(config, 'init', '-q'); git(config, 'add', '.')
    git(config, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'predeclared independent primary copy fixture')
    write_json(root / 'claims.json', {'protocol': 'claims-v1', 'authority_id': 'copy-fixture-claims',
        'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'ttl_seconds': 3600,
        'coverage_roots': [str(trees)], 'claims': []})

    def cli(*args, expected=(0,)):
        return json.loads(run([BINARY, '--config', config, *args, '--output', 'json'], expected, 600).stdout)

    judged = cli('storage', 'judge', '--class', 'copy_worktree')
    assert judged['ok']
    doc = json.loads((root / 'judgment.json').read_text())
    verdict = next(v for v in doc['verdicts'] if v['path'] == str(candidate))
    assert verdict['source'] == 'host' and verdict['decision'] == 'reclaim' and verdict['remote_evidence']
    advertised = git(primary, 'ls-remote', '--symref', '--quiet', 'origin', 'HEAD')
    assert git(candidate, 'rev-parse', 'HEAD') + '\tHEAD' in advertised
    results = {'judge': judged, 'native_advertised_default': advertised}; steps = []

    def admission(expected, name):
        observed = cli('storage', 'inventory', '--matched-set', '--class', 'copy_worktree')
        assert observed['ok']
        row = observed['result']['matched_set']['classes'][0]
        assert row['matched_paths'] == [str(candidate)] and row['eligible_candidates'] == expected
        assert row['eligible_paths'] == ([str(candidate)] if expected else [])
        planned = cli('storage', 'plan', '--class', 'copy_worktree')
        assert planned['ok'] and not planned['result']['limits']['truncated']
        count = planned['result']['class_counts']['copy_worktree']
        assert count['matched_candidates'] == 1 and count['eligible_candidates'] == expected
        if expected == 0:
            assert any('ignored_credential_marker' in r['reason'] for r in row['retained'])
            assert not planned['result']['actions']
            assert planned['result']['class_counts']['copy_worktree']['planned_candidates'] == 0
        results[name] = {'inventory': observed, 'plan': planned}
        write_json(root / (name + '.json'), results[name])
        return planned['result']

    # Admission must withhold already unsafe candidates before any budget is
    # spent, on both platforms; final apply independently repeats its gate.
    admission(0, 'initial-symlink-withheld')
    assert reference.is_symlink() and local.read_bytes() == synthetic
    reference.unlink(); reference.write_bytes(b'X' + synthetic[1:]); reference.chmod(0o600)
    admission(0, 'initial-mismatch-withheld')
    reference.write_bytes(synthetic)
    assert not reference.is_symlink() and reference.stat().st_ino != local.stat().st_ino
    assert reference.read_bytes() == synthetic
    plan = admission(1, 'valid-independent-primary-admitted')
    actions = plan['actions']
    assert len(actions) == 1 and actions[0]['path'] == actions[0]['candidate_root'] == str(candidate)
    assert actions[0].get('scope') != 'administrative'
    assert actions[0]['expected_administrative_root'] == git(candidate, 'rev-parse', '--absolute-git-dir')
    frozen = root / 'plan.json'; write_json(frozen, plan)
    steps += ['initial_primary_alias_withheld_before_planning', 'initial_primary_mismatch_withheld_before_planning',
              'independent_regular_primary_copy_admitted_before_budget']
    if platform.system() == 'Darwin':
        # Freeze a valid plan first, then change only the outside reference.
        # Candidate state and judgment binding stay fixed throughout.
        reference.unlink(); reference.symlink_to(local)
        refused = cli('storage', 'apply', '--plan', frozen, expected=(2, 3))
        assert not refused['ok'] and not refused['result']['mutated'] and not refused['result'].get('mutation_uncertain', False)
        assert any('ignored_credential_marker' in action['reason'] for action in refused['result']['actions'])
        assert candidate.exists() and reference.is_symlink() and local.read_bytes() == synthetic
        results['symlink_back_reference_refusal'] = refused
        write_json(root / 'symlink-back-refusal.json', refused)
        reference.unlink(); reference.write_bytes(b'X' + synthetic[1:]); reference.chmod(0o600)
        refused = cli('storage', 'apply', '--plan', frozen, expected=(2, 3))
        assert not refused['ok'] and not refused['result']['mutated'] and not refused['result'].get('mutation_uncertain', False)
        assert any('ignored_credential_marker' in action['reason'] for action in refused['result']['actions'])
        assert candidate.exists() and local.read_bytes() == synthetic
        results['reference_mismatch_refusal'] = refused
        write_json(root / 'mismatch-refusal.json', refused)
        reference.write_bytes(synthetic)
        applied = cli('storage', 'apply', '--plan', frozen)
        assert applied['ok'] and applied['result']['mutated'] and not applied['result'].get('mutation_uncertain', False)
        assert not candidate.exists() and reference.is_file() and not reference.is_symlink() and reference.read_bytes() == synthetic
        assert not any(line == 'worktree ' + str(candidate) for line in git(primary, 'worktree', 'list', '--porcelain').splitlines())
        results['large_independent_regular_copy_apply'] = applied
        steps += ['primary_symlink_back_to_sole_candidate_copy_refused', 'outside_primary_reference_mismatch_refused',
                  'independent_regular_primary_copy_over_one_mib_preserved_before_removal']
    else:
        refused = cli('storage', 'apply', '--plan', frozen, expected=(2,))
        assert not refused['ok'] and not refused['result']['mutated'] and not refused['result'].get('mutation_uncertain', False)
        assert candidate.exists() and local.read_bytes() == reference.read_bytes() == synthetic
        assert any(r['code'] == 'plan_capability_unsatisfactory' for r in refused['result']['validation']['refusals'])
        results['unsupported_regular_case'] = refused
        steps.append('linux_native_copy_opt_in_mutation_unsupported_retained')
    summary = {'ok': True, 'platform': platform.system(), 'steps': steps, 'results': results,
        'config_commit': git(config, 'rev-parse', 'HEAD'), 'copy_bytes': len(synthetic),
        'synthetic_copy_sha256': hashlib.sha256(synthetic).hexdigest(), 'candidate': str(candidate),
        'completed_native_host_publisher': True, 'ignored_copy_opt_in': 'primary_worktree',
        'primary_bytes_preserved': reference.is_file(), 'live_workspace_cleanup': False, 'private_credentials_read': False}
    write_json(root / 'exercise.json', summary)
    print(json.dumps(summary))


def starvation_exercise():
    """Blocked ignored content must not consume the sole automatic item slot."""
    isolated_runtime()
    source = Path('/tmp/hostctl-reclaim-recipes')
    assert not git(source, 'status', '--porcelain=v1')
    assert Path(__file__).read_bytes() == run([GIT, '-C', source, 'show', 'HEAD:scripts/comparison/reliable-reclaim-fixture.py']).stdout
    root = BASE / 'starvation'
    assert not root.exists(), 'starvation exercise runs exactly once'
    root.mkdir(mode=0o700)
    primary = root / 'primary'; trees = root / 'trees'
    primary.mkdir(mode=0o700); trees.mkdir(mode=0o700)
    git(primary, 'init', '-q', '-b', 'main')
    (primary / '.gitignore').write_text('/.env\n/node_modules/\n')
    (primary / 'tracked.txt').write_text('synthetic tracked source\n')
    git(primary, 'add', '.')
    git(primary, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'synthetic admission before item budget')
    git(primary, 'clone', '--bare', '-q', str(primary), str(root / 'origin.git'))
    git(primary, 'remote', 'add', 'origin', str(root / 'origin.git')); git(primary, 'fetch', '-q', 'origin')
    blocked = trees / 'a-largest-blocked'; safe = trees / 'b-small-generated'
    for path in [blocked, safe]:
        git(primary, 'worktree', 'add', '--detach', '-q', str(path), 'HEAD')
    unique = blocked / '.env'
    public_bytes = b'SYNTHETIC_PUBLIC_UNIQUE_CREDENTIAL_FIXTURE\n' * 4096
    unique.write_bytes(public_bytes); unique.chmod(0o600)
    generated = safe / 'node_modules' / 'fixture-package' / 'cache.bin'
    generated.parent.mkdir(mode=0o700, parents=True)
    generated.write_bytes(b'synthetic generated cache\n' * 64)
    assert all(not git(path, 'status', '--porcelain=v1') for path in [blocked, safe])
    sizes = {str(path): int(run(['/usr/bin/du', '-sk', path]).stdout.split()[0]) * 1024 for path in [blocked, safe]}
    assert sizes[str(blocked)] > sizes[str(safe)] > 0, 'blocked candidate must lead largest-first selection'
    config = root / 'config'; config.mkdir(mode=0o700)
    (config / 'policy.md').write_text('Conclude only recoverable completed work from exact native remote evidence.\n')
    prescription = json.loads((CONFIG / 'storage' / 'ephemeral.json').read_text())
    cls = prescription['classes']['worktrees']
    cls['roots'] = [{'path': str(trees), 'max_depth': 1, 'all_children': True, 'exclude_names': []}]
    cls['coverage'] = {'min_discovered_items': 2, 'min_matched_items': 2}; cls['exact_pins'] = []
    cls['age']['min_age_hours'] = 0; cls['destroy'] = {'scope': 'worktree'}
    cls['active_claim'] = {'authority_id': 'starvation-fixture-claims', 'document': str(root / 'claims.json')}
    cls['judgment'] = {'authority_id': 'starvation-fixture-completion', 'document': str(root / 'judgment.json'), 'policy': 'policy.md'}
    cls['description'] = 'Larger unsafe ignored content is withheld before the single automatic item budget.'
    prescription['classes'] = {'starvation_worktrees': cls}
    prescription['automatic'] = {'max_items': 1, 'max_bytes_gib': 2, 'selection_order': 'largest_candidate_bytes'}
    write_json(config / 'storage' / 'ephemeral.json', prescription)
    write_json(config / 'host.json', json.loads((CONFIG / 'host.json').read_text()))
    git(config, 'init', '-q'); git(config, 'add', '.')
    git(config, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'predeclared native item budget starvation fixture')
    write_json(root / 'claims.json', {'protocol': 'claims-v1', 'authority_id': 'starvation-fixture-claims',
        'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'ttl_seconds': 3600,
        'coverage_roots': [str(trees)], 'claims': []})

    def cli(*args, expected=(0,)):
        return json.loads(run([BINARY, '--config', config, *args, '--output', 'json'], expected, 600).stdout)

    judged = cli('storage', 'judge', '--class', 'starvation_worktrees')
    assert judged['ok']
    doc = json.loads((root / 'judgment.json').read_text())
    for path in [blocked, safe]:
        verdict = next(v for v in doc['verdicts'] if v['path'] == str(path))
        assert verdict['source'] == 'host' and verdict['decision'] == 'reclaim' and verdict['remote_evidence']
    advertised = git(primary, 'ls-remote', '--symref', '--quiet', 'origin', 'HEAD')
    assert git(primary, 'rev-parse', 'HEAD') + '\tHEAD' in advertised
    observed = cli('storage', 'inventory', '--matched-set', '--class', 'starvation_worktrees')
    assert observed['ok']
    row = observed['result']['matched_set']['classes'][0]
    assert row['matched_paths'] == sorted([str(blocked), str(safe)]) and row['matched_candidates'] == 2
    assert row['eligible_paths'] == [str(safe)] and row['eligible_candidates'] == 1
    assert any(r['path'] == str(blocked) and 'ignored_credential_marker' in r['reason'] for r in row['retained'])
    planned = cli('storage', 'plan', '--class', 'starvation_worktrees')
    assert planned['ok']
    plan = planned['result']; actions = plan['actions']
    assert len(actions) == 1 and actions[0]['path'] == actions[0]['candidate_root'] == str(safe)
    assert actions[0].get('scope') != 'administrative' and not plan['limits']['truncated']
    assert plan['limits']['max_action_items'] == 1
    count = plan['class_counts']['starvation_worktrees']
    assert count['matched_candidates'] == 2 and count['eligible_candidates'] == count['planned_candidates'] == 1
    assert actions[0]['expected_administrative_root'] == git(safe, 'rev-parse', '--absolute-git-dir')
    write_json(root / 'plan.json', plan)
    head = git(primary, 'rev-parse', 'HEAD'); primary_status = git(primary, 'status', '--porcelain=v1')
    blocked_admin = Path(git(blocked, 'rev-parse', '--absolute-git-dir'))
    automatic = cli('storage', 'auto', '--class', 'starvation_worktrees', expected=(0, 3) if platform.system() == 'Darwin' else (2,))
    result = automatic['result']
    auto_actions = result['plan']['actions']
    assert len(auto_actions) == 1 and auto_actions[0]['path'] == auto_actions[0]['candidate_root'] == str(safe)
    assert not result['plan']['limits']['truncated'] and auto_actions[0].get('scope') != 'administrative'
    assert result['plan']['limits']['max_action_items'] == 1
    assert result['plan']['class_counts']['starvation_worktrees']['eligible_candidates'] == 1
    assert not result.get('mutation_uncertain', False)
    assert blocked.is_dir() and unique.read_bytes() == public_bytes and blocked_admin.is_dir()
    assert git(blocked, 'rev-parse', 'HEAD') == git(primary, 'rev-parse', 'HEAD') == head
    assert git(primary, 'status', '--porcelain=v1') == primary_status
    registration = git(primary, 'worktree', 'list', '--porcelain').splitlines()
    assert 'worktree ' + str(blocked) in registration
    steps = ['two_completed_native_host_verdicts', 'larger_unique_ignored_credential_withheld_before_item_budget',
             'smaller_generated_worktree_selected_with_max_items_one']
    if platform.system() == 'Darwin':
        assert result['mutated'] and result['summary']['applied'] == 1 and not safe.exists()
        assert 'worktree ' + str(safe) not in registration
        assert len(result['actions']) == 1 and result['actions'][0]['path'] == str(safe)
        steps.append('native_auto_removed_only_smaller_generated_worktree')
    else:
        assert not automatic['ok'] and not result['mutated'] and result['summary']['applied'] == 0 and safe.is_dir()
        assert any(r['code'] == 'plan_capability_unsatisfactory' for r in result['validation']['refusals'])
        assert 'worktree ' + str(safe) in registration
        steps.append('linux_shared_read_admission_equal_native_mutation_unsupported')
    summary = {'ok': True, 'platform': platform.system(), 'steps': steps,
        'results': {'judge': judged, 'inventory': observed, 'plan': planned, 'auto': automatic},
        'native_advertised_default': advertised, 'allocated_candidate_bytes_before': sizes,
        'blocked_candidate_preserved': True, 'primary_source_preserved': True,
        'config_commit': git(config, 'rev-parse', 'HEAD'), 'completed_native_host_publisher': True,
        'selection_order': 'largest_candidate_bytes', 'max_items': 1,
        'byte_budget_regression': 'separate native Go test; not asserted by this exercise',
        'live_workspace_cleanup': False, 'private_credentials_read': False}
    write_json(root / 'exercise.json', summary)
    print(json.dumps(summary))


def oversized_patch_exercise():
    """An unpreservable dirty patch is withheld before the sole item slot."""
    isolated_runtime()
    source = Path('/tmp/hostctl-reclaim-recipes')
    assert not git(source, 'status', '--porcelain=v1')
    assert Path(__file__).read_bytes() == run([GIT, '-C', source, 'show', 'HEAD:scripts/comparison/reliable-reclaim-fixture.py']).stdout
    helper = BASE / 'snapshot'
    assert helper.is_file()
    root = BASE / 'oversized-patch'
    assert not root.exists(), 'oversized patch exercise runs exactly once'
    root.mkdir(mode=0o700)
    primary = root / 'primary'; trees = root / 'trees'
    primary.mkdir(mode=0o700); trees.mkdir(mode=0o700)
    git(primary, 'init', '-q', '-b', 'main')
    (primary / 'tracked.txt').write_bytes(b'synthetic source baseline\n')
    git(primary, 'add', '.')
    git(primary, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'synthetic small completed base')
    safe_head = git(primary, 'rev-parse', 'HEAD')
    # Exactly 5 MiB of public synthetic text, not a large live-tree fixture.
    lines = []
    for number in range((5 * 1024 * 1024) // 128):
        prefix = ('hostctl public synthetic preservation line %08d ' % number).encode()
        lines.append(prefix + b'x' * (127 - len(prefix)) + b'\n')
    original = b''.join(lines)
    assert len(original) == 5 * 1024 * 1024
    (primary / 'large.txt').write_bytes(original)
    git(primary, 'add', 'large.txt')
    git(primary, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'synthetic bounded oversized patch base')
    git(primary, 'clone', '--bare', '-q', str(primary), str(root / 'origin.git'))
    git(primary, 'remote', 'add', 'origin', str(root / 'origin.git')); git(primary, 'fetch', '-q', 'origin')
    blocked = trees / 'a-largest-oversized-patch'; safe = trees / 'b-small-preservable'
    git(primary, 'worktree', 'add', '--detach', '-q', str(blocked), 'HEAD')
    git(primary, 'worktree', 'add', '--detach', '-q', str(safe), safe_head)
    dirty = blocked / 'large.txt'; remaining = original[:512 * 1024]
    dirty.write_bytes(remaining)
    assert git(blocked, 'status', '--porcelain=v1') == 'M large.txt'
    assert not git(safe, 'status', '--porcelain=v1')
    native_patch = run([GIT, '-C', blocked, 'diff', '--no-ext-diff', '--no-textconv', '--binary', 'HEAD', '--']).stdout
    assert 4 * 1024 * 1024 < len(native_patch) < 6 * 1024 * 1024
    patch_observation = {'size_bytes': len(native_patch), 'sha256': hashlib.sha256(native_patch).hexdigest(),
                         'existing_patch_cap_bytes': 4 * 1024 * 1024}
    del native_patch
    snapshot = json.loads(run([helper, blocked]).stdout)
    assert snapshot['ok'] and len(snapshot['state_digest']) == 64, 'raw dirty binding must remain within the existing snapshot bounds'
    sizes = {str(path): int(run(['/usr/bin/du', '-sk', path]).stdout.split()[0]) * 1024 for path in [blocked, safe]}
    assert sizes[str(blocked)] > sizes[str(safe)] > 0, 'oversized patch candidate must lead largest-first selection'
    config = root / 'config'; config.mkdir(mode=0o700)
    policy = b'Explicit synthetic fixture authority following independently verified native remote completion. No publisher parity claim.\n'
    (config / 'policy.md').write_bytes(policy)
    prescription = json.loads((CONFIG / 'storage' / 'ephemeral.json').read_text())
    cls = prescription['classes']['worktrees']
    cls['roots'] = [{'path': str(trees), 'max_depth': 1, 'all_children': True, 'exclude_names': []}]
    cls['coverage'] = {'min_discovered_items': 2, 'min_matched_items': 2}; cls['exact_pins'] = []
    cls['age']['min_age_hours'] = 0
    cls['destroy'] = {'scope': 'worktree', 'salvage': 'patch', 'salvage_root': str(root / 'salvage')}
    cls['active_claim'] = {'authority_id': 'oversized-patch-fixture-claims', 'document': str(root / 'claims.json')}
    cls['judgment'] = {'authority_id': 'oversized-patch-fixture-seeded', 'document': str(root / 'judgment.json'), 'policy': 'policy.md'}
    cls['description'] = 'A completed larger dirty worktree exceeding the existing patch cap is withheld before the sole item budget.'
    prescription['classes'] = {'oversized_patch_worktrees': cls}
    prescription['automatic'] = {'max_items': 1, 'max_bytes_gib': 2, 'selection_order': 'largest_candidate_bytes'}
    write_json(config / 'storage' / 'ephemeral.json', prescription)
    write_json(config / 'host.json', json.loads((CONFIG / 'host.json').read_text()))
    git(config, 'init', '-q'); git(config, 'add', '.')
    git(config, '-c', 'user.name=hostctl fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'predeclared bounded oversized patch admission fixture')
    write_json(root / 'claims.json', {'protocol': 'claims-v1', 'authority_id': 'oversized-patch-fixture-claims',
        'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'ttl_seconds': 3600,
        'coverage_roots': [str(trees)], 'claims': []})

    def cli(*args, expected=(0,)):
        return json.loads(run([BINARY, '--config', config, *args, '--output', 'json'], expected, 600).stdout)

    # Dirty completed work is normally escalated to the configured model.
    # Bind an explicitly controlled external document instead of pretending
    # this native fixture proves the model publisher's completion decision.
    advertised = git(primary, 'ls-remote', '--symref', '--quiet', 'origin', 'HEAD')
    default_head = git(primary, 'rev-parse', 'HEAD')
    assert default_head + '\tHEAD' in advertised
    verdicts = []; completion_proofs = []
    for path in [blocked, safe]:
        candidate_head = git(path, 'rev-parse', 'HEAD')
        assert run([GIT, '-C', path, 'merge-base', '--is-ancestor', candidate_head, default_head], (0, 1)).returncode == 0
        binding = json.loads(run([helper, path]).stdout)
        assert binding['ok'] and len(binding['state_digest']) == 64
        if path == blocked:
            assert binding['state_digest'] == snapshot['state_digest']
        completion_proofs.append({'path': str(path), 'candidate_head': candidate_head,
            'advertised_default_head': default_head, 'native_candidate_ancestor_of_default': True})
        verdicts.append({'path': str(path), 'decision': 'reclaim', 'source': 'host',
            'state_digest': binding['state_digest'],
            'reason': 'Controlled fixture-seeded completion admission; native ancestry checked independently. No publisher parity claim.',
            'remote_evidence': ['Synthetic HEAD ' + candidate_head + ' independently contained in advertised bare-origin default ' + default_head]})
    seeded = {'protocol': 'judgment-v1', 'authority_id': 'oversized-patch-fixture-seeded',
        'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'ttl_seconds': 3600,
        'policy_digest': hashlib.sha256(policy).hexdigest(),
        'publisher': {'provider': 'hostctl', 'model': 'host-evidence-v1'}, 'verdicts': verdicts}
    write_json(root / 'judgment.json', seeded)
    observed = cli('storage', 'inventory', '--matched-set', '--class', 'oversized_patch_worktrees')
    assert observed['ok']
    row = observed['result']['matched_set']['classes'][0]
    assert row['matched_paths'] == sorted([str(blocked), str(safe)]) and row['matched_candidates'] == 2
    assert row['eligible_paths'] == [str(safe)] and row['eligible_candidates'] == 1
    assert any(item['path'] == str(blocked) and 'worktree_patch_not_preservable' in item['reason'] for item in row['retained'])
    planned = cli('storage', 'plan', '--class', 'oversized_patch_worktrees')
    assert planned['ok']
    plan = planned['result']; actions = plan['actions']
    assert len(actions) == 1 and actions[0]['path'] == actions[0]['candidate_root'] == str(safe)
    assert actions[0].get('scope') != 'administrative' and not plan['limits']['truncated']
    assert plan['limits']['max_action_items'] == 1
    count = plan['class_counts']['oversized_patch_worktrees']
    assert count['matched_candidates'] == 2 and count['eligible_candidates'] == count['planned_candidates'] == 1
    safe_admin = Path(git(safe, 'rev-parse', '--absolute-git-dir'))
    blocked_admin = Path(git(blocked, 'rev-parse', '--absolute-git-dir'))
    assert actions[0]['expected_administrative_root'] == str(safe_admin)
    write_json(root / 'plan.json', plan)
    head = git(primary, 'rev-parse', 'HEAD'); primary_status = git(primary, 'status', '--porcelain=v1')
    automatic = cli('storage', 'auto', '--class', 'oversized_patch_worktrees', expected=(0, 3) if platform.system() == 'Darwin' else (2,))
    result = automatic['result']; auto_actions = result['plan']['actions']
    assert len(auto_actions) == 1 and auto_actions[0]['path'] == auto_actions[0]['candidate_root'] == str(safe)
    assert not result['plan']['limits']['truncated'] and auto_actions[0].get('scope') != 'administrative'
    assert result['plan']['limits']['max_action_items'] == 1
    assert result['plan']['class_counts']['oversized_patch_worktrees']['eligible_candidates'] == 1
    assert not result.get('mutation_uncertain', False)
    assert blocked.is_dir() and dirty.read_bytes() == remaining and blocked_admin.is_dir()
    assert git(blocked, 'rev-parse', 'HEAD') == git(primary, 'rev-parse', 'HEAD') == head
    assert git(blocked, 'status', '--porcelain=v1') == 'M large.txt'
    assert (primary / 'large.txt').read_bytes() == original and git(primary, 'status', '--porcelain=v1') == primary_status
    registration = git(primary, 'worktree', 'list', '--porcelain').splitlines()
    assert 'worktree ' + str(blocked) in registration
    assert not list((root / 'salvage').glob('*/manifest.json')), 'oversized patch must not start a failed salvage publication'
    steps = ['two_native_completed_fixture_seeded_bindings', 'raw_snapshot_bound_preserves_dirty_binding',
             'native_git_patch_exceeds_unchanged_four_mib_cap', 'oversized_dirty_patch_withheld_before_item_budget',
             'smaller_preservable_worktree_selected_with_max_items_one']
    if platform.system() == 'Darwin':
        assert result['mutated'] and result['summary']['applied'] == 1 and result['summary']['failed'] == 0
        assert result['summary']['skipped_gate'] == 0 and result['summary']['uncertain'] == 0
        assert not safe.exists() and not safe_admin.exists() and 'worktree ' + str(safe) not in registration
        assert len(result['actions']) == 1 and result['actions'][0]['path'] == str(safe)
        steps.append('native_auto_removed_only_smaller_preservable_worktree')
    else:
        assert not automatic['ok'] and not result['mutated'] and result['summary']['applied'] == 0 and safe.is_dir() and safe_admin.is_dir()
        assert any(v['code'] == 'plan_capability_unsatisfactory' for v in result['validation']['refusals'])
        assert 'worktree ' + str(safe) in registration
        steps.append('linux_shared_read_patch_admission_equal_native_mutation_unsupported')
    summary = {'ok': True, 'platform': platform.system(), 'steps': steps,
        'results': {'fixture_seeded_judgment': seeded, 'inventory': observed, 'plan': planned, 'auto': automatic},
        'native_advertised_default': advertised, 'allocated_candidate_bytes_before': sizes,
        'native_patch_observation': patch_observation, 'original_synthetic_text_bytes': len(original),
        'retained_dirty_text_bytes': len(remaining), 'retained_dirty_text_sha256': hashlib.sha256(remaining).hexdigest(),
        'snapshot_helper_sha256': hashlib.sha256(helper.read_bytes()).hexdigest(), 'snapshot': snapshot,
        'blocked_candidate_preserved': True, 'blocked_native_registration_preserved': True,
        'primary_source_preserved': True, 'config_commit': git(config, 'rev-parse', 'HEAD'),
        'authority_basis': 'explicit fixture-seeded external document', 'publisher_parity_claim': False,
        'native_completion_proofs': completion_proofs, 'selection_order': 'largest_candidate_bytes', 'max_items': 1,
        'live_workspace_cleanup': False, 'private_credentials_read': False}
    write_json(root / 'exercise.json', summary)
    print(json.dumps(summary))


if __name__ == '__main__':
    assert len(sys.argv) >= 2
    isolated_runtime()
    if sys.argv[1] == 'setup':
        assert len(sys.argv) == 3
        setup(sys.argv[2])
    elif sys.argv[1] == 'finish-setup':
        assert len(sys.argv) == 5
        finish_setup(sys.argv[2], sys.argv[3], sys.argv[4])
    elif sys.argv[1] == 'status':
        print(json.dumps(status()))
    elif sys.argv[1] == 'exercise':
        exercise()
    elif sys.argv[1] == 'safety-exercise':
        safety_exercise()
    elif sys.argv[1] == 'swift-exercise':
        swift_exercise()
    elif sys.argv[1] == 'copy-exercise':
        copy_exercise()
    elif sys.argv[1] == 'starvation-exercise':
        starvation_exercise()
    elif sys.argv[1] == 'oversized-patch-exercise':
        oversized_patch_exercise()
    elif sys.argv[1] == 'provenance':
        print(json.dumps({'fixture_sha256': hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
                          'setup': json.loads((BASE / 'setup.json').read_text()),
                          'native_platform': platform.system(), 'native_git': git(REPO, '--version')}))
    else:
        raise AssertionError('unknown fixture operation')
