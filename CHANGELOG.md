# Changelog

All notable changes to Onzoku are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Added
- **Smart / Dynamic Playlists** (`025_smart_playlists.sql`, `/rest/onzoku/smartPlaylists/*`): rule-based playlists evaluated dynamically (rating, play count, genre, artist, year, starred, added date, duration, etc.) and exposed seamlessly through standard `getPlaylists` / `getPlaylist` endpoints (`smart:<id>`).
- **Real-Time Filesystem Watcher** (`ONZOKU_WATCH=true`, `ONZOKU_WATCH_DEBOUNCE`): cross-platform `fsnotify` watcher with debounced incremental library rescans.
- **Listening Stats API** (`GET /rest/onzoku/stats`): per-user total plays, listening hours, top artists, top albums, top tracks, and daily activity breakdown (`7d`, `30d`, `90d`, `365d`, `all`).
- **Optional Visual Beets MusicBrainz Tagger** (`/admin/#/tagger`, `/rest/onzoku/tagger/*`): on-demand installable/uninstallable Python `beets` + Chromaprint (`fpcalc`) backend with review queue, confidence scoring, Before → After metadata diff preview, path templating, and automatic upload tagging hook.
- **EBU R128 ReplayGain Computation** (`ONZOKU_COMPUTE_REPLAYGAIN=true`): automatic loudness normalization tag computation during scans via FFmpeg when files lack embedded ReplayGain tags.
- **Multi-Arch Docker & Bundled Kikite Web SPA**: GHCR Docker images (`ghcr.io/rapidfuge/onzoku`) now build for both `linux/amd64` and `linux/arm64` and ship with the Kikite Web SPA embedded out of the box.
- `/rest/onzoku/getQuickPicks` OpenSubsonic extension endpoint for personalized track/album recommendations.
- Authenticated `upload.view` ingestion endpoint for single audio files and archives with deduplication, configurable `ONZOKU_UPLOAD_FOLDER` (relative or absolute paths), and configurable size caps.
- WebAdmin (`/admin/`) management enhancements covering Lyrics preferences, `#/transcode` (FFmpeg status, cache stats, and clear cache), `#/tagger`, Upload, Integrations, and live server Logs.
- Per-user `byModel` toggle for **lrc.red** lyrics alongside LRCLib and NetEase Cloud Music lyrics support.
- MusicBrainz post-scan artist/album enrichment, ListenBrainz play-history sync mirror, and AudioMuse-AI sonic similarity integration.
- Alpine 3.22 runtime Docker image (`Dockerfile`) pre-bundled with `ffmpeg`, `mpv`, `python3`, `py3-pip`, and `chromaprint`.

### Fixed
- Honored `ONZOKU_UPLOAD_FOLDER` (both relative and absolute paths) for all uploaded music instead of falling back to the data directory.
- Fixed Docker `-ldflags` version injection so `serverVersion`, commit SHA, and build date are accurately reported in `ping.view` and container smoke tests.
- Fixed transcoded stream seeking and caching edge cases for smoother client playback.
- Fixed potential nil-pointer and slice-bounds panics across browsing, lyrics, playlists, queue, and media handlers.
- Resolved shutdown race conditions in server lifecycle, background workers, and transcode stream cleanup.
- Hardened PostgreSQL placeholder rewriting and SQLite/Postgres repository edge cases.
- Improved scanner, watcher, and podcast worker error handling and resource cleanup.

### Security
- Added SSRF protections and URL validation for outbound fetches (podcasts, internet radio, cover art, and external integrations).
- Hardened `upload.view` with path-traversal/ZIP-slip prevention, archive bomb caps (`ONZOKU_UPLOAD_MAX_UNPACKED_MB`), and strict upload size limits.
- Hardened admin and user management endpoints, playback session authorization, and media retrieval access checks.
- Added HTTP security headers middleware and safe HTML escaping for public share pages.
- Tightened OpenSubsonic authentication and parameter validation (`internal/subsonic`).

### Performance
- Added database performance indexes (`024_perf_indexes.sql` for SQLite with matching PostgreSQL DDL indexes) to speed up library browsing, search, and play-history queries.
- Improved bounded LRU/size-evicting cache accounting and concurrency safety (`internal/cache`).

### Changed
- Replaced `docker-compose.yml` with `docker-compose.postgres.example.yml` (PostgreSQL 16 + Onzoku) and `docker-compose.sqlite.example.yml` (single-container SQLite) using `ghcr.io/rapidfuge/onzoku:latest`.
- Updated `Makefile` so `make lint` passes `--build-tags sqlite_fts5` and `make test-full` runs with `-race`.
- Replaced the hardcoded lockfile path in `docs/conformance/conformance.sh` with a portable `${TMPDIR:-/tmp}/onzoku-conformance.lock` path.
