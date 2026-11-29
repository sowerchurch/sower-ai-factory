import copy
import json
import subprocess
import tempfile
import time
import unittest
from unittest import mock
from pathlib import Path

from sower_factory.config import DEFAULTS
from sower_factory.engine import Engine, PREFIX, parse_command, scope_digest
from sower_factory.state import Store


class Jira:
    def __init__(self):
        self.task = {'key': 'SOW-1', 'fields': {
            'summary': 'Task', 'description': 'See https://jira.example/wiki/pages/42',
            'issuelinks': [], 'issuetype': {'id': '3', 'subtask': False},
            'status': {'name': 'Ready'}, 'labels': ['ai-ready']}}
        self.rfc = {'version': {'number': 1}, 'body': {'storage': {'value': 'RFC text'}}}
        self.notes = []
        self.next_id = 1
        self.clock = 0
        self.fail_after_create = False
        self.search_count = 0
        self.extra_candidates = []

    def comments(self, key): return self.notes
    def issue(self, key): return copy.deepcopy(self.task) if key == 'SOW-1' else None
    def page(self, key): return self.rfc
    def search_ready(self):
        self.search_count += 1
        return [self.issue('SOW-1'), *copy.deepcopy(self.extra_candidates)]
    def add_comment(self, key, body):
        ident = str(self.next_id); self.next_id += 1
        self.clock += 1
        stamp = f'2026-01-01T00:00:{self.clock:02d}Z'
        self.notes.append({'id': ident, 'body': body, 'author': {'accountId': 'bot'},
                           'created': stamp, 'updated': stamp})
        if self.fail_after_create:
            self.fail_after_create = False
            raise OSError('ack lost')
        return ident
    def edit_comment(self, key, ident, body):
        next(c for c in self.notes if c['id'] == ident)['body'] = body
    def update_labels(self, key, add=(), remove=()):
        labels = self.task['fields']['labels']
        self.task['fields']['labels'] = [x for x in labels if x not in remove] + [x for x in add if x not in labels]
    def transition(self, key, status): self.task['fields']['status']['name'] = status


class FakeWorker:
    def __init__(self): self.calls = []; self.ask_first = False; self.ask_again = False; self.outside_scope = False
    def inspect(self, metadata): return 'exited'
    def run(self, cfg, run_id, attempt, phase, prompt, run_dir, on_spawn, on_tick):
        self.calls.append((phase, object()))
        on_spawn({'pid': 1})
        if phase == 'implementation':
            if self.ask_first:
                self.ask_first = False
                self.result = {'phase': 'questions', 'questions': [{'id': 'Q1', 'question': 'Which?',
                    'consequence': 'Changes behavior', 'recommendation': 'Option A'}], 'checkpoint': 'ready'}
                return {'exit_code': 0, 'result_path': 'unused'}
            if self.ask_again:
                self.ask_again = False
                self.result = {'phase': 'questions', 'questions': [{'id': 'Q1', 'question': 'Second choice?',
                    'consequence': 'Changes another behavior', 'recommendation': 'Option B'}], 'checkpoint': 'second'}
                return {'exit_code': 0, 'result_path': 'unused'}
            if self.outside_scope:
                (Path(cfg['project_dir']) / 'outside.txt').write_text('forbidden\n')
                subprocess.run(['git', '-C', cfg['project_dir'], 'add', 'outside.txt'], check=True)
                subprocess.run(['git', '-C', cfg['project_dir'], 'commit', '-m', 'outside'], check=True, capture_output=True)
                self.result = {'phase': 'implemented'}
                return {'exit_code': 0, 'result_path': 'unused'}
            path = Path(cfg['project_dir']) / 'apps/web/version.txt'
            path.write_text('version 1\n')
            subprocess.run(['git', '-C', cfg['project_dir'], 'add', 'apps/web/version.txt'], check=True)
            subprocess.run(['git', '-C', cfg['project_dir'], 'commit', '-m', 'implement'], check=True, capture_output=True)
        self.result = {'phase': 'result', 'candidate_commit': subprocess.check_output(
            ['git', '-C', cfg['project_dir'], 'rev-parse', 'HEAD'], text=True).strip(),
            'checks': [{'command': 'test', 'exit_code': 0}], 'issues': []}
        self.result['phase'] = 'implemented' if phase == 'implementation' else 'validated'
        return {'exit_code': 0, 'result_path': 'unused'}
    def load_result(self, path, run_id, attempt, phase): return self.result


class RuntimeEngineTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        root = Path(self.temp.name)
        self.repo = root / 'repo'; self.repo.mkdir()
        subprocess.run(['git', 'init', '-q', str(self.repo)], check=True)
        subprocess.run(['git', '-C', str(self.repo), 'config', 'user.name', 'Test'], check=True)
        subprocess.run(['git', '-C', str(self.repo), 'config', 'user.email', 'test@example.com'], check=True)
        (self.repo / 'apps/web').mkdir(parents=True); (self.repo / 'apps/web/version.txt').write_text('baseline\n')
        (self.repo / 'outside.txt').write_text('baseline outside\n')
        subprocess.run(['git', '-C', str(self.repo), 'add', '.'], check=True)
        subprocess.run(['git', '-C', str(self.repo), 'commit', '-qm', 'baseline'], check=True)
        self.baseline = subprocess.check_output(['git', '-C', str(self.repo), 'rev-parse', 'HEAD'], text=True).strip()
        self.cfg = copy.deepcopy(DEFAULTS)
        self.cfg.update(enabled=True, jira_base_url='https://jira.example', jira_project='SOW', task_type_id='3',
                        authorized_account_ids=['human'], bot_account_id='bot', project_dir=str(self.repo),
                        role_file=str(root / 'role.md'), state_dir=str(root / 'state'), allowed_paths=['apps/web'])
        self.cfg['statuses'] = {**self.cfg['statuses'], 'ready': 'Ready', 'in_progress': 'In Progress', 'blocked': 'Blocked'}
        Path(self.cfg['role_file']).write_text('role')
        self.jira = Jira(); self.store = Store(root / 'state/db.sqlite'); self.worker = FakeWorker()
        self.engine = Engine(self.cfg, self.store, self.jira, self.worker)

    def tearDown(self):
        self.store.close(); self.temp.cleanup()

    def authorize(self, action='start', **extra):
        command = {'action': action, 'issue': 'SOW-1', 'scope_digest': scope_digest(self.jira.task),
                   'rfc_id': 42, 'rfc_version': 1, 'baseline': self.baseline,
                   'paths': ['apps/web'], 'acceptance': ['version is 1']}
        command.update(extra)
        self.jira.add_comment('SOW-1', PREFIX + json.dumps(command))
        self.jira.notes[-1]['author'] = {'accountId': 'human'}

    def human_command(self, command, authorized=True):
        self.jira.add_comment('SOW-1', PREFIX + json.dumps(command))
        self.jira.notes[-1]['author'] = {'accountId': 'human' if authorized else 'stranger'}

    def test_end_to_end_validates_two_independent_phases_and_is_durable(self):
        self.authorize()
        self.assertEqual(self.engine.once(), 1)
        run = self.store.get('SOW-1')
        self.assertEqual(run['phase'], 'VALIDATED')
        self.assertEqual([phase for phase, _ in self.worker.calls], ['implementation', 'validation'])
        self.assertIsNot(self.worker.calls[0][1], self.worker.calls[1][1])
        self.assertEqual(sum('AI-FACTORY SUMMARY ' in c['body'] for c in self.jira.notes), 1)
        self.engine.once()
        self.assertEqual(len(self.worker.calls), 2)

    def test_edited_timestamp_is_not_authorization(self):
        self.authorize(); self.jira.notes[-1]['updated'] = 'later'
        self.engine.once()
        self.assertIsNone(self.store.get('SOW-1'))
        self.assertEqual(self.worker.calls, [])

    def test_stale_rfc_blocks_claim(self):
        self.authorize(); self.jira.rfc['version']['number'] = 2
        self.engine.once()
        self.assertIsNone(self.store.get('SOW-1'))

    def test_interrupted_implementation_requires_explicit_recovery(self):
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1'); run['phase'] = 'IMPLEMENTING'; run['worker_metadata'] = None
        self.store.save(run); self.worker.calls.clear()
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'RECOVERY')
        self.assertEqual(self.worker.calls, [])

    def test_lost_summary_ack_is_reconciled_without_duplicate(self):
        self.authorize(); self.jira.fail_after_create = True
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'RECOVERY')
        self.engine.once()
        self.assertEqual(sum('AI-FACTORY SUMMARY ' in c['body'] for c in self.jira.notes), 1)

    def test_questions_wait_for_complete_authorized_answers_then_resume_same_worktree(self):
        self.worker.ask_first = True
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        self.assertEqual(run['phase'], 'WAITING')
        self.assertEqual(run['waiting_mode'], 'resume')
        worktree = run['worktree']
        round_id = run['round']
        answer = {'action': 'answers', 'issue': 'SOW-1', 'scope_digest': run['scope_digest'],
                  'round': round_id, 'answers': {'Q1': 'Option A'}}
        self.human_command(answer, authorized=False)
        self.human_command({'action': 'resume', 'issue': 'SOW-1', 'scope_digest': run['scope_digest'],
                            'round': round_id, 'answer_ids': [self.jira.notes[-1]['id']]})
        self.jira.update_labels('SOW-1', add=['ai-ready'], remove=['ai-needs-decision'])
        self.jira.transition('SOW-1', 'Ready')
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'WAITING')
        self.human_command(answer)
        self.human_command({'action': 'resume', 'issue': 'SOW-1', 'scope_digest': run['scope_digest'],
                            'round': round_id, 'answer_ids': [self.jira.notes[-1]['id']]})
        self.jira.update_labels('SOW-1', add=['ai-ready'], remove=['ai-needs-decision'])
        self.jira.transition('SOW-1', 'Ready')
        self.engine.once()
        final = self.store.get('SOW-1')
        self.assertEqual(final['phase'], 'VALIDATED')
        self.assertEqual(final['accepted_answers'], {'Q1': 'Option A'})
        self.assertEqual(final['worktree'], worktree)
        self.assertEqual([p for p, _ in self.worker.calls], ['implementation', 'implementation', 'validation'])

    def test_subtask_is_not_claimed_and_out_of_scope_candidate_recovers(self):
        self.jira.task['fields']['issuetype']['subtask'] = True
        self.authorize(); self.engine.once()
        self.assertIsNone(self.store.get('SOW-1'))
        self.assertEqual(self.worker.calls, [])
        self.jira.task['fields']['issuetype']['subtask'] = False
        # Scope is immutable in the approval, so create a fresh issue scope/approval.
        self.jira.notes.clear(); self.authorize(); self.worker.outside_scope = True
        self.engine.once()
        run = self.store.get('SOW-1')
        self.assertEqual(run['phase'], 'RECOVERY')
        self.assertEqual([p for p, _ in self.worker.calls], ['implementation'])

    def test_cancel_preserves_worktree_artifacts(self):
        self.worker.ask_first = True
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        artifact = Path(run['worktree'])
        self.assertTrue(artifact.is_dir())
        cancel = Path(self.cfg['state_dir']) / 'cancel-requests' / 'SOW-1.json'
        cancel.parent.mkdir(parents=True, exist_ok=True); cancel.write_text('{}')
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'CANCELED')
        self.assertTrue(artifact.exists())

    def test_recorded_unknown_worker_cannot_be_abandoned_by_attestation(self):
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        run.update(phase='RECOVERY', worker_metadata={'pid': 123, 'identity': {'starttime': 'unknown'}})
        self.store.save(run)
        self.worker.inspect = lambda _: 'unknown'
        self.human_command({'action': 'recover', 'issue': 'SOW-1', 'run_id': run['run_id'],
                            'scope_digest': run['scope_digest'], 'decision': 'abandon',
                            'quiescence_confirmed': True, 'investigation': 'Human checked.'})
        self.jira.update_labels('SOW-1', add=['ai-ready'])
        self.jira.transition('SOW-1', 'Ready')
        cancel = Path(self.cfg['state_dir']) / 'cancel-requests/SOW-1.json'
        cancel.parent.mkdir(parents=True); cancel.write_text('{}')
        self.worker.calls.clear()
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'RECOVERY')
        self.assertEqual(self.worker.calls, [])

    def test_opt_in_publishing_pushes_exact_candidate_and_creates_one_draft(self):
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        subprocess.run(['git', '-C', str(self.repo), 'remote', 'add', 'origin',
                        'https://github.com/' + self.cfg['github_repo'] + '.git'], check=True)
        self.cfg['allow_push'] = True
        calls = []
        original = subprocess.check_output
        def output(command, **kwargs):
            if command[0] == 'gh':
                calls.append(command)
                if command[1:3] == ['repo', 'view']:
                    return json.dumps({'nameWithOwner': self.cfg['github_repo']})
                if command[1:3] == ['pr', 'list']:
                    return '[]'
                if command[1:3] == ['pr', 'create']:
                    return 'https://github.com/' + self.cfg['github_repo'] + '/pull/1'
                self.fail('Unexpected GitHub command')
            if 'push' in command:
                calls.append(command)
                return ''
            return original(command, **kwargs)
        with mock.patch('sower_factory.engine.subprocess.check_output', side_effect=output):
            self.engine.once()
            self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'REVIEW')
        pushes = [c for c in calls if 'push' in c]
        self.assertEqual(len(pushes), 1)
        self.assertEqual(pushes[0][-1], run['candidate_commit'] + ':refs/heads/' + run['branch'])
        creates = [c for c in calls if c[:3] == ['gh', 'pr', 'create']]
        self.assertEqual(len(creates), 1)
        self.assertIn('--draft', creates[0])

    def test_accepted_handoff_and_latest_answers_are_revalidated(self):
        self.worker.ask_first = True
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        answer = {'action': 'answers', 'issue': 'SOW-1', 'round': run['round'], 'answers': {'Q1': 'A'}}
        self.human_command(answer)
        self.human_command({'action': 'resume', 'issue': 'SOW-1', 'round': run['round'],
                            'scope_digest': run['scope_digest'], 'answer_ids': [self.jira.notes[-1]['id']]})
        self.jira.update_labels('SOW-1', add=['ai-ready'], remove=['ai-needs-decision'])
        self.jira.transition('SOW-1', 'Ready')
        self.engine.once()
        run = self.store.get('SOW-1')
        self.assertEqual(run['phase'], 'VALIDATED')
        handoff = next(c for c in self.jira.notes if c['id'] == run['decision_history'][0]['handoff_id'])
        handoff['updated'] = 'edited'
        with self.assertRaises(RuntimeError):
            self.engine._origin(run)
        handoff['updated'] = handoff['created']
        answer['answers'] = {'Q1': 'Conflicting B'}
        self.human_command(answer)
        with self.assertRaises(RuntimeError):
            self.engine._origin(run)

    def test_rename_from_outside_scope_is_rejected(self):
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        worktree = Path(run['worktree'])
        (worktree / 'outside.txt').rename(worktree / 'apps/web/moved.txt')
        subprocess.run(['git', '-C', str(worktree), 'add', '-A'], check=True)
        subprocess.run(['git', '-C', str(worktree), 'commit', '-m', 'move inside'], check=True, capture_output=True)
        run['candidate_commit'] = subprocess.check_output(['git', '-C', str(worktree), 'rev-parse', 'HEAD'], text=True).strip()
        run['phase'] = 'VALIDATED'; self.store.save(run)
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'RECOVERY')

    def test_waiting_round_recovers_missing_question_publication_reference(self):
        self.worker.ask_first = True
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        run.pop('question_comment_id')
        self.store.save(run)
        self.engine.once()
        self.assertIsNotNone(self.store.get('SOW-1').get('question_comment_id'))
        marker = 'AI-FACTORY QUESTIONS-' + run['round'] + ' ' + run['run_id'] + '\n'
        self.assertEqual(sum(c['body'].startswith(marker) for c in self.jira.notes), 1)
        self.assertEqual(len(self.worker.calls), 1)

    def test_validated_summary_intent_reconciles_without_worker_or_duplicate(self):
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        summary = next(c for c in self.jira.notes if c['body'].startswith('AI-FACTORY SUMMARY ' + run['run_id'] + '\n'))
        run['publications']['SUMMARY'] = {'body': summary['body'], 'id': None}
        self.store.save(run)
        self.worker.calls.clear()
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'VALIDATED')
        self.assertEqual(self.worker.calls, [])
        self.assertEqual(sum(c['body'].startswith('AI-FACTORY SUMMARY ' + run['run_id'] + '\n') for c in self.jira.notes), 1)

    def test_launch_intent_requires_investigated_quiescence_before_recovery(self):
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        run['phase'] = 'RECOVERY'; run['worker_metadata'] = None
        run['worker_launch_intent'] = True; run['quiescence_unverified'] = True
        self.store.save(run); self.worker.calls.clear()
        recover = {'action': 'recover', 'issue': 'SOW-1', 'scope_digest': run['scope_digest'],
                   'run_id': run['run_id'], 'decision': 'validate'}
        self.jira.update_labels('SOW-1', add=['ai-ready'], remove=['ai-needs-decision'])
        self.jira.transition('SOW-1', 'Ready')
        self.human_command(recover)
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'RECOVERY')
        self.assertEqual(self.worker.calls, [])
        recover.update(quiescence_confirmed=True, investigation='Verified no surviving process group.')
        self.jira.update_labels('SOW-1', add=['ai-ready'], remove=['ai-needs-decision'])
        self.jira.transition('SOW-1', 'Ready')
        self.human_command(recover)
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'VALIDATED')
        self.assertEqual([p for p, _ in self.worker.calls], ['validation'])

    def test_second_questions_round_publishes_distinct_comment(self):
        self.worker.ask_first = True
        self.worker.ask_again = True
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1'); first_round = run['round']
        self.human_command({'action': 'answers', 'issue': 'SOW-1', 'scope_digest': run['scope_digest'],
                            'round': first_round, 'answers': {'Q1': 'Option A'}})
        answer_id = self.jira.notes[-1]['id']
        self.human_command({'action': 'resume', 'issue': 'SOW-1', 'scope_digest': run['scope_digest'],
                            'round': first_round, 'answer_ids': [answer_id]})
        self.jira.update_labels('SOW-1', add=['ai-ready'], remove=['ai-needs-decision'])
        self.jira.transition('SOW-1', 'Ready')
        self.engine.once()
        run = self.store.get('SOW-1'); second_round = run['round']
        self.assertNotEqual(second_round, first_round)
        second_marker = 'AI-FACTORY QUESTIONS-' + second_round + ' ' + run['run_id'] + '\n'
        self.assertEqual(sum(c['body'].startswith(second_marker) for c in self.jira.notes), 1)
        self.assertNotEqual(run['question_comment_id'], next(c['id'] for c in self.jira.notes
                            if c['body'].startswith('AI-FACTORY QUESTIONS-' + first_round + ' ')))

    def test_pending_spawn_cancel_requires_recovery_and_does_not_launch(self):
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        run.update(phase='IMPLEMENTING', worker_metadata=None, worker_launch_intent=True,
                   quiescence_unverified=True)
        self.store.save(run); self.worker.calls.clear()
        cancel = Path(self.cfg['state_dir']) / 'cancel-requests' / 'SOW-1.json'
        cancel.parent.mkdir(parents=True, exist_ok=True); cancel.write_text('{}')
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'RECOVERY')
        self.assertEqual(self.worker.calls, [])

    def test_publication_failure_does_not_dispatch_another_ready_issue(self):
        self.authorize(); self.engine.once()
        run = self.store.get('SOW-1')
        summary = next(c for c in self.jira.notes if c['body'].startswith('AI-FACTORY SUMMARY ' + run['run_id'] + '\n'))
        run['publications']['SUMMARY'] = {'body': summary['body'] + ' altered', 'id': None}
        self.store.save(run)
        self.jira.extra_candidates = [{'key': 'SOW-2', 'fields': copy.deepcopy(self.jira.task['fields'])}]
        before_search = self.jira.search_count
        self.worker.calls.clear()
        self.engine.once()
        self.assertEqual(self.store.get('SOW-1')['phase'], 'RECOVERY')
        self.assertEqual(self.jira.search_count, before_search)
        self.assertEqual(self.worker.calls, [])


if __name__ == '__main__':
    unittest.main()
