export function getGalleryBaseSort(recommendedOnly) {
  return recommendedOnly ? 'recommended' : 'gid_desc';
}

// Sorting and minimum-rating are deliberately page-local UI transforms.
// This builder is the boundary that prevents those controls from changing
// server pagination for Gallery, Favorites, or For You.
export function buildGalleryRequestParams({ filters, page, pageSize, recommendedOnly = false }) {
  const apiFilters = { ...filters };
  const { is_favorited: isFavorited, tags } = apiFilters;
  delete apiFilters.sort;
  delete apiFilters.min_rating;
  delete apiFilters.is_favorited;
  delete apiFilters.tags;

  const params = {
    page,
    page_size: pageSize,
    sort: getGalleryBaseSort(recommendedOnly),
    tags,
    ...apiFilters,
  };
  if (isFavorited) params.is_favorited = true;
  if (recommendedOnly) params.is_favorited = false;
  return params;
}

// Gallery, For You and Favorites are one list with different scopes, so
// switching between them keeps the filters. Sort and page stay behind:
// each panel has its own default sort, and a page number means nothing in
// another list. The URL stays the only home of this state.
export const PANEL_PATHS = ['/', '/recommended', '/favorites'];
const CARRIED_PARAMS = ['category', 'min_fav', 'min_rating', 'tags'];

export function panelSearch(pathname, search) {
  if (!PANEL_PATHS.includes(pathname)) return '';
  const from = new URLSearchParams(search);
  const to = new URLSearchParams();
  for (const key of CARRIED_PARAMS) {
    const value = from.get(key);
    if (value) to.set(key, value);
  }
  const query = to.toString();
  return query ? `?${query}` : '';
}
