"""Local inspection and explicitly activated factory commands."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import time

from . import config


def _version(cfg):
    try:
        value = subprocess.check_output([cfg['opencode_bin'], '--version'], text=True,
                                        stderr=subprocess.DEVNULL, timeout=10).strip()
        return value in ('2.2.2', 'v2.2.2', 'opencode v2.2.2')
    except (OSError, subprocess.SubprocessError):
        return False


def main(argv=None):
    parser = argparse.ArgumentParser(prog='sower-factory')
    parser.add_argument('--config', required=True)
    parser.add_argument('command', choices=('doctor', 'once', 'serve', 'status', 'approval-template', 'cancel'))
    parser.add_argument('issue', nargs='?')
    args = parser.parse_args(argv)
    os.umask(0o077)
    store = None
    try:
        cfg = config.load(args.config)
        config.validate(cfg)
        if args.command in ('cancel', 'approval-template') and (
                not args.issue or not re.fullmatch(re.escape(cfg['jira_project']) + r'-\d+', args.issue)):
            raise ValueError('a valid configured-project issue key is required')
        if args.command == 'doctor':
            findings = {'enabled': cfg['enabled'], 'headless_tools_approved': cfg['auto_approve'],
                        'project_directory': bool(cfg['project_dir']) and Path(cfg['project_dir']).is_dir(),
                        'required_role': Path(cfg['role_file']).is_file(),
                        'profile': (Path(cfg['profile_dir']) / 'opencode' / 'opencode.json').is_file(),
                        'jira_credentials_present': bool(os.getenv('JIRA_EMAIL') and os.getenv('JIRA_API_TOKEN')),
                        'authorized_humans': bool(cfg['authorized_account_ids']),
                        'bot_identity': bool(cfg['bot_account_id']) and cfg['bot_account_id'] not in cfg['authorized_account_ids'],
                        'task_type': bool(cfg['task_type_id']), 'opencode_2_2_2': _version(cfg),
                        'github_cli': not cfg['allow_push'] or bool(shutil.which('gh'))}
            print(json.dumps(findings, indent=2, sort_keys=True))
            return 0 if all(findings.values()) else 2
        if args.command == 'cancel':
            directory = Path(cfg['state_dir']) / 'cancel-requests'
            directory.mkdir(mode=0o700, parents=True, exist_ok=True)
            if directory.is_symlink():
                raise ValueError('unsafe cancellation request directory')
            target = directory / (args.issue + '.json')
            try:
                fd = os.open(target, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
            except FileExistsError:
                if target.is_symlink() or not target.is_file():
                    raise ValueError('unsafe existing cancellation request')
            else:
                with os.fdopen(fd, 'w') as stream:
                    json.dump({'issue': args.issue, 'requested': True}, stream)
                    stream.flush()
                    os.fsync(stream.fileno())
            print('Cancellation requested; artifacts will be preserved.')
            return 0
        if args.command in ('once', 'serve'):
            config.validate(cfg, active=True)
            if not _version(cfg):
                raise ValueError('OpenCode 2.2.2 is required by the checked execution adapter')
        from .state import Store
        store = Store(Path(cfg['state_dir']) / 'runs.sqlite3')
        if args.command == 'status':
            keys = ('issue_key', 'run_id', 'phase', 'observed_at', 'attempt', 'branch', 'pr_url', 'recovery_reason')
            print(json.dumps([{k: row[k] for k in keys if k in row} for row in store.all()], indent=2))
            return 0
        from .jira import Jira
        from .engine import Engine, approval_template
        jira = Jira(cfg)
        if args.command == 'approval-template':
            print(approval_template(jira.issue(args.issue), cfg, jira))
            return 0
        if jira.me().get('accountId') != cfg['bot_account_id']:
            raise ValueError('authenticated Jira account does not match bot_account_id')
        engine = Engine(cfg, store, jira)
        def stop(*_):
            engine.stopping = True
        signal.signal(signal.SIGTERM, stop)
        signal.signal(signal.SIGINT, stop)
        if args.command == 'once':
            print(json.dumps({'claimed': engine.once()}))
            return 0
        backoff = cfg['poll_seconds']
        with store.lock():
            while not engine.stopping:
                try:
                    engine._poll()
                    backoff = cfg['poll_seconds']
                except Exception as exc:
                    # Never log HTTP payloads, credentials or untrusted model text.
                    print('Polling deferred: ' + type(exc).__name__, file=sys.stderr, flush=True)
                    backoff = min(max(15, backoff * 2), 300)
                deadline = time.monotonic() + backoff
                while not engine.stopping and time.monotonic() < deadline:
                    time.sleep(.2)
        return 0
    except (ValueError, RuntimeError, OSError, subprocess.SubprocessError) as exc:
        print('factory: ' + str(exc), file=sys.stderr)
        return 2
    finally:
        if store:
            store.close()
