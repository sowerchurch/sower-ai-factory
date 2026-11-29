import fcntl, json, os, tempfile, time, unittest
from pathlib import Path
from unittest import mock
from sower_factory import cli
from sower_factory.config import load, validate

class RuntimeTests(unittest.TestCase):
    def setup_runtime(self, root, behavior, **overrides):
        project=root/'project'; project.mkdir(exist_ok=True)
        profile=root/'profile'; (profile/'opencode').mkdir(parents=True,exist_ok=True)
        (profile/'opencode/guardrails.txt').write_text('Test factory guardrails.')
        exe=root/'opencode'; capture=root/'capture.json'
        code='#!/usr/bin/env python3\nimport json,os,sys,time\na=sys.argv; s=a[-1]; cap=os.environ.get("CAPTURE")\n'
        code+='open(cap,"w").write(json.dumps({"argv":a,"env":dict(os.environ)})) if cap else None\n'+behavior
        exe.write_text(code); exe.chmod(0o755)
        values={'enabled':True,'auto_approve':True,'authorized_account_ids':['human-1'],
                'project_dir':str(project),'state_dir':str(root/'state'),'profile_dir':str(profile),
                'opencode_bin':str(exe),'max_runtime_seconds':1}
        values.update(overrides)
        cfg=root/'runtime.json'; cfg.write_text(json.dumps(values))
        return cfg,exe,capture,root/'state'

    def test_legacy_config_migrates_without_bot_credentials(self):
        with tempfile.TemporaryDirectory() as d:
            p=Path(d)/'factory/runtime.json'; p.parent.mkdir()
            p.write_text(json.dumps({'version':1,'bot_account_id':'x','task_type_id':'','jira_email':'bad'}))
            c=load(p); validate(c)
            self.assertFalse(c['enabled']); self.assertEqual(c['task_type_id'],'10003')
            self.assertNotIn('bot_account_id',c)

    def test_dispatch_preserves_normal_xdg_and_supplies_launch_context(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            behavior='r=s.split("result_file=",1)[1].split()[0].rstrip(";"); rid=s.rsplit("run_id=",1)[1].split(";",1)[0]\nopen(r,"w").write(json.dumps({"version":1,"run_id":rid,"outcome":"idle","task":None,"checkpoint":"none"}))\n'
            cfg,_,cap,_=self.setup_runtime(root,behavior)
            with mock.patch.dict(os.environ,{'CAPTURE':str(cap),'XDG_CONFIG_HOME':'/normal/user/config','JIRA_API_TOKEN':'secret'}):
                self.assertEqual(cli.main(['--config',str(cfg),'once']),0)
            data=json.loads(cap.read_text()); argv=data['argv']; env=data['env']
            self.assertEqual(env['XDG_CONFIG_HOME'],'/normal/user/config'); self.assertEqual(env['JIRA_API_TOKEN'],'secret')
            self.assertEqual(argv[1:6],['run','--standalone','--format','json','--agent'])
            self.assertIn('human-1',argv[-1]); self.assertIn('checkpoint=',argv[-1]); self.assertIn('result_file=',argv[-1])

    def test_missing_result_marks_recovery(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,_,state=self.setup_runtime(root,'pass\n')
            self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertEqual(json.loads((state/'checkpoint.json').read_text())['state'],'recovery_required')

    def test_malformed_result_marks_recovery(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); behavior='r=s.split("result_file=",1)[1].split()[0].rstrip(";"); open(r,"w").write("{")\n'
            cfg,_,_,state=self.setup_runtime(root,behavior)
            self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertEqual(json.loads((state/'checkpoint.json').read_text())['state'],'recovery_required')

    def test_running_checkpoint_blocks_restart_before_subprocess(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,cap,state=self.setup_runtime(root,'raise SystemExit(88)\n')
            state.mkdir(); (state/'checkpoint.json').write_text(json.dumps({'state':'running','run_id':'old','pid':999999}))
            with mock.patch.dict(os.environ,{'CAPTURE':str(cap)}): self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertFalse(cap.exists())

    def test_recover_obeys_dispatcher_lock(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,_,state=self.setup_runtime(root,'')
            state.mkdir(); cp=state/'checkpoint.json'; cp.write_text(json.dumps({'state':'recovery_required','pid':999999}))
            fd=os.open(state/'dispatcher.lock',os.O_CREAT|os.O_RDWR,0o600); fcntl.flock(fd,fcntl.LOCK_EX|fcntl.LOCK_NB)
            try:
                self.assertEqual(cli.main(['--config',str(cfg),'recover','--reason','investigated']),2)
                self.assertEqual(json.loads(cp.read_text())['state'],'recovery_required')
            finally: os.close(fd)

    def test_recover_refuses_live_pid_without_killpg(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,_,state=self.setup_runtime(root,'')
            state.mkdir(); cp=state/'checkpoint.json'; cp.write_text(json.dumps({'state':'recovery_required','pid':os.getpid(),'pgid':os.getpgrp()}))
            with mock.patch('sower_factory.cli.os.killpg') as kill:
                self.assertEqual(cli.main(['--config',str(cfg),'recover','--reason','investigated']),2)
                kill.assert_not_called()
            self.assertEqual(json.loads(cp.read_text())['state'],'recovery_required')

    def test_timeout_child_ignoring_term_is_bounded(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); behavior='import signal\nsignal.signal(signal.SIGTERM,signal.SIG_IGN)\ntime.sleep(20)\n'
            cfg,_,_,state=self.setup_runtime(root,behavior,max_runtime_seconds=1)
            started=time.monotonic(); result=cli.main(['--config',str(cfg),'once']); elapsed=time.monotonic()-started
            self.assertEqual(result,2); self.assertLess(elapsed,5)
            self.assertIn(json.loads((state/'checkpoint.json').read_text())['state'],('running','recovery_required'))

    def test_active_requires_allowlist_but_same_account_is_allowed_bot_ignored(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); project=root/'project'; project.mkdir(); c=load(root/'missing.json')
            c.update(enabled=True,auto_approve=True,project_dir=str(project),authorized_account_ids=[])
            with self.assertRaises(ValueError): validate(c,active=True)
            c['authorized_account_ids']=['human']; c['bot_account_id']='human'; validate(c,active=True)

    def test_symlink_config_rejected(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); target=root/'target'; target.write_text('{}'); link=root/'link'; link.symlink_to(target)
            with self.assertRaises((ValueError,OSError)): load(link)

    def test_idle_cancellation_does_not_wedge_future_invocation(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,_,state=self.setup_runtime(root,'pass\n')
            self.assertEqual(cli.main(['--config',str(cfg),'cancel','SOW-1']),0)
            self.assertFalse((state/'cancel-request.json').exists())

    def test_legacy_pending_publication_blocks_new_dispatch(self):
        import sqlite3
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,cap,state=self.setup_runtime(root,'pass\n')
            state.mkdir()
            with sqlite3.connect(state/'runs.sqlite3') as db:
                db.execute('create table runs(payload text)')
                db.execute('insert into runs values (?)', (json.dumps({'phase':'VALIDATED','issue_key':'SOW-1'}),))
            with mock.patch.dict(os.environ,{'CAPTURE':str(cap)}):
                self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertFalse(cap.exists())

if __name__=='__main__': unittest.main()
