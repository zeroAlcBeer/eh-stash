import { useState, useEffect } from 'react';

// Chinese tag translations from EhTagTranslation, synced by the scraper and
// served by the api as { namespaces: {ns: name}, tags: {ns: {value: name}} }.
// The api sends an ETag with Cache-Control: no-cache, so the browser
// revalidates and only downloads the set again after an upstream change.
const TAG_TRANS_URL = '/v1/tags/translations';

// Module-level cache: fetched once per page load.
let _cache = null;
let _promise = null;

function loadTranslations() {
  if (_cache) return Promise.resolve(_cache);
  if (!_promise) {
    _promise = fetch(TAG_TRANS_URL)
      .then((r) => {
        if (!r.ok) throw new Error(`HTTP ${r.status}`);
        return r.json();
      })
      .then((data) => {
        _cache = { namespaces: data.namespaces || {}, tags: data.tags || {} };
        return _cache;
      })
      .catch((err) => {
        _promise = null; // allow retry on next call
        console.warn('[TagTranslation] failed to load:', err);
        return null;
      });
  }
  return _promise;
}

export function makeTranslator(data) {
  if (!data) return null;
  return {
    tag: (namespace, value) => data.tags[namespace]?.[value] ?? null,
    namespace: (namespace) => data.namespaces[namespace] ?? null,
  };
}

/**
 * Lazily loads the translation set while `enabled` is true.
 * @returns {{ tag(ns, value): string|null, namespace(ns): string|null } | null}
 *   null while disabled or not yet loaded, so callers show raw tags.
 */
export function useTagTranslation(enabled) {
  const [data, setData] = useState(_cache);

  useEffect(() => {
    if (!enabled || _cache) return;
    let live = true;
    loadTranslations().then((loaded) => {
      if (live && loaded) setData(loaded);
    });
    return () => { live = false; };
  }, [enabled]);

  return enabled ? makeTranslator(data ?? _cache) : null;
}
