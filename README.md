# eh-stash

A self-hosted ExHentai metadata index: Go scraper + FastAPI backend +
React frontend, running on a Raspberry Pi.

Covers are hotlinked from `ehgt.org`, which serves the same paths as the
cookie-gated `s.exhentai.org` publicly. The scraper's thumb worker also
uploads every downloaded cover to a Cloudflare R2 bucket as an archive;
nothing reads that bucket at runtime.

## Repository layout

```
eh-stash/
├── frontend/          # React + Vite SPA
├── api/               # Python FastAPI backend
├── scraper-go/        # Go scraper
├── migrations/        # PostgreSQL schema migrations
├── docs/              # Architecture notes and design docs
├── docker-compose.yaml
├── docker-compose.pi.yaml
└── Makefile
```

## Quick start

1. Copy `.env.example` → `.env` and fill in your ExHentai cookies and
   database credentials.
2. `make up` — starts PostgreSQL, API, scraper, and frontend.
3. Open `http://localhost:5173`.

See `docs/` for detailed architecture and sync-task documentation.

## i18n

The frontend supports `zh-CN`, `zh-TW`, and `en`. Locale is auto-detected
from `navigator.languages` at load time. All user-facing strings go
through `t()` in `shared/i18n.js` — no hardcoded Chinese in components.

## License

See [LICENSE](LICENSE).
