import fcntl, json, os, subprocess, tempfile, time, unittest
from pathlib import Path
from unittest import mock
from sower_factory import cli
from sower_factory.config import load, validate

class RuntimeTests(unittest.TestCase):
    def synthetic_grant(self):
        return {'issue':'DEMO-12','authorized_account_id':'human-1','rfc':'RFC-DEMO',
                'version':'2','scope':'Synthetic fixture only','baseline':'a'*40,
                'refinement':'Agent derives exact files and tests within scope',
                'allowed_paths':['apps/api-v2'],'permissions':['push','create_pr','lifecycle'],
                'provenance':'Synthetic test operator directive',
                'workflow_guidance':{'pr':7,'path':'projects/demo/standards/policy.md',
                                     'revision':'b'*40,'consult':'docs_read pinned overlay'}}

    def test_operator_authorization_grant_is_validated_and_rejects_malformed_scope(self):
        from sower_factory import config
        grant=self.synthetic_grant()
        base=dict(config.DEFAULTS, enabled=True, auto_approve=True,
                  authorized_account_ids=['human-1'], allowed_paths=['apps/api-v2'],
                  project_dir=str(Path(__file__).parents[1]), operator_authorizations=[grant])
        config.validate(base, active=True)
        for bad in (dict(grant, baseline='HEAD'), dict(grant, permissions=['merge']),
                    dict(grant, workflow_guidance=dict(grant['workflow_guidance'], revision='HEAD')),
                    dict(grant, authorized_account_id='someone-else'),
                    dict(grant, allowed_paths=['apps/web'])):
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    config.validate(dict(base, operator_authorizations=[bad]))

    def setup_runtime(self, root, behavior, **overrides):
        project=root/'project'; project.mkdir(exist_ok=True)
        profile=root/'profile'; (profile/'opencode').mkdir(parents=True,exist_ok=True)
        (profile/'opencode/guardrails.txt').write_text('Test factory guardrails.')
        companion=profile/'companion'; home=companion/'home'; repo=home/'main'
        (repo/'org/standards').mkdir(parents=True); (repo/'projects/sowerchurch/sower-monorepo/standards').mkdir(parents=True)
        for name in cli.ORG_DOCS: (repo/name).write_text('verified policy')
        subprocess.run(['git','init','-q',str(repo)],check=True)
        subprocess.run(['git','-C',str(repo),'config','user.email','test@example.invalid'],check=True)
        subprocess.run(['git','-C',str(repo),'config','user.name','Test'],check=True)
        subprocess.run(['git','-C',str(repo),'add','.'],check=True)
        subprocess.run(['git','-C',str(repo),'commit','-qm','fixture'],check=True)
        subprocess.run(['git','-C',str(repo),'remote','add','origin',cli.ORG_REMOTE],check=True)
        (companion/'config.yaml').write_text('fixture')
        companion_bin=companion/'bin/companion'; companion_bin.parent.mkdir()
        # Explicit fake executable protocol used only by preflight tests.
        companion_bin.write_text('#!/usr/bin/env python3\nimport sys\nprint('+repr(cli.ORG_REMOTE)+') if sys.argv[-3:]==["config","get","remote"] else None\n')
        companion_bin.chmod(0o755)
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
            behavior='r=s.split("result_file=",1)[1].split()[0].rstrip(";"); rid=s.rsplit("run_id=",1)[1].split(";",1)[0]\nd={"version":1,"run_id":rid,"outcome":"idle","task":None,"checkpoint":"none"}\nopen(r,"w").write(json.dumps(d))\nprint(json.dumps({"type":"text","part":{"type":"text","text":json.dumps(d)}}))\n'
            grant=[self.synthetic_grant()]
            cfg,_,cap,state=self.setup_runtime(root,behavior,operator_authorizations=grant,
                authorized_account_ids=['human-1'])
            seed={'task_key':'PROJ-7','questions':[{'id':'q-2','link':'https://jira.invalid/browse/PROJ-7?focusedCommentId=42','status':'resolved','answer_evidence':'human reply 42 accepted','last_processed_reply_id':'42'}], 'summary_comment_id':'43'}
            state.mkdir(parents=True,exist_ok=True)
            context=state/'task-context.json'; context.write_text(json.dumps(seed))
            with mock.patch.dict(os.environ,{'CAPTURE':str(cap),'XDG_CONFIG_HOME':'/normal/user/config','JIRA_API_TOKEN':'secret'}):
                self.assertEqual(cli.main(['--config',str(cfg),'once']),0)
            data=json.loads(cap.read_text()); argv=data['argv']; env=data['env']
            self.assertEqual(env['XDG_CONFIG_HOME'],'/normal/user/config'); self.assertEqual(env['JIRA_API_TOKEN'],'secret')
            self.assertEqual(argv[1:6],['run','--standalone','--format','json','--agent'])
            self.assertIn(grant[0]['authorized_account_id'],argv[-1]); self.assertIn('checkpoint=',argv[-1]); self.assertIn('result_file=',argv[-1])
            self.assertIn('existing task-context.json',argv[-1])
            self.assertIn('unchanged\nwaiting publishes nothing',argv[-1])
            self.assertIn('Verified Companion source',argv[-1])
            self.assertIn('docs_read with its exact pr and path',argv[-1])
            self.assertIn('RFC-DEMO',argv[-1])
            context_payload=json.loads(argv[-1].split('Configuration/context:\n',1)[1].split('\nrun_id=',1)[0])
            self.assertEqual(context_payload['saved_context'],seed)
            self.assertEqual(context_payload['operator_authorizations'],grant)
            self.assertEqual(json.loads(context.read_text()),seed)
            runtime=json.loads(data['env']['OPENCODE_CONFIG_CONTENT'])
            self.assertIs(runtime['mcp']['servers']['companion']['disabled'],False)
            self.assertEqual(runtime['mcp']['servers']['companion']['command'][-1],'mcp')
            checkpoint=json.loads((state/'checkpoint.json').read_text())
            self.assertEqual(checkpoint['companion_source']['remote'],cli.ORG_REMOTE)
            self.assertEqual(checkpoint['companion_source']['documents'],list(cli.ORG_DOCS))

    def test_ordinary_approved_task_workflow_has_no_grant_requirement(self):
        self.assertIn('Process at most ONE Task of the configured project and task type',cli.PROMPT)
        self.assertIn('status ready, ai-ready and no unresolved ai-needs-decision',cli.PROMPT)
        self.assertIn('Verify explicit attributable',cli.PROMPT)
        self.assertNotIn('operator_authorizations grant',cli.PROMPT)
        self.assertIn('Without a matching grant, follow the ordinary approved Jira handoff workflow',
                      cli.OPERATOR_GRANT_INSTRUCTION)

    def test_factory_source_has_no_hardcoded_real_issue_or_operator_ids(self):
        root=Path(__file__).parents[1]
        for path in (root/'sower_factory').glob('*.py'):
            content=path.read_text()
            for identifier in ('SOW-506','10339','52592642','70121:2f1b417c'):
                self.assertNotIn(identifier,content)

    def test_inline_companion_override_preserves_other_config_and_environment(self):
        source={'executable':'/isolated/companion','home':'/isolated/home','config':'/isolated/config.yaml'}
        env={'HOME':'/personal','XDG_CONFIG_HOME':'/personal/config','OPENCODE_CONFIG_CONTENT':json.dumps({
            'model':'keep','mcp':{'servers':{'other':{'type':'remote'},'companion':{'disabled':True}}}})}
        merged=cli.opencode_env(env,source)
        obj=json.loads(merged['OPENCODE_CONFIG_CONTENT'])
        self.assertEqual(obj['model'],'keep'); self.assertEqual(obj['mcp']['servers']['other'],{'type':'remote'})
        self.assertEqual(obj['mcp']['servers']['companion'],{'type':'local','disabled':False,'command':['/isolated/companion','--home','/isolated/home','--config','/isolated/config.yaml','mcp']})
        self.assertEqual(merged['HOME'],env['HOME']); self.assertEqual(merged['XDG_CONFIG_HOME'],env['XDG_CONFIG_HOME'])

    def test_companion_preflight_failures_precede_checkpoint_and_model(self):
        for failure in ('remote','pull','docs'):
            with self.subTest(failure=failure), tempfile.TemporaryDirectory() as d:
                root=Path(d); cfg,exe,cap,state=self.setup_runtime(root,'pass\n')
                profile=root/'profile'; repo=profile/'companion/home/main'
                if failure=='remote':
                    subprocess.run(['git','-C',str(repo),'remote','set-url','origin','https://wrong.invalid/repo.git'],check=True)
                elif failure=='docs':
                    (repo/cli.ORG_DOCS[0]).unlink()
                else:
                    binary=profile/'companion/bin/companion'
                    binary.write_text('#!/usr/bin/env python3\nimport sys\n'+
                        'print('+repr(cli.ORG_REMOTE)+') if sys.argv[-3:]==["config","get","remote"] else sys.exit(9) if sys.argv[-1]=="pull" else None\n')
                    binary.chmod(0o755)
                with mock.patch.dict(os.environ,{'CAPTURE':str(cap)}):
                    self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
                self.assertFalse(cap.exists()); self.assertFalse((state/'checkpoint.json').exists())

    def test_companion_timeout_fails_before_checkpoint_or_model(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,cap,state=self.setup_runtime(root,'pass\n')
            binary=root/'profile/companion/bin/companion'
            binary.write_text('#!/usr/bin/env python3\nimport sys,time\nif sys.argv[-3:]==["config","get","remote"]: time.sleep(5)\n')
            binary.chmod(0o755)
            with mock.patch.object(cli,'COMPANION_TIMEOUT',0.01), mock.patch.dict(os.environ,{'CAPTURE':str(cap)}):
                self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertFalse(cap.exists()); self.assertFalse((state/'checkpoint.json').exists())

    def test_opencode_inline_config_invalid_shapes_fail_closed(self):
        for raw in ('not json','[]','{"mcp":[]}','{"mcp":{"servers":[]}}','{"mcp":{"servers":{"companion":true}}}'):
            with self.subTest(raw=raw), self.assertRaises(ValueError):
                cli.opencode_env({'OPENCODE_CONFIG_CONTENT':raw},{'executable':'x','home':'h','config':'c'})

    def test_missing_result_marks_recovery(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,_,state=self.setup_runtime(root,'pass\n')
            self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertEqual(json.loads((state/'checkpoint.json').read_text())['state'],'recovery_required')

    def test_result_file_with_only_prose_final_is_rejected(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            behavior='''r=s.split("result_file=",1)[1].split()[0].rstrip(";"); rid=s.rsplit("run_id=",1)[1].split(";",1)[0]
open(r,"w").write(json.dumps({"version":1,"run_id":rid,"outcome":"idle","task":None,"checkpoint":"file only"}))
print(json.dumps({"type":"text","part":{"type":"text","text":"completed successfully"}}))
'''
            cfg,_,_,state=self.setup_runtime(root,behavior)
            self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertEqual(json.loads((state/'checkpoint.json').read_text())['state'],'recovery_required')

    def test_malformed_result_marks_recovery(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); behavior='r=s.split("result_file=",1)[1].split()[0].rstrip(";"); open(r,"w").write("{")\n'
            cfg,_,_,state=self.setup_runtime(root,behavior)
            self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertEqual(json.loads((state/'checkpoint.json').read_text())['state'],'recovery_required')

    def test_foreground_child_and_final_only_result(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            behavior='''rid=s.rsplit("run_id=",1)[1].split(";",1)[0]
events=[{"type":"tool_use","part":{"type":"tool","tool":"task","state":{"status":"completed","input":{"background":False},"metadata":{"sessionId":"child-1"}}}}, {"type":"text","part":{"type":"text","text":json.dumps({"version":1,"run_id":rid,"outcome":"waiting","task":None,"checkpoint":"child done"})}}]
print("\\n".join(json.dumps(e) for e in events))
'''
            cfg,_,_,state=self.setup_runtime(root,behavior)
            self.assertEqual(cli.main(['--config',str(cfg),'once']),0)
            cp=json.loads((state/'checkpoint.json').read_text())
            self.assertEqual(cp['child_sessions'],['child-1'])
            self.assertTrue(list(state.glob('*.result.json'))[0].exists())

    def test_background_child_rejected_even_with_result_file(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            behavior='''r=s.split("result_file=",1)[1].split()[0].rstrip(";"); rid=s.rsplit("run_id=",1)[1].split(";",1)[0]
open(r,"w").write(json.dumps({"version":1,"run_id":rid,"outcome":"idle","task":None,"checkpoint":"queue empty"}))
open(r[:-12]+".log","a").write(json.dumps({"type":"tool_use","part":{"type":"tool","tool":"task","state":{"status":"completed","input":{"background":True}}}})+"\\n")
'''
            cfg,_,_,state=self.setup_runtime(root,behavior)
            self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertEqual(json.loads((state/'checkpoint.json').read_text())['state'],'recovery_required')

    def test_final_result_and_delegation_fail_closed_cases(self):
        cases = {
            'prose': ('queue empty', None, None),
            'malformed': ('{"version":', None, None),
            'wrong_run': ('{"version":1,"run_id":"wrong","outcome":"idle","task":null,"checkpoint":"x"}', None, None),
            'conflict': (None, {'type':'tool_use','part':{'type':'tool','tool':'task','state':{'status':'completed','input':{'background':False}}}}, 'conflict'),
            'incomplete_child': (None, {'type':'tool_use','part':{'type':'tool','tool':'task','state':{'status':'running','input':{'background':False},'metadata':{'sessionId':'child-x'}}}}, 'child'),
            'missing_background': (None, {'type':'tool_use','part':{'type':'tool','tool':'task','state':{'status':'completed','input':{},'metadata':{'sessionId':'child-x'}}}}, 'child'),
        }
        for name, (final, child_event, mode) in cases.items():
            with self.subTest(name=name), tempfile.TemporaryDirectory() as d:
                root=Path(d)
                behavior='''rid=s.rsplit("run_id=",1)[1].split(";",1)[0]
r=s.split("result_file=",1)[1].split()[0].rstrip(";")
valid={"version":1,"run_id":rid,"outcome":"idle","task":None,"checkpoint":"ok"}
'''
                if mode == 'conflict':
                    behavior += 'open(r,"w").write(json.dumps(valid))\n'
                elif child_event is None:
                    behavior += 'pass\n'
                events=[]
                if child_event:
                    events.append(child_event)
                if final is not None:
                    events.append({'type':'text','part':{'type':'text','text':final}})
                elif mode == 'conflict':
                    events.append({'type':'text','part':{'type':'text','text':json.dumps({'version':1,'run_id':'different','outcome':'idle','task':None,'checkpoint':'x'})}})
                if events:
                    behavior += 'print("\\n".join('+repr([json.dumps(e) for e in events])+'))\n'
                cfg,_,_,state=self.setup_runtime(root,behavior)
                self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
                checkpoint=json.loads((state/'checkpoint.json').read_text())
                self.assertEqual(checkpoint['state'],'recovery_required')
                if mode == 'child':
                    self.assertEqual(checkpoint['child_sessions'],['child-x'])

    def test_conflicting_final_text_results_are_ambiguous(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            behavior='''rid=s.rsplit("run_id=",1)[1].split(";",1)[0]
base={"version":1,"run_id":rid,"outcome":"idle","task":None,"checkpoint":"x"}
for value in (base,dict(base,outcome="waiting")):
 print(json.dumps({"type":"text","part":{"type":"text","text":json.dumps(value)}}))
'''
            cfg,_,_,state=self.setup_runtime(root,behavior)
            self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            self.assertEqual(json.loads((state/'checkpoint.json').read_text())['state'],'recovery_required')

    def test_captured_opencode_nested_child_metadata_is_preserved_and_not_assumed_complete(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            event={'type':'tool_use','part':{'type':'tool','tool':'subagent','state':{
                'status':'completed','input':{'agent':'worker','description':'work','prompt':'sanitized'},
                'metadata':{'metadata':{'sessionID':'ses_fixture','status':'running','truncated':False},
                            'content':'omitted','providerCall':'omitted','providerResult':'omitted','rawInput':'omitted'}}}}
            behavior='''rid=s.rsplit("run_id=",1)[1].split(";",1)[0]
print(json.dumps(EVENT))
'''.replace('EVENT',repr(event))
            cfg,_,_,state=self.setup_runtime(root,behavior)
            self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            checkpoint=json.loads((state/'checkpoint.json').read_text())
            self.assertEqual(checkpoint['state'],'recovery_required')
            self.assertEqual(checkpoint['child_sessions'],['ses_fixture'])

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

    def test_cancel_request_is_bound_to_observed_run_and_reconciled_when_stale(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            behavior='rid=s.rsplit("run_id=",1)[1].split(";",1)[0]\nd={"version":1,"run_id":rid,"outcome":"idle","task":None,"checkpoint":"ok"}\nprint(json.dumps({"type":"text","part":{"type":"text","text":json.dumps(d)}}))\n'
            cfg,_,_,state=self.setup_runtime(root,behavior)
            state.mkdir(); cp=state/'checkpoint.json'
            cp.write_text(json.dumps({'state':'running','run_id':'old-run'}))
            original_save=cli.save
            def interleaved_save(path, data):
                if Path(path).name == 'cancel-request-old-run.json':
                    completed={'state':'idle','run_id':'old-run','result':{'task':'SOW-1'}}
                    cli.Checkpoints(state).save(completed)
                    original_save(cp, completed)
                original_save(path,data)
            with mock.patch.object(cli,'save',side_effect=interleaved_save):
                self.assertEqual(cli.main(['--config',str(cfg),'cancel','SOW-1']),0)
            self.assertEqual(json.loads((state/'cancel-request-old-run.json').read_text())['run_id'],'old-run')
            # Completion won the race; stale cancellation is reconciled without recovery.
            self.assertEqual(cli.main(['--config',str(cfg),'once']),0)
            self.assertNotEqual(json.loads(cp.read_text())['run_id'],'old-run')
            self.assertFalse((state/'cancel-request-old-run.json').exists())

    def test_current_run_cancel_is_tagged_and_issue_mismatch_rejected(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,_,state=self.setup_runtime(root,'')
            state.mkdir(); (state/'checkpoint.json').write_text(json.dumps(
                {'state':'running','run_id':'active-run','result':{'task':'SOW-2'}}))
            self.assertEqual(cli.main(['--config',str(cfg),'cancel','SOW-1']),2)
            self.assertFalse((state/'cancel-request-active-run.json').exists())
            self.assertEqual(cli.main(['--config',str(cfg),'cancel','SOW-2']),0)
            self.assertEqual(json.loads((state/'cancel-request-active-run.json').read_text())['run_id'],'active-run')

    def test_per_run_cancellation_survives_delayed_old_request_and_reconcile(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d)
            cli.save(cli.cancel_path(state,'run-B'),{'run_id':'run-B','issue':'SOW-2'})
            # Late writer from A has its own file; reconciling A cannot unlink B.
            cli.save(cli.cancel_path(state,'run-A'),{'run_id':'run-A','issue':'SOW-1'})
            cli.reconcile_cancel(state,{'state':'idle','run_id':'run-A'})
            self.assertTrue(cli.cancel_path(state,'run-B').exists())
            self.assertTrue(cli.cancellation_pending(state,'run-B'))

    def test_legacy_unbound_cancel_is_reconciled_safely(self):
        with tempfile.TemporaryDirectory() as d:
            state=Path(d); legacy=state/'cancel-request.json'
            cli.save(legacy,{'issue':'SOW-1','requested':1})
            self.assertTrue(cli.cancellation_pending(state,'run-A'))
            cli.reconcile_cancel(state,{'state':'idle','run_id':'run-A'})
            self.assertFalse(legacy.exists())

    def test_recover_legacy_checkpoint_without_run_id(self):
        with tempfile.TemporaryDirectory() as d:
            cfg,_,_,state=self.setup_runtime(Path(d),'')
            state.mkdir()
            cli.save(state/'checkpoint.json',{'state':'recovery_required'})
            self.assertEqual(cli.main(['--config',str(cfg),'recover','--reason','worker and artifacts investigated']),0)
            self.assertEqual(cli.read(state/'checkpoint.json')['state'],'recovered')

    def test_terminate_kills_surviving_group_child_when_leader_exits(self):
        read_fd,write_fd=os.pipe()
        script = ('import os,signal,time,sys\n'
                  'if os.fork()==0:\n signal.signal(signal.SIGTERM,signal.SIG_IGN); os.write(int(sys.argv[1]),b"R"); time.sleep(30); os._exit(0)\n'
                  'signal.signal(signal.SIGTERM,lambda *_: os._exit(0))\n'
                  'print("ready",flush=True); time.sleep(30)\n')
        proc=subprocess.Popen([os.sys.executable,'-c',script,str(write_fd)],start_new_session=True,
                              stdout=subprocess.PIPE,text=True,pass_fds=(write_fd,))
        os.close(write_fd)
        try:
            self.assertEqual(os.read(read_fd,1),b'R')
            identity=cli.process(proc.pid)
            cli.terminate(proc,identity)
            deadline=time.monotonic()+2
            while not cli.quiescent(identity) and time.monotonic()<deadline:
                time.sleep(.02)
            self.assertTrue(cli.quiescent(identity))
        finally:
            if 'identity' in locals():
                if cli.group_members(identity):
                    os.killpg(identity['group'],cli.signal.SIGKILL)
                if proc.poll() is None: cli.terminate(proc,identity)
            if proc.stdout: proc.stdout.close()
            os.close(read_fd)

    def test_terminate_kills_child_after_leader_already_exited(self):
        read_fd,write_fd=os.pipe()
        script=('import os,signal,time,sys\n'
                'if os.fork()==0:\n signal.signal(signal.SIGTERM,signal.SIG_IGN); os.write(int(sys.argv[1]),b"R"); time.sleep(30); os._exit(0)\n'
                'os._exit(0)\n')
        proc=subprocess.Popen([os.sys.executable,'-c',script,str(write_fd)],start_new_session=True,pass_fds=(write_fd,))
        os.close(write_fd)
        identity=None
        try:
            self.assertEqual(os.read(read_fd,1),b'R')
            identity=cli.process(proc.pid)
            proc.wait(timeout=2)
            cli.terminate(proc,identity)
            deadline=time.monotonic()+2
            while not cli.quiescent(identity) and time.monotonic()<deadline: time.sleep(.02)
            self.assertTrue(cli.quiescent(identity))
        finally:
            if identity and cli.group_members(identity): os.killpg(identity['group'],cli.signal.SIGKILL)
            os.close(read_fd)

    def test_terminate_tolerates_group_vanishing_between_scan_and_signal(self):
        identity={'pid':12345,'start':'start','group':22,'session':22,'boot':'boot'}
        member=dict(identity,state='S')
        class FakeProc:
            pid=12345
            returncode=0
            def wait(self,timeout=None): return 0
            def poll(self): return 0
        with mock.patch.object(cli,'process',return_value=identity), \
             mock.patch.object(cli,'group_members',side_effect=[[member],[],[]]), \
             mock.patch.object(cli.os,'killpg',side_effect=ProcessLookupError):
            cli.terminate(FakeProc(),identity)

    def test_cleanup_exception_still_records_recovery_checkpoint(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d); cfg,_,_,state=self.setup_runtime(root,'pass\n')
            with mock.patch.object(cli,'terminate',side_effect=OSError('injected cleanup failure')):
                self.assertEqual(cli.main(['--config',str(cfg),'once']),2)
            checkpoint=json.loads((state/'checkpoint.json').read_text())
            self.assertEqual(checkpoint['state'],'recovery_required')
            self.assertIn('process cleanup uncertain',checkpoint['reason'])

    def test_terminate_does_not_signal_unverified_group_or_identity(self):
        class FakeProc:
            pid=12345
            def wait(self,timeout=None): return 0
        current={'pid':12345,'start':'expected','group':10,'session':10,'boot':'boot'}
        for key,wrong in (('start','other'),('group',11),('session',11),('boot','other')):
            with self.subTest(key=key), mock.patch.object(cli,'process',return_value=current), \
                 mock.patch.object(cli,'group_members',return_value=[current]), mock.patch.object(cli.os,'killpg') as kill:
                cli.terminate(FakeProc(),dict(current,**{key:wrong}))
                kill.assert_not_called()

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
