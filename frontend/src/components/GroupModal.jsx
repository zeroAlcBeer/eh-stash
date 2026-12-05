import { useEffect, useReducer, useRef } from 'react';
import { X, Star, Heart, FileText, Globe, Calendar, ChevronRight, HardDrive, Download } from 'lucide-react';
import { fetchGalleryGroup } from '../api';
import { CATEGORY_STYLES, getThumbUrl, getExUrl, LINK_TARGET } from '../shared/gallery';
import { t, formatDate } from '../shared/i18n';
import GalleryTags from './GalleryTags';

function reducer(state, action) {
  switch (action.type) {
    case 'load':
      return { galleries: [], loading: true };
    case 'success':
      return { galleries: action.galleries, loading: false };
    case 'error':
      return { galleries: [], loading: false };
    default:
      return state;
  }
}

// `gallery` is the one that was clicked. A single version (no group, or a
// group of one) is rendered from it directly; only real groups are fetched.
// Only the clicked version's tags are shown, once, below the version list.
export default function GroupModal({ gallery, onClose, translator, onTagSearch }) {
  const dialogRef = useRef(null);
  const groupId = gallery.group_count > 1 ? gallery.group_id : null;
  const [state, dispatch] = useReducer(
    reducer,
    groupId ? { galleries: [], loading: true } : { galleries: [gallery], loading: false },
  );
  const { galleries, loading } = state;

  useEffect(() => {
    const dialog = dialogRef.current;
    if (!dialog || dialog.open) return;
    dialog.showModal();
  }, []);

  const handleBackdropClick = (e) => {
    if (e.target === dialogRef.current) onClose();
  };

  useEffect(() => {
    if (!groupId) return;
    dispatch({ type: 'load' });
    fetchGalleryGroup(groupId)
      .then((galleries) => dispatch({ type: 'success', galleries }))
      .catch(() => dispatch({ type: 'error' }));
  }, [groupId]);

  return (
    <dialog
      ref={dialogRef}
      onClose={onClose}
      onClick={handleBackdropClick}
      aria-label={loading ? t('loading') : t('group.versions', { count: galleries.length })}
      className="m-auto rounded-lg ring-1 ring-white/10 w-full max-w-[calc(100%-2rem)] sm:max-w-2xl max-h-[80vh] overflow-y-auto p-0 bg-zinc-900 text-white"
    >
      {/* Header */}
      <div className="sticky top-0 bg-zinc-900 border-b border-white/10 px-4 py-3 flex items-center justify-between">
        <span className="text-sm font-medium text-gray-200">
          {loading ? t('loading') : t('group.versions', { count: galleries.length })}
        </span>
        <button
          type="button"
          onClick={onClose}
          className="p-2 -mr-1 text-gray-500 hover:text-white rounded-lg hover:bg-white/10 transition-colors"
          aria-label={t('group.close')}
        >
          <X size={18} />
        </button>
      </div>

      {/* List */}
      <div className="p-3 flex flex-col gap-2">
        {galleries.map((g) => {
          const catStyle = CATEGORY_STYLES[g.category] || CATEGORY_STYLES['Misc'];
          const date = formatDate(g.posted_at);
          const displayTitle = g.title_jpn || g.title;

          // Clicks go straight to ExHentai. The clicked version, whose tags
          // are shown below, is outlined.
          return (
            <a
              key={g.gid}
              href={getExUrl(g.gid, g.token)}
              target={LINK_TARGET}
              rel="noopener noreferrer"
              className={`pressable flex gap-3 rounded-lg bg-zinc-800 ring-1 hover:ring-amber-400/60 transition-shadow p-2.5 ${g.gid === gallery.gid && galleries.length > 1 ? 'ring-amber-400/40' : 'ring-white/5'}`}
            >
              {/* Thumbnail */}
              <img
                src={getThumbUrl(g.thumb)}
                alt={displayTitle}
                width={60}
                height={84}
                className="w-[60px] h-[84px] object-contain bg-zinc-950 rounded shrink-0"
                loading="lazy"
              />
              {/* Info */}
              <div className="flex-1 min-w-0 flex flex-col gap-1">
                <p className={`text-sm text-gray-200 line-clamp-2 leading-snug font-medium ${g.is_expunged ? 'line-through text-gray-500' : ''}`}>
                  {g.is_favorited && <Heart size={12} className="inline fill-rose-400 text-rose-400 mr-1 -mt-0.5" />}
                  {displayTitle}
                </p>
                <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-gray-500">
                  <span className={`px-1.5 py-0.5 rounded text-xs font-bold text-white ${catStyle}`}>
                    {g.category}
                  </span>
                  <span className="flex items-center gap-0.5 text-amber-400">
                    <Star size={10} className="fill-amber-400" />{g.rating?.toFixed(2) ?? '-'}
                  </span>
                  <span className="flex items-center gap-0.5 text-rose-400">
                    <Heart size={10} className="fill-rose-400" />{g.fav_count ?? '-'}
                  </span>
                  {g.pages && (
                    <span className="flex items-center gap-0.5">
                      <FileText size={10} />{g.pages}p
                    </span>
                  )}
                  {g.language && (
                    <span className="flex items-center gap-0.5">
                      <Globe size={10} />{g.language}
                    </span>
                  )}
                  {g.file_size && (
                    <span className="flex items-center gap-0.5">
                      <HardDrive size={10} />{g.file_size}
                    </span>
                  )}
                  {g.torrent_count > 0 && (
                    <span className="flex items-center gap-0.5">
                      <Download size={10} />{g.torrent_count}
                    </span>
                  )}
                  {date && (
                    <span className="flex items-center gap-0.5">
                      <Calendar size={10} />{date}
                    </span>
                  )}
                  <ChevronRight size={12} className="ml-auto text-gray-600" />
                </div>
              </div>
            </a>
          );
        })}
      </div>

      {/* Tags of the clicked version */}
      {gallery.tags && Object.keys(gallery.tags).length > 0 && (
        <div className="border-t border-white/10 p-3">
          <GalleryTags tags={gallery.tags} translator={translator} onTagSearch={onTagSearch} />
        </div>
      )}
    </dialog>
  );
}
