import json
import os
import signal
import stat
import time
import tempfile
import unittest
from pathlib import Path

from sower_factory import worker


class WorkerTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.profile = self.root / 'profile'
        self.profile.mkdir()
        self.cwd = self.root / 'project'
        self.cwd.mkdir()
        self.run_dir = self.root / 'run'
        self.script = self.root / 'fake-opencode'
        self.script.write_text('''#!/usr/bin/env python3
import json, os, sys, time
out = os.environ['TEST_RESULT']
print(json.dumps({'env': {k:os.environ.get(k) for k in ('XDG_CONFIG_HOME','OPENCODE_CONFIG_DIR','SOWER_FACTORY_GUARDRAILS','SOWER_COMPANION_HOME','SOWER_COMPANION_CONFIG','SOWER_COMPANION_BIN','JIRA_API_TOKEN','OPENCODE_CONFIG_ALT')}}), flush=True)
json.dump({'version':1,'run_id':os.environ['TEST_RUN'],'attempt':1,'phase':'implemented','checkpoint':'done'}, open(out,'w'))
time.sleep(.35)
''')
        self.script.chmod(self.script.stat().st_mode | stat.S_IXUSR)
        self.cfg = {'project_dir':str(self.cwd), 'profile_dir':str(self.profile),
                    'opencode_bin':str(self.script), 'implementation_agent':'orch',
                    'validator_agent':'oracle', 'auto_approve':False, 'max_runtime_seconds':5}

    def tearDown(self):
        self.tmp.cleanup()

    def test_spawn_environment_and_callbacks(self):
        spawned, ticks = [], []
        # The worker tells the fake process the unique result path via prompt is awkward;
        # use a wrapper executable that receives the exact output path from the prompt.
        original = self.script.read_text()
        self.script.write_text(original.replace("out = os.environ['TEST_RESULT']", "out = sys.argv[-1].split('Write the JSON at ',1)[1].split(';',1)[0]"))
        os.environ['TEST_RUN'] = 'run-a'
        try:
            md = worker.run(self.cfg, 'run-a', 1, 'implementation', 'task', self.run_dir,
                            on_spawn=spawned.append, on_tick=lambda: ticks.append(1) or True)
        finally:
            os.environ.pop('TEST_RUN', None)
        self.assertEqual(md['exit_code'], 0)
        self.assertEqual(len(spawned), 1)
        self.assertTrue(ticks)
        self.assertEqual(stat.S_IMODE(Path(md['log']).stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.run_dir.stat().st_mode), 0o700)
        result = worker.load_result(md['result_path'], 'run-a', 1, 'implementation')
        self.assertEqual(result['phase'], 'implemented')

    def test_result_phase_and_symlink_checks(self):
        p = self.root / 'answer.json'
        p.write_text(json.dumps({'version':1,'run_id':'r','attempt':2,'phase':'questions'}))
        self.assertEqual(worker.load_result(p, 'r', 2, 'validation')['phase'], 'questions')
        p.write_text(json.dumps({'version':1,'run_id':'r','attempt':2,'phase':'implemented'}))
        with self.assertRaises(ValueError):
            worker.load_result(p, 'r', 2, 'validation')
        link = self.root / 'link.json'; link.symlink_to(p)
        with self.assertRaises(ValueError): worker.load_result(link, 'r', 2, 'implementation')

    def test_inspect_unknown_metadata(self):
        self.assertEqual(worker.inspect({}), 'unknown')

    def test_leader_exit_with_live_group_child_is_not_success(self):
        self.script.write_text("#!/usr/bin/env python3\nimport subprocess, sys\nsubprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)'])\n")
        self.script.chmod(self.script.stat().st_mode | stat.S_IXUSR)
        spawned = []
        with self.assertRaisesRegex(RuntimeError, 'descendants remain'):
            worker.run(self.cfg, 'fork-run', 1, 'implementation', 'task', self.run_dir,
                       timeout=3, on_spawn=spawned.append)
        self.assertEqual(len(spawned), 1)
        group = spawned[0]['process_group']
        # Kill only the isolated group created by this test.
        if worker._group_active(group):
            os.killpg(group, signal.SIGKILL)
        deadline = time.monotonic() + 3
        while worker._group_active(group) and time.monotonic() < deadline:
            time.sleep(.02)
        self.assertFalse(worker._group_active(group))

    def test_callback_failure_cancels_launched_process(self):
        self.script.write_text("#!/usr/bin/env python3\nimport time\ntime.sleep(30)\n")
        self.script.chmod(self.script.stat().st_mode | stat.S_IXUSR)
        spawned = []
        def fail(metadata):
            spawned.append(metadata)
            raise RuntimeError('persistence callback failed')
        with self.assertRaisesRegex(RuntimeError, 'persistence callback failed'):
            worker.run(self.cfg, 'callback-run', 1, 'implementation', 'task', self.run_dir,
                       on_spawn=fail)
        self.assertEqual(len(spawned), 1)
        deadline = time.monotonic() + 3
        while worker.inspect(spawned[0]) != 'exited' and time.monotonic() < deadline:
            time.sleep(.02)
        self.assertEqual(worker.inspect(spawned[0]), 'exited')


if __name__ == '__main__':
    unittest.main()
