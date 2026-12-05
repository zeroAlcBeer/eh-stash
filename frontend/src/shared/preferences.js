import { createContext, useContext } from 'react';

// Reading preferences that apply on every page and persist across
// sessions. Filters are not preferences: they live in the URL.
export const TAG_LANGUAGES = ['raw', 'zh'];
const TAG_LANGUAGE_KEY = 'tagLanguage';

export function loadTagLanguage(storage = globalThis.localStorage) {
  try {
    const stored = storage?.getItem(TAG_LANGUAGE_KEY);
    if (TAG_LANGUAGES.includes(stored)) return stored;
    // The toolbar toggle used to store showTranslation = '1'.
    return storage?.getItem('showTranslation') === '1' ? 'zh' : 'raw';
  } catch {
    return 'raw';
  }
}

export function saveTagLanguage(value, storage = globalThis.localStorage) {
  try { storage?.setItem(TAG_LANGUAGE_KEY, value); } catch { /* storage unavailable: keep in memory */ }
}

export const PreferencesContext = createContext({
  tagLanguage: 'raw',
  setTagLanguage: () => {},
  translator: null,
});

export const usePreferences = () => useContext(PreferencesContext);

// Tag translator for the current preference; null means show raw tags.
export const useTranslator = () => useContext(PreferencesContext).translator;
