"""Bounded, identity-verifiable OpenCode subprocess adapter."""
import json
import os
import secrets
import signal
import shutil
import subprocess
import time
from pathlib import Path

MAX_LOG_BYTES = 8 * 1024 * 1024
MAX_RESULT_BYTES = 1024 * 1024
BRIDGE_SECRETS = ('JIRA_EMAIL', 'JIRA_API_TOKEN', 'ATLASSIAN_API_TOKEN', 'JIRA_TOKEN',
                  'JIRA_BASE_URL', 'JIRA_PASSWORD', 'ATLASSIAN_EMAIL', 'ATLASSIAN_TOKEN',
                  'GH_TOKEN', 'GITHUB_TOKEN')


def _proc(pid):
    try:
        boot = Path('/proc/sys/kernel/random/boot_id').read_text().strip()
        stat = Path(f'/proc/{int(pid)}/stat').read_text()
        tail = stat[stat.rfind(')') + 2:].split()  # begins at proc field 3
        return {'boot_id': boot, 'starttime': tail[19], 'state': tail[0],
                'pgrp': int(tail[2]), 'session': int(tail[3])}
    except (OSError, ValueError, IndexError, TypeError):
        return None


def process_identity(pid):
    p = _proc(pid)
    return ({'boot_id': p['boot_id'], 'starttime': p['starttime']} if p else None)


def _group_active(group):
    """Inspect surviving local group members, including after the leader exits."""
    if not isinstance(group, int) or group <= 1:
        return None
    for entry in Path('/proc').iterdir():
        if entry.name.isdigit():
            member = _proc(int(entry.name))
            if member and member['pgrp'] == group and member['state'] not in ('Z', 'X'):
                return True
    return False


def _matches(metadata):
    pid = metadata.get('pid')
    identity = metadata.get('identity') or {}
    p = _proc(pid) if pid else None
    return bool(p and identity.get('boot_id') == p['boot_id'] and
                identity.get('starttime') == p['starttime'] and
                p['pgrp'] == metadata.get('process_group') == int(pid) and
                p['session'] == metadata.get('process_group'))


def inspect(metadata):
    """Report active/exited/unknown without signaling or trusting a recycled PID."""
    if not isinstance(metadata, dict) or not metadata.get('pid') or not metadata.get('identity'):
        return 'unknown'
    try:
        boot = Path('/proc/sys/kernel/random/boot_id').read_text().strip()
    except OSError:
        return 'unknown'
    if boot != metadata['identity'].get('boot_id'):
        return 'exited'  # A local process cannot survive a machine reboot.
    active = _group_active(metadata.get('process_group'))
    p = _proc(metadata['pid'])
    if p is None:
        return 'exited' if active is False else 'unknown'
    if not _matches(metadata):
        return 'exited' if active is False else 'unknown'
    return 'active' if active else ('exited' if active is False else 'unknown')


def cancel(metadata, grace=3):
    """Terminate only the verified owned process group."""
    if not _matches(metadata):
        return False
    group = int(metadata['process_group'])
    os.killpg(group, signal.SIGTERM)
    deadline = time.monotonic() + grace
    while time.monotonic() < deadline:
        state = inspect(metadata)
        if state != 'active':
            return state == 'exited'
        time.sleep(.05)
    if _matches(metadata):
        os.killpg(group, signal.SIGKILL)
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            if inspect(metadata) == 'exited':
                return True
            time.sleep(.05)
    return False


def _private_dir(path):
    path = Path(path).absolute()
    if any(parent.is_symlink() for parent in (path, *path.parents)):
        raise RuntimeError('run directory must not contain symlinks')
    path.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(path, 0o700)
    return path


def run(cfg, run_id, attempt, phase, prompt, run_dir, timeout=None, *, on_spawn=None, on_tick=None):
    if phase not in ('implementation', 'validation'):
        raise ValueError('phase must be implementation or validation')
    directory = _private_dir(run_dir)
    suffix = secrets.token_hex(12)
    result_path = directory / f'{attempt}-{phase}-{suffix}.json'
    log_path = directory / f'{attempt}-{phase}-{suffix}.log'
    profile = Path(cfg['profile_dir']).resolve()
    opencode_config = profile / 'opencode'
    companion = profile / 'companion'
    env = os.environ.copy()
    for name in list(env):
        if name.startswith('OPENCODE_CONFIG') or name.startswith('OPENCODE_CLI_CONFIG'):
            env.pop(name, None)
    for name in BRIDGE_SECRETS:
        env.pop(name, None)
    companion_bin = companion / 'bin' / 'companion'
    env.update(XDG_CONFIG_HOME=str(profile), OPENCODE_CONFIG_DIR=str(opencode_config),
               SOWER_FACTORY_GUARDRAILS=str(opencode_config / 'guardrails.txt'),
               SOWER_COMPANION_HOME=str(companion / 'home'),
               SOWER_COMPANION_CONFIG=str(companion / 'config.yaml'),
               SOWER_COMPANION_BIN=str(companion_bin if companion_bin.is_file()
                                         else (shutil.which('companion', path=env.get('PATH')) or 'companion')))
    agent = cfg['implementation_agent'] if phase == 'implementation' else cfg['validator_agent']
    cmd = [cfg['opencode_bin'], 'run', '--standalone', '--format', 'json', '--agent', agent]
    if cfg.get('auto_approve') is True:
        cmd.append('--auto')
    schema = ('Result JSON schema v1: {"version":1,"run_id":...,"attempt":...,"phase":"implemented"|"questions" '
              '(or for validation: "validated"|"questions"),"checkpoint":"...","questions":[]} . '
              'For questions include objects {"id":"Q1","question":"...","consequence":"...","recommendation":"..."}. '
              'Implementation success uses phase implemented and checkpoint. Validation uses phase validated, '
              "candidate_commit exact 40-char SHA, checks:[{command,exit_code}], issues:[]. Write the JSON at "
              f'{result_path}; run_id={run_id}; attempt={attempt}. Zero exit is not success. ')
    guard = ('HEADLESS only: never invoke interactive question tools, TUI prompts, or ask the operator. Batch blockers in result JSON and exit. '
             'Do not write Jira/GitHub or other external systems; do not push, force-push, merge, deploy, or create PRs. ')
    if phase == 'validation':
        guard += 'Independent validator, fresh session only: do not edit repository files, commit, push, or continue/reuse an implementation session. Only write the requested result JSON outside the repository. '
    cmd.append(guard + schema + prompt)
    log = log_path.open('xb')
    os.chmod(log_path, 0o600)
    try:
        proc = subprocess.Popen(cmd, cwd=cfg['project_dir'], env=env, stdout=log,
                                stderr=subprocess.STDOUT, start_new_session=True)
    except BaseException:
        log.close()
        raise
    identity = process_identity(proc.pid)
    metadata = {'pid': proc.pid, 'identity': identity, 'process_group': proc.pid,
                'log': str(log_path), 'result_path': str(result_path)}
    if on_spawn:
        try:
            on_spawn(dict(metadata))
        except BaseException:
            cancel(metadata)
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                pass
            log.close()
            raise
    deadline = time.monotonic() + (timeout if timeout is not None else cfg['max_runtime_seconds'])
    timed_out = cancelled = over_limit = False
    try:
        while proc.poll() is None:
            if log_path.stat().st_size >= MAX_LOG_BYTES:
                over_limit = True
                cancel(metadata)
                break
            if on_tick is not None and on_tick() is False:
                cancelled = True
                cancel(metadata)
                break
            if time.monotonic() >= deadline:
                timed_out = True
                cancel(metadata)
                break
            time.sleep(.1)
        code = proc.wait(timeout=10)
        if inspect(metadata) != 'exited':
            raise RuntimeError('worker descendants remain or ownership is uncertain; preserve for recovery')
    except BaseException:
        cancel(metadata)
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            pass  # Ownership uncertainty is handled by durable restart reconciliation.
        raise
    finally:
        log.close()
    metadata.update(exit_code=code, timed_out=timed_out, cancelled=cancelled,
                    log_bytes=min(log_path.stat().st_size, MAX_LOG_BYTES))
    if over_limit:
        raise RuntimeError('worker log exceeded bounded size; process terminated')
    return metadata


def load_result(path, run_id, attempt, phase):
    if phase not in ('implementation', 'validation'):
        raise ValueError('phase must be implementation or validation')
    p = Path(path)
    if p.is_symlink() or not p.is_file():
        raise ValueError('result must be a regular, non-symlink file')
    if p.stat().st_size > MAX_RESULT_BYTES:
        raise ValueError('worker result exceeds size limit')
    with p.open('r', encoding='utf-8') as stream:
        obj = json.load(stream)
    outcomes = ('implemented', 'questions') if phase == 'implementation' else ('validated', 'questions')
    if not isinstance(obj, dict) or obj.get('version') != 1 or obj.get('run_id') != run_id or obj.get('attempt') != attempt or obj.get('phase') not in outcomes:
        raise ValueError('worker result identity/schema mismatch')
    return obj
