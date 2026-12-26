# Changelog

All notable changes to Onzoku are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

## [0.2.0] - 2026-12-26

### Security
- **Secure First-Boot Admin Bootstrap:** Removed the hardcoded `admin`/`password` default credentials. Administrators can now configure `ONZOKU_ADMIN_USER` and `ONZOKU_ADMIN_PASSWORD` on first boot; when `ONZOKU_ADMIN_PASSWORD` is unset, Onzoku generates a cryptographically random one-time bootstrap password and logs it once at startup.
- **Bearer Header Auth & Signed `HttpOnly` Session Cookies:** Added `Authorization: Bearer <apiKey>` header authentication and signed `HttpOnly` session cookies via `/rest/onzoku/auth/login` and `/rest/onzoku/auth/logout` (with strict base64 decoding to prevent padding-bit malleability).
- **Scoped, Least-Privilege API Keys:** Added granular API key scopes (`*`, `browse`, `stream`, `playlists`, `scrobble`, `upload`, `tagger`, `admin`) alongside non-secret key prefixes and throttled `lastUsedAt`/`lastUsedIp` telemetry.

### Added
- **Request Correlation & Panic Recovery:** Added `X-Request-Id` / `traceparent` request correlation middleware and panic-recovery middleware across HTTP handlers.
- **Log Rotation & Structured JSON Logging:** Added built-in size-based log file rotation (`ONZOKU_LOG_MAX_SIZE_MB`, `ONZOKU_LOG_MAX_BACKUPS`) and optional structured JSON logging (`ONZOKU_LOG_FORMAT=json`).
- **Verified `.tar.gz` Backup Bundles & `onzoku restore` CLI:** Added `POST /rest/onzoku/admin/backup/bundle` (`/api/admin/backup/bundle`) to export master-key-aware `.tar.gz` bundles with `manifest.json` SHA-256 checksums, plus the `onzoku restore <bundle.tar.gz> [--verify-only] [--data-dir <dir>] [--master-key <key>] [--allow-key-mismatch]` CLI command.
- **SQLite Pre-Migration Snapshots & Self-Healing Maintenance:** Added automatic pre-migration `VACUUM INTO` safety snapshots and self-healing WAL/integrity maintenance for SQLite deployments.
- **Acoustic Descriptor Radio & Multi-Seed Sonic Mixes:** Added `/rest/onzoku/sonic/radio` (with named vibe presets `chill`, `energetic`, `focus`, `workout`, `late-night`, `upbeat`, `melancholy` and descriptor ranges) and `/rest/onzoku/sonic/mix` (multi-seed centroid mixes with Rocchio negative repulsion plus recency and low-rating negative feedback).
- **Unified Per-User Real-Time SSE Event Stream:** Added `GET /rest/onzoku/events` with `Last-Event-ID` replay for real-time per-user updates across connected clients.
- **Multi-Target ListenBrainz-Compatible Scrobbling:** Added `/rest/onzoku/integrations/scrobbleTargets` so users can scrobble simultaneously to multiple ListenBrainz-compatible endpoints (such as Maloja, Koito, or self-hosted ListenBrainz instances).
- **Smart Playlist Enhancements & Freeze:** Added `mood` tag + sonic filtering, `between`/`notBetween` range operators, `maxPerArtist` diversity caps, additional sort modes, and **Freeze as Static Playlist** (`POST /rest/onzoku/smartPlaylist/freeze`).
- **Collaborative Playlists & Conflict-Safe Patching:** Added `viewer`/`editor` roles and per-user shared smart playlists to `/rest/onzokuPlaylistAccess`, plus conflict-safe ID-based playlist patching (`POST /rest/onzoku/playlists/patch`) returning `409 Conflict` rebase metadata on concurrent edits.
- **Podcast Auto-Download, Retention & OPML 2.0:** Added per-channel podcast auto-download and `keepLatest` retention pruning (`POST /rest/onzoku/podcasts/channel/config`), plus OPML 2.0 export/import (`/rest/onzoku/podcasts/opml/export`, `/rest/onzoku/podcasts/opml/import`).
- **OpenGraph & Twitter Cards for Public Shares:** Added server-side OpenGraph and Twitter Card meta tags to `/share/<id>` public share pages.
- **CI, Native `linux-arm64` Releases & Docker `HEALTHCHECK`:** Added push/PR CI workflows, native `onzoku-linux-arm64` release binaries alongside `onzoku-linux-amd64`, and a built-in Docker `HEALTHCHECK`.

### Changed
- **Picard-Grade 3-Tier Beets/Tagger Matching Overhaul:** Upgraded matching with Tier-1 ISRC/barcode/MBID identification, multi-token similarity, `(Live)`/`(Remix)`/`(Instrumental)` qualifier separation, gross length and artist/album contradiction discriminators, `Album > EP > Single` preference, Various Artists/compilation/bootleg penalties, 40-recording AcoustID expansion, and album-targeted MusicBrainz fallback.

### Performance
- **Directory-Scoped Realtime Watcher & Incremental Album Finalization:** Scoped `fsnotify` watcher rescans to affected directories with incremental dirty-album finalization instead of full-library rescans.
- **Indexed Trigram Search:** Added indexed trigram search backed by SQLite FTS5 `trigram` and PostgreSQL `pg_trgm`/`simple`/`unaccent`.
- **Zero-DB Cover Art Fast-Path & Lighter List Queries:** Added a zero-DB cover art cache fast-path with `ETag`/`If-None-Match` (`304 Not Modified`) and bounded decode/resize concurrency, and omitted lyrics BLOB columns from track list queries.
- **Webclient Caching & Pre-Compressed Assets:** Added smart cache headers and pre-compressed `.br`/`.gz` sidecar serving for bundled webclient assets.

## [0.0.46] - 2026-12-19

### Added
- **TV / Device QR Pairing API (`/rest/onzoku/devicePair/*` & `/pair/{code}`):** Added unauthenticated `POST /rest/onzoku/devicePair/start` (6-char unambiguous code formatted as `XXX-XXX`, `10m` TTL, 32-byte `pollToken`, per-IP rate limiting, max 512 active entries) and `GET /rest/onzoku/devicePair/poll` (one-time API key delivery on approval), authenticated `POST /rest/onzoku/devicePair/approve` (mints a per-user `db.APIKeyModel` with sanitized device label and concurrency/conflict guards), and privacy-preserving `GET / HEAD /pair/{code}` HTML handoff page (`kikite://pair/<CODE>?server=...` deep link with `no-store`, `no-referrer`, `noindex`, `SAMEORIGIN`, and strict CSP).
- **Pairing Secret Redaction:** Redacted `/pair/***` path segments and `pollToken` query parameters in HTTP access logs.

## [0.0.44] - 2026-12-18

### Added
- **Ops & Health Endpoints:** Added unauthenticated `/healthz` (liveness), `/readyz` (read/write DB ping + shutdown check), and `/metrics` (Prometheus-formatted gauges/counters for active streams, transcode cache, library counts, scanner, Sonic analyzer, and `CorpusCache` hits/misses).
- **In-Memory Sonic `CorpusCache`:** Added `CorpusCache` in `internal/sonic` to cache standardized corpus matrices and CSLS reference sets per user scope across similarity and path queries.
- **Trusted Proxy IP Resolution (`ONZOKU_TRUSTED_PROXIES`):** Added `ONZOKU_TRUSTED_PROXIES` (and `server.trustedProxies` in `config.json`) so rate-limiting and client IP extraction honor `X-Forwarded-For` / `X-Real-IP` only when requests arrive from trusted proxy IPs or CIDRs.
- **Richer Smart Playlists & Live Preview:** Added expanded Smart Playlist rule fields, operators, nested AND/OR rule groups, and `POST /rest/onzoku/smartPlaylist/preview` returning `totalCount` and `sampleTracks`.
- **M3U8 Playlist Import & Export:** Added `/rest/onzoku/playlist/export.m3u8` (supporting standard and `smart:<id>` playlists) and `/rest/onzoku/playlist/import.m3u8` (`replace` or `append` modes).

### Changed
- **SQLite WAL Read/Write Pool Split:** Separated SQLite read and write connection pools (`ReadDB()` / `DB()`) under WAL mode so concurrent reads do not contend behind write transactions.
- **Atomic Star, Rating & Scrobble Updates:** Hardened star, rating, and scrobble persistence with atomic database updates.
- **Shutdown Lifecycle Cleanup:** Improved graceful shutdown ordering across background workers, SSE streams, and database connections.

### Fixed
- **OpenSubsonic 3rd-Party Client Compatibility:** Fixed compatibility edge cases across `search3`, XML responses, MIME content types, relative/track paths, Jukebox mode, `getIndexes`, transcode decisions/streams, and `getNowPlaying`.

## [0.0.43] - 2026-12-17

### Fixed
- Expanded squared difference calculation in `internal/sonic/similarity.go` to satisfy `staticcheck` (`QF1005`).

## [0.0.42] - 2026-12-17

### Changed
- **Sonic Analyzer v2 (96-dim MIR) & Similarity Overhaul:** Upgraded `internal/sonic/analyzer.py` from 64-dim to **96-dimensional** block-normalized MIR embeddings across 5 perceptual families (Timbre, Spectral Texture & Contrast, Key-Invariant Harmony & Tonality, Rhythm/Tempo/Groove, Dynamics & Energy Envelope), and upgraded `internal/sonic/similarity.go` with corpus-level **Z-score standardization**, **CSLS** hubness reduction, and **MMR** diversity re-ranking.

## [0.0.41] - 2026-12-15

### Fixed
- **Lyrics Provider Concurrency & Cache Poisoning Prevention:** Raised external lyrics provider concurrency to **4 slots** (12s acquire wait, gentle 250ms pacing when saturated) and prevented line-only results or transient timeouts from poisoning word-sync cache upgrades.

## [0.0.40] - 2026-12-15

### Changed
- Switched GitHub Release binary asset name to a stable unversioned `onzoku-linux-amd64` filename for direct latest-release download links.

## [0.0.39] - 2026-12-15

### Fixed
- Used a tagged switch on `r.URL.Path` in `discord_cover_test.go` to satisfy `staticcheck` (`QF1002`), alongside updated in-repo docs, Quick Start README, and GitHub Wiki links.

## [0.0.38] - 2026-12-15

### Added
- **Federated Listen-Along Peer-Track Routing:** Added `/rest/onzoku/sessions/peer/{track,stream,coverArt,lyrics}` with per-session allowlists, `X-Onzoku-Session-Token` auth, SSRF protection, zero-hop local short-circuiting, and transitive host proxying so guests can queue tracks from their own servers without becoming `"Unknown Track"`.
- **Listen-Along Explicit Seek Tracking (`SeekRevision`):** Added monotonic `SeekRevision` on `SharedSession` (propagated across federated mirrors) so clients only reposition mid-song on explicit user seeks rather than routine heartbeats/drift.
- **Kikite Download Callout on `/session/<CODE>`:** Added a `"Don't have Kikite? Download Kikite..."` link to the privacy-preserving Listen-Along handoff page.

### Fixed
- **Full `artistImageUrl` Across All Endpoints:** Ensured `artistImageUrl` always resolves to a full absolute `http(s)://...` URL across `getArtists`, `getArtist`, `getArtistInfo`, `getArtistInfo2` (including `similarArtist`), `search`/`search2`/`search3`, and `getStarred`/`getStarred2` while preserving external URLs.
- **Discord RPC Listen-Along Thumbnails:** Added federated `publicCover.view` cover token minting & resolution, disc-art fallback in `buildDiscordTrackState`, reverse-proxy observed public base URL fallback for background session sync, and avoided caching transient MusicBrainz/CAA errors as empty.
- **Same-Server Cross-Library Listen-Along Track Access:** Allowed active session members with disjoint library permissions to resolve metadata, streams, cover art, and lyrics for tracks queued by other session members.

## [0.0.37] - 2026-12-15

### Added
- **Privacy-Preserving `/session/<CODE>` URI Handoff Page:** Added a dedicated `GET /session/<CODE>` HTML landing page for Discord "Join Listen-Along" links that never queries private session state or the database, immediately hands off to `kikite://session/<CODE>?server=<url>` via `<meta http-equiv="refresh">`, provides an **Open in Kikite** button and conditional **Open in Web App** fallback (`?web=1`), and enforces strict privacy/security headers (`no-referrer`, `no-store`, `noindex`, `SAMEORIGIN`, strict CSP).

## [0.0.36] - 2026-12-14

### Fixed
- **Server-Side Discord Rich Presence Join Button**: emitted Gateway `buttons` + `metadata.button_urls` ("Join Listen-Along") for shareable sessions with a public `https://` URL, and allowed solo hosts with `showInDiscordRpc` + `allowOthers` enabled to show the party/invite button before a second listener joins.

## [0.0.35] - 2026-12-14

### Added
- **Full Artist Discography in `getTopSongs`**: raised the `getTopSongs` cap to 5,000 tracks and backfilled unplayed tracks in album order after played tracks so clients can load an artist's complete track list.

## [0.0.34] - 2026-12-14

### Fixed
- **Multi-Artist Discord Rich Presence**: formatted multi-artist tracks cleanly in server-side Discord RPC updates.

## [0.0.33] - 2026-12-14

### Added
- **Per-Library MusicBrainz Enrichment**: opened MusicBrainz artist/album enrichment (`/rest/onzoku/integrations/musicBrainz/*`) to all authenticated users, scoped per accessible library with live progress reporting.

## [0.0.32] - 2026-12-14

### Changed
- **Per-User & Per-Library Permission Scoping**: opened tagging, existing-library tag editing, lyrics provider rankings, sonic analysis, ListenBrainz integration, and personal API key management to standard authenticated users (scoped to their accessible libraries/accounts), keeping server-wide installation and runtime configuration admin-only.

## [0.0.31] - 2026-12-14

### Added
- **Existing-Library Tag Editor & Safe Beets Re-Tagging**: added `/rest/onzoku/tags/song`, `/rest/onzoku/tags/album`, and `/rest/onzoku/tags/artist` for direct tag editing on existing library items, plus `/rest/onzoku/tagger/enqueue-library` for safe Beets re-tagging.

### Fixed
- **Multi-Artist Tagger Formatting**: separated multi-artist tags with `"; "` in the Beets tagger helper and path templates.
- **Linear AAC/MP4 Transcode Streaming**: added `-frag_duration 1000000` to fragmented MP4/AAC FFmpeg transcodes for smooth linear streaming playback.
- **Lyrics Sidecar Provenance**: preserved external provider provenance metadata when auto-saving fetched lyrics to `.lrc` sidecars.

## [0.0.30] - 2026-12-14

### Fixed
- Removed an ineffectual `beetsVersion` assignment in the tagger package to satisfy `golangci-lint`.

## [0.0.29] - 2026-12-14

### Changed
- **Docker Beets Venv & Tagger Hardening**: pre-built the Beets Python venv in the Docker image, enabled the `musicbrainz` plugin, hardened tagger lifecycle management, and invalidated auth/session caches on user changes.
- **CI & Org Migration**: migrated module/organization references to `Pulsar-DT`, added `kikite-web-updated` dispatch support, and gated Onzoku releases on Kikite dispatch and unreleased tag detection.

## [0.0.28] - 2026-12-14

### Fixed
- Kept metadata-only shared session commands off the playback clock to avoid spurious playback resyncs, and executed server-side Discord presence updates asynchronously.

## [0.0.27] - 2026-12-14

### Changed
- Documented the Kikite-before-Onzoku release order in `AGENTS.md`.

## [0.0.26] - 2026-12-14

### Added
- **Live `PublicURL` Runtime Setting**: made `PublicURL` configurable at runtime without restarting, propagated `publicUrl` on shared sessions, and fixed cover URL fallback resolution.

### Changed
- Added `AGENTS.md`, replaced obsolete tech-spec/milestones with concise `docs/contracts.md`, improved docs/config accuracy, and sped up Docker/CI builds.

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
