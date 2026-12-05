-- Chinese tag translations mirrored from EhTagTranslation/Database
-- (CC BY-NC-SA 3.0). The scraper replaces the whole set whenever the
-- upstream release changes; the api serves it to the frontend.
--
-- namespace 'rows' holds the namespace names themselves (raw 'artist' ->
-- name '艺术家'). intro is kept for later use; nothing displays it yet.

CREATE TABLE IF NOT EXISTS tag_translations (
    namespace TEXT NOT NULL,
    raw       TEXT NOT NULL,
    name      TEXT NOT NULL,
    intro     TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (namespace, raw)
);

-- Single row: which upstream commit the table holds.
CREATE TABLE IF NOT EXISTS tag_translation_source (
    id        BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    sha       TEXT NOT NULL,
    entries   INTEGER NOT NULL,
    synced_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
