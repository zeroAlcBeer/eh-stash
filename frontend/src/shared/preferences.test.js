import test from 'node:test';
import assert from 'node:assert/strict';
import { loadTagLanguage, saveTagLanguage } from './preferences.js';

function memoryStorage(initial = {}) {
  const data = { ...initial };
  return { getItem: (k) => (k in data ? data[k] : null), setItem: (k, v) => { data[k] = String(v); }, data };
}

test('tag language defaults to raw and round-trips', () => {
  const s = memoryStorage();
  assert.equal(loadTagLanguage(s), 'raw');
  saveTagLanguage('zh', s);
  assert.equal(loadTagLanguage(s), 'zh');
});

test('tag language picks up the old toolbar toggle and ignores junk', () => {
  assert.equal(loadTagLanguage(memoryStorage({ showTranslation: '1' })), 'zh');
  assert.equal(loadTagLanguage(memoryStorage({ tagLanguage: 'fr' })), 'raw');
});
