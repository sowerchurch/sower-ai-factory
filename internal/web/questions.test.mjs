import test from 'node:test';
import assert from 'node:assert/strict';
import { questionCounts, answerFor } from './assets/questions.mjs';

test('old runs and question history counts', () => {
  assert.deepEqual(questionCounts(), { resolving: 0, needs_user: 0, answered: 0, cancelled: 0, expired: 0 });
  assert.deepEqual(questionCounts([{ status: 'resolving' }, { status: 'needs_user' }, { status: 'answered' }, { status: 'cancelled' }, { status: 'expired' }]), { resolving: 1, needs_user: 1, answered: 1, cancelled: 1, expired: 1 });
});

test('native form answers retain choices, custom values and drafts', () => {
  const fields = [{ key: 'q0', type: 'string', required: true }, { key: 'q1', type: 'multiselect', minItems: 1 }];
  const draft = { q0: { value: 'choice', custom: 'alternative', customSelected: true }, q1: { value: ['first'], custom: 'second' } };
  const before = structuredClone(draft);
  assert.deepEqual(answerFor(fields, draft), { answer: { q0: 'alternative', q1: ['first', 'second'] } });
  assert.deepEqual(draft, before);
  draft.q0.customSelected = false;
  assert.equal(answerFor(fields, draft).answer.q0, 'choice');
});

test('required and bounded fields reject invalid answers', () => {
  assert.ok(answerFor([{ key: 'q0', type: 'string', required: true }], {}).error);
  assert.ok(answerFor([{ key: 'q0', type: 'string', minLength: 3 }], { q0: { value: 'ab' } }).error);
  assert.ok(answerFor([{ key: 'q1', type: 'multiselect', required: true }], {}).error);
  assert.ok(answerFor([{ key: 'q1', type: 'multiselect', maxItems: 1 }], { q1: { value: ['a', 'b'] } }).error);
});
