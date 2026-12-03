import { test } from 'node:test';
import assert from 'node:assert/strict';
import { active, columns, currentPhase, stage } from './assets/board.mjs';

const run = phase => ({ status: 'running', phases: phase ? [phase] : [] });

test('pre-phase and each role', () => {
  assert.equal(stage(run()), 'starting');
  for (const [owner, expected] of Object.entries({ scout: 'planning', planner: 'planning', builder: 'building', reviewer: 'reviewing', documenter: 'documenting' })) {
    assert.equal(stage(run({ owner, kind: 'agent', name: 'prompt' })), expected);
  }
});

test('commands, git actions and builder retries use their actual owners', () => {
  for (const name of ['test', 'test_1', 'quality', 'quality_2']) assert.equal(stage(run({ owner: 'quality', kind: 'code', name })), 'verifying');
  for (const [name, expected] of Object.entries({ commit_plan: 'planning', commit_build: 'building', changes: 'documenting', commit_docs: 'documenting' })) {
    assert.equal(stage(run({ owner: 'git', kind: 'code', name })), expected);
  }
  for (const name of ['fix_1', 'revise_2']) assert.equal(stage(run({ owner: 'builder', name })), 'building');
  assert.equal(stage(run({ owner: 'git', kind: 'code', name: 'other' })), 'unknown');
});

test('latest running phase wins, otherwise latest recorded phase', () => {
  const phases = [{ owner: 'quality', status: 'failed' }, { owner: 'builder', status: 'running' }];
  assert.equal(stage({ status: 'running', phases }), 'building');
  assert.equal(currentPhase({ phases: [...phases, { owner: 'quality', status: 'pending' }] }), phases[1]);
  assert.equal(stage({ status: 'running', phases: phases.map(p => ({ ...p, status: 'accepted' })) }), 'building');
});

test('waiting for connection remains active in its lifecycle column', () => {
  assert.equal(active('waiting_for_connection'), true);
  assert.equal(active('running'), true);
  assert.equal(active('failed'), false);
  assert.equal(stage({ status: 'waiting_for_connection' }), 'starting');
  assert.equal(stage({ status: 'waiting_for_connection', phases: [{ owner: 'builder', status: 'running' }] }), 'building');
  assert.equal(stage({ status: 'running', phases: [{ owner: 'builder', status: 'running' }] }), 'building');
});

test('terminal status overrides phases; unknown data stays unclassified', () => {
  for (const status of ['failed', 'cancelled', 'interrupted']) assert.equal(stage({ status, phases: [{ owner: 'builder' }] }), 'attention');
  assert.equal(stage({ status: 'accepted', phases: [{ owner: 'builder' }] }), 'done');
  assert.equal(stage({ status: 'other', phases: [{ owner: 'builder' }] }), 'unknown');
  assert.equal(stage(run({ owner: 'other', kind: 'code', name: 'test' })), 'unknown');
  assert.equal(stage({ status: 'running' }), 'starting');
  assert.equal(stage(null), 'unknown');
  assert.equal(currentPhase({ phases: [null] }), null);
  assert.equal(new Set(columns.map(([key]) => key)).size, columns.length);
});
