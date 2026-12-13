# Changelog

All notable changes to Onzoku are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Security
- Added SSRF protections and URL validation for outbound fetches (podcasts, internet radio, cover art, and external integrations).
- Hardened `upload.view` with path-traversal/ZIP-slip prevention, archive bomb caps (`ONZOKU_UPLOAD_MAX_UNPACKED_MB`), and strict upload size limits.
- Hardened admin and user management endpoints, playback session authorization, and media retrieval access checks.
- Added HTTP security headers middleware and safe HTML escaping for public share pages.
- Tightened OpenSubsonic authentication and parameter validation (`internal/subsonic`).

### Stability
- Fixed potential nil-pointer and slice-bounds panics across browsing, lyrics, playlists, queue, and media handlers.
- Resolved shutdown race conditions in server lifecycle, background workers, and transcode stream cleanup.
- Hardened PostgreSQL placeholder rewriting and SQLite/Postgres repository edge cases.
- Improved scanner, `inotify` watcher, and podcast worker error handling and resource cleanup.

### Performance
- Added database performance indexes (`024_perf_indexes.sql` for SQLite with matching PostgreSQL DDL indexes) to speed up library browsing, search, and play-history queries.
- Improved bounded LRU/size-evicting cache accounting and concurrency safety (`internal/cache`).

### Added
- `/rest/onzoku/getQuickPicks` OpenSubsonic extension endpoint for personalized track/album recommendations.
- Authenticated `upload.view` ingestion endpoint for single audio files and archives with deduplication and configurable size caps.
- WebAdmin (`/admin/`) management enhancements covering Lyrics preferences, `#/transcode` (FFmpeg status, cache stats, and clear cache), Upload, Integrations, and live server Logs.
- Per-user `byModel` toggle for **lrc.red** lyrics (allowing users to opt in or out of AI-generated lyrics) alongside NetEase Cloud Music lyrics support.
- MusicBrainz post-scan artist/album enrichment, ListenBrainz play-history sync mirror, and AudioMuse-AI sonic similarity integration.
- Alpine 3.22 runtime Docker image (`Dockerfile`) pre-bundled with `ffmpeg` and `mpv`.

### Changed
- Updated `Makefile` so `make lint` passes `--build-tags sqlite_fts5` and `make test-full` runs with `-race`.
- Replaced the hardcoded lockfile path in `docs/conformance/conformance.sh` with a portable `${TMPDIR:-/tmp}/onzoku-conformance.lock` path.
- Updated `README.md` to document the Alpine + `ffmpeg` + `mpv` Docker runtime, all current `ONZOKU_*` environment variables, and new features while removing stale Last.fm, QQ lyrics, and `FROM scratch` references.
