import test from 'node:test';
import assert from 'node:assert/strict';
import { makeTranslator } from './useTagTranslation.js';

test('makeTranslator looks tags up per namespace', () => {
  const tr = makeTranslator({
    namespaces: { artist: '艺术家', character: '角色' },
    tags: { artist: { same: '作者名' }, character: { same: '角色名' } },
  });
  assert.equal(tr.tag('artist', 'same'), '作者名');
  assert.equal(tr.tag('character', 'same'), '角色名');
  assert.equal(tr.tag('parody', 'same'), null);
  assert.equal(tr.namespace('artist'), '艺术家');
  assert.equal(tr.namespace('unknown'), null);
});

test('makeTranslator returns null without data', () => {
  assert.equal(makeTranslator(null), null);
});
