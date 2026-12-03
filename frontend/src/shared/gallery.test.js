import test from 'node:test';
import assert from 'node:assert/strict';
import { FALLBACK_IMAGE, getThumbUrl, tagNamespaces } from './gallery.js';

test('getThumbUrl rewrites the cookie-gated ExHentai host to ehgt.org', () => {
  assert.equal(
    getThumbUrl('https://s.exhentai.org/w/02/705/32719-7hebmab1.webp'),
    'https://ehgt.org/w/02/705/32719-7hebmab1.webp',
  );
  assert.equal(
    getThumbUrl('https://s.exhentai.org/t/b4/b5/b4b504d1c830-1.jpg'),
    'https://ehgt.org/t/b4/b5/b4b504d1c830-1.jpg',
  );
});

test('getThumbUrl leaves other hosts unchanged and falls back when empty', () => {
  const other = 'https://example.hath.network/om/1/x.webp';
  assert.equal(getThumbUrl(other), other);
  assert.equal(getThumbUrl(null), FALLBACK_IMAGE);
  assert.equal(getThumbUrl(''), FALLBACK_IMAGE);
});

test('tagNamespaces puts known namespaces first and drops empty ones', () => {
  assert.deepEqual(
    tagNamespaces({ misc: ['x'], other: ['y'], female: ['solo'], artist: ['a'], male: [], cosplayer: ['c'] }),
    ['artist', 'female', 'misc', 'other', 'cosplayer'],
  );
  assert.deepEqual(tagNamespaces(null), []);
});
