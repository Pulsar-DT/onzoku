# Changelog

All notable changes to Onzoku are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Changed
- Documentation, contributor guidance (`AGENTS.md`), `.editorconfig`, `.gitignore`, and `config.example.json` updates to align with current configuration keys and build commands.

## [0.0.25] — Current Release Series (`v0.0.13` – `v0.0.25`)

### Added
- **Multi-Worker Sonic Analyzer** (`027_sonic_embeddings.sql`, `/rest/onzoku/sonic/*`): built-in optional Python (`numpy` + `scipy` + `ffmpeg`) persistent analyzer pool managed from Kikite Server Admin, storing L2-normalized 64-dim acoustic embeddings and 8 mood scores keyed by `media_file_id` for `getSonicSimilarTracks`, `findSonicPath`, `getSimilarSongs`, and sonic Quick Picks.
- **Shared & Federated Listen-Along Sessions** (`/rest/onzoku/sessions/*`): real-time SSE multi-device and opt-in cross-server federated sessions with scheduled `startAtMs` playback using adaptive RTT lead time, 30s anti-entropy full-sync reconciliation, echo attribution, federated cover art caching, and federated synced lyrics.
- **Server-Side Discord Gateway Presence & QR Login**: per-user AES-GCM encrypted Discord tokens, live gateway status, listen-along party counts, and Discord QR remote-auth login.
- **Self-Service Account Management & Invite/Reset Links**: self-service username rename (`newUsername`), password/email updates, per-user synced preferences (`GET/PUT /rest/onzoku/user/preferences`), and admin-issued one-time user invite and password-reset links.
- **Multilingual Fuzzy Search**: improved search matching across scripts and typos alongside FTS5/PostgreSQL full-text search.
- **Sidecar Lyrics Persistence & Editor**: automatic `.lrc` / `.lyricsfile.yaml` sidecar saving, safe sidecar upgrade/refetch, LRCLib `/api/search` fallback, and server API endpoints for editing plain, line-synced, and word-synced lyrics plus timing offsets.
- **Smart / Dynamic Playlists** (`025_smart_playlists.sql`, `/rest/onzoku/smartPlaylists/*`): rule-based playlists evaluated dynamically and exposed through standard `getPlaylists` / `getPlaylist` endpoints (`smart:<id>`).
- **Real-Time Filesystem Watcher** (`ONZOKU_WATCH=true`, `ONZOKU_WATCH_DEBOUNCE`): cross-platform `fsnotify` watcher with debounced incremental library rescans.
- **Listening Stats API** (`GET /rest/onzoku/stats`): per-user total plays, listening hours, top artists, top albums, top tracks, and daily activity breakdown (`7d`, `30d`, `90d`, `365d`, `all`).
- **Optional Visual Beets MusicBrainz Tagger** (`/rest/onzoku/tagger/*`): on-demand Python `beets` 2.x + Chromaprint (`fpcalc`) backend managed in Kikite Server Admin with review queue, confidence scoring, metadata diff preview, path templating, and upload tagging hook.
- **EBU R128 ReplayGain Computation** (`ONZOKU_COMPUTE_REPLAYGAIN=true`): automatic loudness normalization tag computation during scans via FFmpeg when files lack embedded ReplayGain tags.
- **Multi-Arch Docker & Bundled Kikite Web SPA**: GHCR Docker images (`ghcr.io/pulsar-dt/onzoku`) build for `linux/amd64` and `linux/arm64` with the Kikite Web SPA (including Server Admin) embedded out of the box, pre-bundled with `ffmpeg`, `mpv`, `python3`, `py3-pip`, and `chromaprint`.
- **In-App Runtime Settings & Auto-Persisted Master Key**: live settings persisted in `<data>/server_settings.json` and configurable via Kikite's **Server Admin → Settings** tab; automatic master key generation when `ONZOKU_MASTER_KEY` is unset.
- `/rest/onzoku/getQuickPicks` endpoint, authenticated `upload.view` ingestion, per-user `byModel` toggle for **lrc.red** lyrics (alongside LRCLib and NetEase), MusicBrainz post-scan enrichment, and ListenBrainz play-history sync mirror.

### Removed
- Removed legacy standalone `/admin/` WebAdmin UI (server administration now lives natively in Kikite Web).
- Removed legacy AudioMuse-AI integration in favor of the built-in Multi-Worker Sonic Analyzer.

### Fixed
- Reliably detect Discord gateway `4004` close codes during concurrent writes and hardened Discord RPC parity.
- Fixed `beets` 2.x tagger compatibility and safe lyrics sidecar upgrade/refetch.
- Honored `ONZOKU_UPLOAD_FOLDER` (relative and absolute paths) for all uploaded music.
- Fixed Docker `-ldflags` version injection, transcoded stream seeking/caching edge cases, nil-pointer/slice-bounds checks, shutdown races, and PostgreSQL placeholder rewriting.
- Resolved `golangci-lint` (`errcheck`, `ineffassign`, `staticcheck`) warnings across handlers and tests.

### Security
- Added SSRF protections and URL validation for outbound fetches (podcasts, internet radio, cover art, federation, and external integrations).
- Hardened `upload.view` with path-traversal/ZIP-slip prevention, archive bomb caps (`ONZOKU_UPLOAD_MAX_UNPACKED_MB`), and strict upload size limits.
- Hardened federated session guest JSON limits, admin/user management endpoints, playback session authorization, HTTP security headers, and OpenSubsonic parameter validation.

### Performance
- Added database performance indexes (`024_perf_indexes.sql`, `026_perf_indexes.sql` for SQLite with matching PostgreSQL DDL indexes) to speed up library browsing, search, and play-history queries.
- Improved bounded LRU/size-evicting cache accounting and concurrency safety (`internal/cache`).

### Changed
- Replaced `docker-compose.yml` with `docker-compose.postgres.example.yml` (PostgreSQL 16 + Onzoku) and `docker-compose.sqlite.example.yml` (single-container SQLite) using `ghcr.io/pulsar-dt/onzoku:latest`.
- Updated `Makefile` so `make lint` passes `--build-tags sqlite_fts5` and `make test` / `make test-full` run with `-race`.
- Replaced the hardcoded lockfile path in `docs/conformance/conformance.sh` with a portable `${TMPDIR:-/tmp}/onzoku-conformance.lock` path.
