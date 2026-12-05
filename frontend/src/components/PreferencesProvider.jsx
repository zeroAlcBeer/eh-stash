import { useMemo, useState } from 'react';
import { PreferencesContext, loadTagLanguage, saveTagLanguage } from '../shared/preferences';
import { useTagTranslation } from '../hooks/useTagTranslation';

export default function PreferencesProvider({ children }) {
  const [tagLanguage, setTagLanguageState] = useState(loadTagLanguage);
  const translator = useTagTranslation(tagLanguage === 'zh');

  const value = useMemo(() => ({
    tagLanguage,
    setTagLanguage: (next) => {
      setTagLanguageState(next);
      saveTagLanguage(next);
    },
    translator,
  }), [tagLanguage, translator]);

  return <PreferencesContext.Provider value={value}>{children}</PreferencesContext.Provider>;
}
