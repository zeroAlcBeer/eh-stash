import { useState, useCallback, useRef, useEffect, useMemo, useReducer } from 'react';
import { useQuery, keepPreviousData } from '@tanstack/react-query';
import { useSearchParams } from 'react-router-dom';
import { LayoutGrid, LayoutList, ChevronFirst, ChevronLast, ChevronLeft, ChevronRight, Loader2, AlertCircle, Heart, Star, MessageCircle, Calendar, ChevronDown, Languages, Sparkles } from 'lucide-react';
import { fetchGalleries } from '../api';
import GalleryCard from '../components/GalleryCard';
import FilterPanel from '../components/FilterPanel';
import GroupModal from '../components/GroupModal';
import { useTagTranslation } from '../hooks/useTagTranslation';
import { t } from '../shared/i18n';
import { buildGalleryRequestParams, getGalleryBaseSort } from '../shared/galleryQuery';

const PAGE_SIZE = 100;

const SORT_OPTIONS = [
  { value: 'fav_count', i18n: 'sort.fav', Icon: Heart },
  { value: 'rating', i18n: 'sort.rating', Icon: Star },
  { value: 'comment_count', i18n: 'sort.comments', Icon: MessageCircle },
  { value: 'posted_at', i18n: 'sort.date', Icon: Calendar },
];

const RATING_CYCLE = [0, 3.5, 4, 4.5];

// Product contract: Gallery sorting and minimum-rating filtering apply only
// to the items already loaded on the current page. Do not pass either value
// to the API. Pagination keeps its base order: gid for Gallery/Favorites and
// recommendation rank for For You.
const SORT_FNS = {
  fav_count: (a, b) => (b.fav_count ?? 0) - (a.fav_count ?? 0),
  rating: (a, b) => (b.rating ?? 0) - (a.rating ?? 0),
  comment_count: (a, b) => (b.comment_count ?? 0) - (a.comment_count ?? 0),
  posted_at: (a, b) => new Date(b.posted_at ?? 0) - new Date(a.posted_at ?? 0),
};

function getInitialViewMode() {
  try { return localStorage.getItem('viewMode') || 'grid'; } catch { return 'grid'; }
}

// Display preferences (not filters) persist across panels and sessions.
function getInitialShowTranslation() {
  try { return localStorage.getItem('showTranslation') === '1'; } catch { return false; }
}

// ─── URL ↔ State helpers ──────────────────────────────────────────────────────

function filtersFromParams(params, defaults) {
  return {
    category: params.get('category') || '',
    sort: params.get('sort') || defaults.sort,
    min_rating: Number(params.get('min_rating')) || 0,
    min_fav: Number(params.get('min_fav')) || 0,
    tags: params.get('tags') ? params.get('tags').split(',').filter(Boolean) : [],
    is_favorited: defaults.is_favorited,
  };
}

function filtersToParams(filters, page) {
  const p = new URLSearchParams();
  if (page > 1) p.set('page', String(page));
  if (filters.category) p.set('category', filters.category);
  if (filters.sort && filters.sort !== 'fav_count') p.set('sort', filters.sort);
  if (filters.min_rating > 0) p.set('min_rating', String(filters.min_rating));
  if (filters.min_fav > 0) p.set('min_fav', String(filters.min_fav));
  if (filters.tags?.length) p.set('tags', filters.tags.join(','));
  return p;
}

// ─── Sort Dropdown ────────────────────────────────────────────────────────────

function SortDropdown({ value, onChange }) {
  const [open, setOpen] = useState(false);
  const ref = useRef(null);
  const current = SORT_OPTIONS.find((o) => o.value === value) ?? SORT_OPTIONS[0];
  const currentLabel = t(current.i18n);

  useEffect(() => {
    if (!open) return;
    const handler = (e) => { if (!ref.current?.contains(e.target)) setOpen(false); };
    document.addEventListener('mousedown', handler);
    return () => document.removeEventListener('mousedown', handler);
  }, [open]);

  return (
    <div className="relative" ref={ref}>
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
        aria-haspopup="listbox"
        aria-label={t('sort.label', { label: currentLabel })}
        className="flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg text-xs text-gray-400 hover:text-white hover:bg-white/10 transition-all border border-white/10"
      >
        <current.Icon size={13} />
        {currentLabel}
        <ChevronDown size={11} className="text-gray-600" />
      </button>
      {open && (
        <div aria-label={t('sort.menu')} className="absolute right-0 top-full mt-1 w-32 rounded-lg bg-zinc-900 border border-white/10 shadow-xl z-50 overflow-hidden">
          {SORT_OPTIONS.map((o) => (
            <button
              key={o.value}
              type="button"
              aria-pressed={o.value === value}
              onClick={() => { onChange(o.value); setOpen(false); }}
              className={`w-full flex items-center gap-2 px-3 py-2 text-xs transition-colors ${o.value === value ? 'text-white bg-white/10' : 'text-gray-400 hover:text-white hover:bg-white/5'
                }`}
            >
              <o.Icon size={13} />
              {t(o.i18n)}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

// ─── Rating Cycle Button ──────────────────────────────────────────────────────

function RatingCycleButton({ value, onChange }) {
  const active = value > 0;
  const cycle = () => {
    const idx = RATING_CYCLE.indexOf(value);
    onChange(RATING_CYCLE[(idx + 1) % RATING_CYCLE.length]);
  };
  return (
    <button
      type="button"
      onClick={cycle}
      aria-label={active ? t('rating.min', { value }) : t('rating.filterAll')}
      className={`flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg text-xs transition-all border ${active
        ? 'text-amber-400 border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/20'
        : 'text-gray-400 border-white/10 hover:text-white hover:bg-white/10'
        }`}
    >
      <Star size={13} className={active ? 'fill-amber-400' : ''} />
      {active ? `≥${value}` : t('rating.any')}
    </button>
  );
}

// ─── Pagination Bar ───────────────────────────────────────────────────────────

const PAGINATION_BTN_CLS = (disabled) =>
  `flex items-center justify-center w-10 h-10 rounded-lg transition-colors ${disabled
    ? 'text-gray-700 cursor-not-allowed'
    : 'text-gray-300 hover:bg-white/10 hover:text-white'
  }`;

function PaginationBar({ page, totalPages, onPageChange }) {
  const pageNums = () => {
    const pages = [];
    const delta = 2;
    const left = Math.max(2, page - delta);
    const right = Math.min(totalPages - 1, page + delta);
    pages.push(1);
    if (left > 2) pages.push('…');
    for (let i = left; i <= right; i++) pages.push(i);
    if (right < totalPages - 1) pages.push('…');
    if (totalPages > 1) pages.push(totalPages);
    return pages;
  };

  return (
    <nav aria-label={t('page.pagination')} className="fixed bottom-0 left-0 right-0 z-30 flex justify-center py-2 bg-zinc-950/80 backdrop-blur-md border-t border-white/5">
      <div className="flex items-center gap-1">
        <button type="button" className={PAGINATION_BTN_CLS(page === 1)} onClick={() => onPageChange(1)} disabled={page === 1} aria-label={t('page.first')}>
          <ChevronFirst size={16} />
        </button>
        <button type="button" className={PAGINATION_BTN_CLS(page === 1)} onClick={() => onPageChange(page - 1)} disabled={page === 1} aria-label={t('page.prev')}>
          <ChevronLeft size={16} />
        </button>

        {pageNums().map((p, i) =>
          p === '…'
            ? <span key={`ellipsis-${i}`} className="w-10 text-center text-gray-600 text-sm">…</span>
            : (
              <button
                key={p}
                type="button"
                onClick={() => onPageChange(p)}
                aria-label={t('page.number', { page: p })}
                aria-current={p === page ? 'page' : undefined}
                className={`w-10 h-10 rounded-lg text-sm font-medium transition-colors ${p === page
                  ? 'bg-blue-600 text-white'
                  : 'text-gray-400 hover:bg-white/10 hover:text-white'
                  }`}
              >
                {p}
              </button>
            )
        )}

        <button type="button" className={PAGINATION_BTN_CLS(page === totalPages)} onClick={() => onPageChange(page + 1)} disabled={page === totalPages} aria-label={t('page.next')}>
          <ChevronRight size={16} />
        </button>
        <button type="button" className={PAGINATION_BTN_CLS(page === totalPages)} onClick={() => onPageChange(totalPages)} disabled={page === totalPages} aria-label={t('page.last')}>
          <ChevronLast size={16} />
        </button>
      </div>
    </nav>
  );
}

// ─── Main Page ────────────────────────────────────────────────────────────────

function navReducer(state, action) {
  switch (action.type) {
    case 'setFilters':
      return { ...state, filters: action.filters, page: 1 };
    case 'setFiltersFn':
      return { ...state, filters: action.updater(state.filters), page: 1 };
    case 'setPage':
      return { ...state, page: action.page };
    default:
      return state;
  }
}

const GalleryPage = ({ favoritesOnly = false, recommendedOnly = false }) => {
  const [searchParams, setSearchParams] = useSearchParams();

  const defaultSort = (favoritesOnly || recommendedOnly) ? 'posted_at' : 'fav_count';
  const defaults = { sort: defaultSort, is_favorited: favoritesOnly };

  const [nav, dispatchNav] = useReducer(navReducer, undefined, () => ({
    filters: filtersFromParams(searchParams, defaults),
    page: Number(searchParams.get('page')) || 1,
  }));
  const { filters, page } = nav;
  const setFilters = (newFilters) => {
    if (typeof newFilters === 'function') {
      dispatchNav({ type: 'setFiltersFn', updater: newFilters });
    } else {
      dispatchNav({ type: 'setFilters', filters: newFilters });
    }
  };
  const setPage = (newPage) => dispatchNav({ type: 'setPage', page: newPage });

  const [viewMode, setViewMode] = useState(getInitialViewMode);
  const [showTranslation, setShowTranslation] = useState(getInitialShowTranslation);
  const [groupModalGallery, setGroupModalGallery] = useState(null);
  const { translate } = useTagTranslation(showTranslation);

  // Sync state → URL
  useEffect(() => {
    setSearchParams(filtersToParams(filters, page), { replace: true });
  }, [filters, page, setSearchParams]);

  const apiSort = getGalleryBaseSort(recommendedOnly);

  const { data, isLoading, isError, error } = useQuery({
    queryKey: ['galleries', page, apiSort, filters.category, filters.min_fav, filters.tags, filters.is_favorited],
    queryFn: () => fetchGalleries(buildGalleryRequestParams({
      filters,
      page,
      pageSize: PAGE_SIZE,
      recommendedOnly,
    })),
    placeholderData: keepPreviousData,
  });

  const handleFilterChange = useCallback((newFilters) => {
    setFilters(newFilters);
    setPage(1);
  }, []);

  const handleTagSearch = useCallback((tag) => {
    if (!tag) return;
    setFilters((prev) => {
      const tags = prev.tags || [];
      if (tags.includes(tag)) {
        return { ...prev, tags: tags.filter((t) => t !== tag) };
      }
      return { ...prev, tags: [...tags, tag] };
    });
    setPage(1);
    window.scrollTo({ top: 0, behavior: 'smooth' });
  }, []);

  const handlePageChange = (value) => {
    setPage(value);
    window.scrollTo({ top: 0, behavior: 'smooth' });
  };

  const toggleTranslation = () => {
    const next = !showTranslation;
    setShowTranslation(next);
    try { localStorage.setItem('showTranslation', next ? '1' : '0'); } catch { /* storage unavailable: keep in-memory value */ }
  };

  const toggleViewMode = () => {
    const next = viewMode === 'grid' ? 'list' : 'grid';
    setViewMode(next);
    try { localStorage.setItem('viewMode', next); } catch { /* storage unavailable: keep in-memory mode */ }
  };

  const rawItems = data?.items || [];
  const totalPages = data?.pages || 1;
  const total = data?.total ?? 0;
  const filteredItems = rawItems.filter((g) => !filters.min_rating || (g.rating ?? 0) >= filters.min_rating);
  const sortedItems = filteredItems.toSorted(SORT_FNS[filters.sort] ?? SORT_FNS.fav_count);

  // Aggregate same-group galleries: keep first occurrence per group_id
  const items = useMemo(() => {
    const seen = new Set();
    return sortedItems.filter((g) => {
      if (!g.group_id) return true;
      if (seen.has(g.group_id)) return false;
      seen.add(g.group_id);
      return true;
    });
  }, [sortedItems]);
  const tagSuggestions = useMemo(() => {
    const freq = new Map();
    for (const gallery of items) {
      const tagMap = gallery?.tags || {};
      for (const [ns, values] of Object.entries(tagMap)) {
        if (!Array.isArray(values)) continue;
        for (const value of values) {
          if (!value) continue;
          const key = `${ns}:${value}`;
          freq.set(key, (freq.get(key) || 0) + 1);
        }
      }
    }
    return [...freq.entries()]
      .toSorted((a, b) => {
        if (b[1] !== a[1]) return b[1] - a[1];
        return a[0].localeCompare(b[0]);
      })
      .slice(0, 50)
      .map(([tag]) => tag);
  }, [items]);

  return (
    // pb-16 reserves space above the sticky bottom pagination bar
    <div className="pb-16">
      <FilterPanel
        filters={filters}
        onChange={handleFilterChange}
        tagSuggestions={tagSuggestions}
      />

      {/* Results bar */}
      <div className="flex items-center justify-between mb-3 px-0.5">
        <div className="text-xs text-gray-500">
          {isLoading ? '…' : (
            <>
              {t('results.summary', { total: total.toLocaleString(), page, pages: totalPages })}
              {filters.min_rating > 0 && (
                <span className="ml-1 text-amber-400/70">{t('results.filtered', { count: items.length })}</span>
              )}
            </>
          )}
        </div>
        <div className="flex items-center gap-3">
          {/* Translation toggle: list rows and the versions modal (grid) show tags */}
          <button
            type="button"
            onClick={toggleTranslation}
            aria-label={showTranslation ? t('translation.off') : t('translation.on')}
            aria-pressed={showTranslation}
            className={`flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg text-xs transition-all border ${showTranslation
              ? 'text-sky-400 border-sky-500/40 bg-sky-500/10 hover:bg-sky-500/20'
              : 'text-gray-400 border-white/10 hover:text-white hover:bg-white/10'
              }`}
          >
            <Languages size={13} />
            {t('translation.label')}
          </button>
          <SortDropdown
            value={filters.sort}
            onChange={(v) => setFilters((prev) => ({ ...prev, sort: v }))}
          />
          <RatingCycleButton
            value={filters.min_rating}
            onChange={(v) => setFilters((prev) => ({ ...prev, min_rating: v }))}
          />
          <button
            type="button"
            onClick={toggleViewMode}
            aria-label={viewMode === 'grid' ? t('view.toList') : t('view.toGrid')}
            className="flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg text-xs text-gray-400 hover:text-white hover:bg-white/10 transition-all border border-white/10"
          >
            {viewMode === 'grid' ? <LayoutList size={14} /> : <LayoutGrid size={14} />}
            {viewMode === 'grid' ? t('view.list') : t('view.grid')}
          </button>
        </div>
      </div>

      {/* Error state */}
      {isError && (
        <div role="alert" className="flex items-center gap-2 rounded-lg bg-rose-500/10 border border-rose-500/30 px-4 py-3 text-sm text-rose-400 mb-4">
          <AlertCircle size={16} /> {error.message}
        </div>
      )}

      {/* Loading */}
      {isLoading ? (
        <div className="flex justify-center items-center py-24">
          <Loader2 size={28} className="animate-spin text-gray-600" />
        </div>
      ) : !isLoading && !isError && items.length === 0 && recommendedOnly ? (
        <div className="flex flex-col items-center justify-center py-24 text-gray-500">
          <Sparkles size={36} className="mb-3 text-gray-600" />
          <p className="text-sm">{t('recommended.empty')}</p>
          <p className="text-xs text-gray-600 mt-1">{t('recommended.empty.hint')}</p>
        </div>
      ) : (
        viewMode === 'grid' ? (
          <div className="grid grid-cols-3 sm:grid-cols-4 md:grid-cols-5 lg:grid-cols-6 xl:grid-cols-6 gap-3">
            {items.map((gallery) => (
              <GalleryCard key={gallery.gid} gallery={gallery} viewMode="grid" onGroupClick={setGroupModalGallery} />
            ))}
          </div>
        ) : (
          <div className="flex flex-col gap-2">
            {items.map((gallery) => (
              <GalleryCard key={gallery.gid} gallery={gallery} viewMode="list" onTagSearch={handleTagSearch} translate={showTranslation ? translate : undefined} onGroupClick={setGroupModalGallery} />
            ))}
          </div>
        )
      )}

      <PaginationBar page={page} totalPages={totalPages || 1} onPageChange={handlePageChange} />

      {groupModalGallery && (
        <GroupModal
          gallery={groupModalGallery}
          onClose={() => setGroupModalGallery(null)}
          translate={showTranslation ? translate : undefined}
          onTagSearch={(tag) => {
            setGroupModalGallery(null);
            handleTagSearch(tag);
          }}
        />
      )}
    </div>
  );
};

export default GalleryPage;
