-- The R2 thumbnail archive is retired (docs/20261205_r2_thumb_archive.md):
-- nothing downloads covers any more, so the fetch queue has no producer or
-- consumer. eh_galleries.thumb stays; the frontend hotlinks it via ehgt.org.

DROP TABLE IF EXISTS thumb_queue;
