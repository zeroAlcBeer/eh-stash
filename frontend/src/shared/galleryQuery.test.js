import test from 'node:test';
import assert from 'node:assert/strict';
import { buildGalleryRequestParams, panelSearch } from './galleryQuery.js';

const filters = {
  category: 'Manga',
  sort: 'rating',
  min_rating: 4.5,
  min_fav: 200,
  tags: ['language:chinese'],
  is_favorited: false,
};

test('Gallery keeps gid pagination and excludes page-local controls', () => {
  const params = buildGalleryRequestParams({ filters, page: 2, pageSize: 24 });
  assert.equal(params.sort, 'gid_desc');
  assert.equal(params.min_rating, undefined);
  assert.deepEqual(params.tags, ['language:chinese']);
  assert.equal(params.min_fav, 200);
});

test('For You keeps recommendation pagination and excludes page-local controls', () => {
  const params = buildGalleryRequestParams({
    filters,
    page: 1,
    pageSize: 24,
    recommendedOnly: true,
  });
  assert.equal(params.sort, 'recommended');
  assert.equal(params.min_rating, undefined);
  assert.equal(params.is_favorited, false);
});

test('Favorites keeps gid pagination while preserving its scope', () => {
  const params = buildGalleryRequestParams({
    filters: { ...filters, is_favorited: true },
    page: 1,
    pageSize: 24,
  });
  assert.equal(params.sort, 'gid_desc');
  assert.equal(params.is_favorited, true);
  assert.equal(params.min_rating, undefined);
});

test('panelSearch carries filters between panels but not sort or page', () => {
  const search = '?page=3&category=Manga&sort=rating&min_rating=4&min_fav=1000&tags=character%3Aa%2Cfemale%3Ab';
  const carried = new URLSearchParams(panelSearch('/', search));
  assert.deepEqual(Object.fromEntries(carried), {
    category: 'Manga',
    min_fav: '1000',
    min_rating: '4',
    tags: 'character:a,female:b',
  });
  assert.equal(panelSearch('/favorites', '?sort=posted_at&page=2'), '');
});

test('panelSearch carries nothing from pages outside the panels', () => {
  assert.equal(panelSearch('/gallery/123', '?tags=a'), '');
  assert.equal(panelSearch('/admin', '?tab=tasks'), '');
});
