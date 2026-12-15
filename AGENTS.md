# AGENTS.md — Onzoku

Guidance for coding agents working in the **Onzoku** repository (`/home/rain/Documents/Coding/go/music/onzoku`).

## Overview & Repo Map

Onzoku is a self-hosted **OpenSubsonic 1.16.1** music server in Go, serving as the backend for [Kikite](https://github.com/Pulsar-DT/kikite) (and standard Subsonic clients). It supports both **PostgreSQL** and **SQLite (FTS5)** with strict repository parity.

| Path | Responsibility |
|---|---|
| `cmd/main/` | CLI entrypoint, flag parsing, server bootstrap, graceful shutdown |
| `internal/config/` | Config loading & validation (`CLI flags > ONZOKU_* env > config.json > defaults`) |
| `internal/db/` | Repository interfaces, shared queries, and `TestRepoParity` (`parity_test.go`) |
| `internal/db/sqlite/` | SQLite driver + numbered migrations (`000_core.sql`..`027_sonic_embeddings.sql`) |
| `internal/db/postgres/` | PostgreSQL driver, single schema (`ddl.sql`), SQLite→Postgres SQL rewriter (`rewrite.go`) |
| `internal/server/` | HTTP routing (`routes.go`), OpenSubsonic & `/rest/onzoku/*` handlers, runtime settings (`runtime_settings.go`), shared/guest/federated sessions, `/session/<CODE>` handoff, Discord gateway presence, existing-library tag editing, uploads, shares |
| `internal/subsonic/` | OpenSubsonic XML/JSON response envelope, auth, version ldflags |
| `internal/scanner/` | Library scanner, metadata extraction, `fsnotify` watcher, EBU R128 ReplayGain |
| `internal/transcode/` | FFmpeg on-demand transcoding, profiles, disk cache |
| `internal/sonic/` | Multi-worker Python (`numpy`/`scipy`/`ffmpeg`) acoustic embedding & mood analyzer |
| `internal/tagger/` | Optional Python `beets` + `fpcalc` MusicBrainz tagger |
| `internal/integrations/` | MusicBrainz, ListenBrainz, Cover Art Archive, lyrics providers (LRCLib, lrc.red, NetEase) |
| `internal/podcast/` | Podcast feed polling and episode downloads |
| `internal/cache/` | Bounded LRU/size-evicting caches (auth, metadata, cover art, transcode) |
| `internal/admin/` | Server admin helpers (logs ring buffer, diagnostics) |
| `internal/logging/` | Structured logging setup |
| `internal/types/` | Shared domain models |
| `internal/webclient/` | Embedded Kikite Web SPA (`embed_web` build tag) or `ONZOKU_WEB_DIR` serving |
| `docs/` | Domain contracts (`docs/contracts.md`), conformance scripts (`docs/conformance/`) |
| `test/` | Test fixtures, benchmark scripts (`scan-bench.sh`), test tools |

## Toolchain & Build Tags

- **Go 1.26** (`go.mod`: `go 1.26.0`) with **CGO enabled** (`CGO_ENABLED=1`) — required for SQLite.
- **`-tags sqlite_fts5` is always required** for building, testing, vetting, and linting.
- **`-tags "sqlite_fts5 embed_web"`** embeds the pre-built Kikite Web SPA from `internal/webclient/dist/`.
- **FFmpeg** on `PATH` is required for transcoding, ReplayGain, and the Sonic Analyzer.

## Dev, Test, Lint & Build Commands

```bash
# Build headless server binary -> ./dist/onzoku
make build

# Build Kikite Web frontend (from KIKITE_DIR=../kikite) and embed into ./dist/onzoku
make build-full

# Run unit & integration tests with race detector (SQLite FTS5)
make test

# Run tests with embedded Kikite Web SPA
make test-full

# Run Postgres + SQLite repository parity tests
ONZOKU_PARITY_PG_DSN="postgres://onzoku:onzoku@localhost:5432/onzoku?sslmode=disable" \
  go test -race -tags sqlite_fts5 ./internal/db/...

# Static analysis & linting
make vet
make lint

# Full local CI gate (vet + lint + test + docker smoke)
make ci
```

## Dual-DB Parity Rules

SQLite and PostgreSQL share repository SQL via a query rewriter:

- **SQLite schema**: numbered migrations in `internal/db/sqlite/000_core.sql` through `027_sonic_embeddings.sql` (applied by `apply_schema.go`). Add new migrations as `028_<name>.sql`, never edit historical migrations in place once released.
- **PostgreSQL schema**: single authoritative DDL in `internal/db/postgres/ddl.sql`, plus placeholder/dialect translation in `internal/db/postgres/rewrite.go`.
- **Parity requirement**: Every schema change, index addition, or repository query change **must** update both SQLite and PostgreSQL (and `rewrite.go` if new SQLite-specific syntax is introduced) and pass `TestRepoParity` (including with `ONZOKU_PARITY_PG_DSN` when Postgres is available).

## HTTP & API Conventions

- Implements **OpenSubsonic 1.16.1** under `/rest/*` plus Onzoku extensions under `/rest/onzoku/*`.
- Always register OpenSubsonic endpoints using the `view(mux, path, h)` helper in `internal/server/routes.go` — it registers both `/rest/<name>` and `/rest/<name>.view` automatically.
- **No standalone `/admin/` UI**: Server administration lives inside Kikite Web (served at `/` via `embed_web` or `ONZOKU_WEB_DIR`) and talks to `/rest/onzoku/*` admin endpoints. Do not add `/admin/` HTML routes.
- **Per-user & per-library permission scoping**: Standard authenticated users (`PermNone` at route level, scoped inside handlers to their own account or accessible libraries) manage personal API keys, preferences, lyrics provider rankings, ListenBrainz integration, per-library MusicBrainz enrichment, per-library sonic analysis, tagging queue, and existing-library tag editing (`/rest/onzoku/tags/{song,album,artist}`, `/rest/onzoku/tagger/enqueue-library`). Keep server-wide runtime config, user management, transcode profile mutations, and backend Python venv installation/config (`PermAdmin`) admin-only.
- **Listen-Along handoff, guest & peer routes**: Keep `GET /session/<CODE>` (`session_page_handlers.go`) strictly privacy-preserving (never query DB or live session state). Temporary guest routes live under `/rest/onzoku/sessions/guest/*`; federated peer-track routes live under `/rest/onzoku/sessions/peer/*` (`X-Onzoku-Session-Token`, per-session allowlists, SSRF checks). See [`docs/contracts.md`](docs/contracts.md) for full invariants across lyrics, uploads, dual-DB parity, permissions, sessions/federation, Discord RPC, and OpenSubsonic/streaming.

## Config & Runtime Settings Precedence

1. **Bootstrap configuration** (`internal/config/config.go`) resolves in strict order:
   `CLI flags > ONZOKU_* env vars > config.json > defaults`
2. **Live runtime settings** (`internal/server/runtime_settings.go`) are persisted to `<data>/server_settings.json` and overlaid at startup/runtime when modified via Kikite's Server Admin → Settings API.
3. If `ONZOKU_MASTER_KEY` is unset, Onzoku generates and persists a key in `<data>` so AES-GCM encrypted tokens (e.g., Discord, ListenBrainz) survive restarts.
4. Keep `config.example.json` and `README.md` in sync whenever adding or renaming config fields or `ONZOKU_*` env vars.

## Key Gotchas & Release Rules

- **Release order & automatic Kikite UI rebuilds:** `Dockerfile` embeds the Kikite Web SPA from `ghcr.io/pulsar-dt/kikite:latest` (configurable via `KIKITE_WEB_IMAGE`). When releasing both repos together, release **Kikite first** and wait for Kikite's `docker_web` CI job to finish publishing `ghcr.io/pulsar-dt/kikite:latest` before tagging Onzoku. For Kikite-only releases, Kikite's CI automatically sends a `repository_dispatch` (`kikite-web-updated`) event to Onzoku, which rebuilds and republishes the latest `v*.*.*` Onzoku Docker image with the updated Kikite Web bundle (without creating a new GitHub Release); this can also be triggered manually via `workflow_dispatch`.
- **Never force-update or rewrite git tags** — always increment `vX.Y.Z` for every release.
- **Always run `make test` and `make lint`** before committing.
- **Keep secrets and tokens out of logs and git** — never commit `config.json`, `.env`, `.env.*`, `/data/`, or real credentials/tokens; redact auth parameters and secrets in log output.
- **No hardcoded `/admin/` or AudioMuse-AI references** — both were removed (admin is in Kikite Web; sonic similarity is handled by `internal/sonic`).
