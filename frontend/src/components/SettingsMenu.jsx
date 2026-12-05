import { useEffect, useRef, useState } from 'react';
import { Settings } from 'lucide-react';
import { usePreferences } from '../shared/preferences';
import { t } from '../shared/i18n';

const TAG_LANGUAGE_OPTIONS = [
  { value: 'raw', i18n: 'settings.tagRaw' },
  { value: 'zh', i18n: 'settings.tagZh' },
];

export default function SettingsMenu() {
  const { tagLanguage, setTagLanguage } = usePreferences();
  const [open, setOpen] = useState(false);
  const ref = useRef(null);

  useEffect(() => {
    if (!open) return;
    const onDown = (e) => { if (!ref.current?.contains(e.target)) setOpen(false); };
    const onKey = (e) => { if (e.key === 'Escape') setOpen(false); };
    document.addEventListener('mousedown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('mousedown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open]);

  return (
    <div className="relative" ref={ref}>
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={t('settings.open')}
        className={`p-2 rounded-lg transition-colors ${open ? 'bg-white/10 text-white' : 'text-gray-400 hover:text-white hover:bg-white/5'}`}
      >
        <Settings size={15} />
      </button>
      {open && (
        <div
          role="dialog"
          aria-label={t('settings.open')}
          className="absolute right-0 top-full mt-1.5 w-56 rounded-lg border border-white/10 bg-zinc-900 p-3 shadow-xl z-50"
        >
          <p className="mb-2 text-xs font-medium text-gray-400">{t('settings.tagLanguage')}</p>
          <div role="radiogroup" aria-label={t('settings.tagLanguage')} className="grid grid-cols-2 gap-1 rounded-lg bg-white/5 p-1">
            {TAG_LANGUAGE_OPTIONS.map((o) => (
              <button
                key={o.value}
                type="button"
                role="radio"
                aria-checked={tagLanguage === o.value}
                onClick={() => setTagLanguage(o.value)}
                className={`rounded-md px-2 py-1 text-xs transition-colors ${tagLanguage === o.value ? 'bg-white/15 text-white' : 'text-gray-400 hover:text-white'}`}
              >
                {t(o.i18n)}
              </button>
            ))}
          </div>
          <p className="mt-3 text-[11px] leading-snug text-gray-600">
            {t('settings.creditPrefix')}
            <a
              href="https://github.com/EhTagTranslation/Database"
              target="_blank"
              rel="noopener noreferrer"
              className="text-gray-500 underline-offset-2 hover:text-gray-300 hover:underline"
            >
              EhTagTranslation
            </a>
            {' · CC BY-NC-SA 3.0'}
          </p>
        </div>
      )}
    </div>
  );
}
