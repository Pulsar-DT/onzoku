# Onzoku Domain Contracts

Authoritative invariants for subsystems whose behavior must stay consistent across changes. Conformance scripts live in [`docs/conformance/`](conformance/).

---

## 1. Lyrics Resolution & Provider Rules

Source: `internal/server/lyrics_handlers.go`, `lyrics_providers.go`, `lyrics_prefs.go`, `lyrics_ttml.go`, `lyrics_netease.go`, `lyrics_sidecar.go`.

- **Sidecar priority, upgrade & provenance**: Local sidecars (`.lrc`, `.lyricsfile.yaml`) next to the audio file are served directly without external calls unless bypassed (`skipStored` / trace). On `enhanced=true` requests where a sidecar only has line/plain lyrics, resolution falls through to word-sync providers (auto-saving external hits back to sidecars while **preserving external provider provenance** in cached `.lrc` sidecars) while keeping the sidecar as a guaranteed fallback.
- **Per-user provider priority & tiered word-priority walk**: Provider rankings (`getLyricProviders` / `setLyricProviders`) are scoped per authenticated user. Default order is:
  `lrclib:word → lrc.red:word → netease:word → embedded:line → lrclib:line → lrc.red:line → netease:line → embedded:plain → lrclib:plain`.
  Each external provider is fetched at most once per request, paced by a **4-slot semaphore** (`12s` acquire wait, `250ms` gentle pacing when all slots are saturated, `12s` HTTP timeout). Classic (`enhanced=false`) requests skip `word` tiers; legacy non-tiered prefs hold non-word hits as fallback while continuing the walk for word sync.
- **Provider lookup & duration rules**:
  - **LRCLIB**: Queries `/api/get` (`artist_name`, `track_name`, `album_name`, `duration`); on `404`, falls back to `/api/search` filtered by exact title, substring artist match, and `|duration - trackDuration| ≤ 4s`.
  - **lrc.red**: **ISRC-first** via `/s/<ISRC>.json` (12–13 alphanumeric chars). Rejects records whose duration differs by `> 2s` (`|record - track| > 2`) or `byModel: true` records (via `/s/<ISRC>.song.json`) unless the user enabled `lrared_allow_by_model`. Falls back to `/search.json?q=<artist> <title>` ranked by exact title + artist + `±2s` duration. Fetches LRC (stripping inline word markers), optional `lyricsfile` YAML (`sync == "word"`), and optional TTML.
  - **NetEase**: EAPI (AES-ECB) `cloudsearch/pc` + `song/lyric/v1`, ranked by exact title + artist + `±2s` duration. Prefers `yrc` (word-synced) over `lrc`, converts YRC `(start,dur,0)` cues to LRC + `lyricsfile` YAML, and strips JSON metadata lines, pure-music notices (`纯音乐…`), and leading CN/EN credit lines or `Title - Artist` headers within the first `5s`.
- **Provisional cache upgrade & anti-poisoning**: Disk cache (`<data>/lyrics/<sha256>.txt`, keyed by artist/title/album + tiered pref signature + `allowByModel`) uses `30d` hit TTL and `6h` miss TTL. When `enhanced=true` hits a non-word cached entry and an enabled `word` tier precedes it (and `EnhancedChecked` is not yet set), the cached entry is held as a provisional fallback while live providers run; a word-sync hit overwrites the cache, whereas line-only results or transient provider timeouts do not poison word-sync cache upgrade eligibility (`EnhancedChecked` is marked only when word providers were actually attempted cleanly).
- **TTML `agents[]` & `x-bg` mapping**: `parseTtml` extracts `<ttm:agent>` declaration order, `<body|div|p>` agent inheritance, and `<span ttm:role="x-bg">` background cues keyed by `begin` ms. When `≥ 2` owning agents appear on cues, `StructuredLyrics.Agents` is populated (`role: "main"` for the first agent, `"voice"` for others) and each `CueLine` receives `agentId` plus `role: "bg"` for `x-bg` spans.

---

## 2. Upload & Re-upload Deduplication Contract

Source: `internal/server/upload_handlers.go`, `internal/scanner/match.go`, `internal/server/user_management_handlers.go`.

- **Upload targets & per-user libraries**:
  - Default landing directory is `<library>/<UploadFolder>` (`Uploads` unless overridden by `ONZOKU_UPLOAD_FOLDER`, relative or absolute), with automatic subfolder creation and DB `folder` registration (`ensureUploadSubfolder`).
  - `sid` resolution order: explicit folder ID (library root redirects to landing dir; non-admins restricted to own library or within landing dir) → numeric library ID → first accessible library (sorted by ID, unowned or user-owned).
  - Owned per-user upload libraries (`library.user_id != ''`) remain supported: `/rest/onzoku/uploadLibrary` (`status|share|unshare`) toggles global visibility via `user_library_access` (evicting other users' metadata caches on unshare). Owned libraries are force-unioned on `updateUser`, dropped on `deleteUser`, and inherited by newly created users when shared globally.
- **Multi-file, companion & archive handling**:
  - Streaming multipart accepts `file` parts with optional `relativePath` (sanitized against traversal/absolute/drive paths), `batchId`, and `batchComplete`.
  - Companion sidecars (`.jpg`, `.jpeg`, `.png`, `.webp`, `.lrc`, `.txt`) are written directly and trigger a library rescan on batch completion (when auto-tagger is off).
  - Supported archives: `.zip`, `.tar`, `.tar.gz`/`.tgz`, `.tar.bz2`/`.tbz2` (`.tar.xz`/`.txz` rejected). Archives extract into a staging directory with ZIP-slip rejection, symlinks/hardlinks and nested archives skipped, and caps (`10000` entries, `500` files, `ONZOKU_UPLOAD_MAX_MB` per file, `ONZOKU_UPLOAD_MAX_UNPACKED_MB` total).
  - When Beets auto-tagging is active, audio files are staged and enqueued per batch (`30m` TTL) instead of immediate ingest.
- **Re-upload deduplication order**:
  - For direct ingest (and archive audio matched while still in the staging dir), `findUploadMatch` scopes candidates to the library's upload root and matches in strict order:
    1. **Exact path**: `candidate.Path == cleanDst`.
    2. **ISRC**: case-insensitive match via `scanner.MatchTrackCandidate` (multi-hit disambiguated by album/file dir).
    3. **MusicBrainz IDs**: Recording ID (with dir disambiguation), then Track ID.
    4. **Directory + position**: `(albumDir or fileDir, disc, trackNumber)` with matching lowercased album name.
  - A matched re-upload preserves the existing track `ID`, replaces `cleanDst` in place (avoiding `" (1)"` drift), and calls `MoveTrack` + removes the old file and `scan_file` row if the path changed. Unmatched filename collisions get `name (N).ext` via `uniqueUploadPath`.

---

## 3. Dual-DB SQLite → Postgres Rewrite & Parity Rules

Source: `internal/db/postgres/rewrite.go`, `internal/db/postgres/ddl.sql`, `internal/db/sqlite/000_core.sql`..`027_sonic_embeddings.sql`, `internal/db/parity_test.go`.

- **Schema ownership**:
  - **SQLite**: append-only numbered migrations (`000_core.sql`..`027_sonic_embeddings.sql`, applied by `apply_schema.go`). Add new migrations as `028_<name>.sql`; never edit released migrations.
  - **PostgreSQL**: single authoritative DDL in `internal/db/postgres/ddl.sql`. Every schema, index, or repository query change must update both engines.
- **SQLite → Postgres query rewriter (`rewrite.go`)**: Shared repository SQL is written in SQLite dialect and translated at execution/prepare time:
  - **Dialect & placeholders**: `IFNULL(` → `COALESCE(`, integer boolean predicates (`starred`, `full_scan_in_progress`, `enabled`, `builtin` `= 1/0` → `TRUE/FALSE`), reserved table `user` → `"user"`, `LIMIT ?` / `OFFSET ?` → `?::bigint`, and `?` → `$1..$N` (skipping string literals and already-used `$N` ordinals).
  - **FTS5 → Postgres full-text**: `WHERE text_content MATCH ?` / `ORDER BY rank` rewrites to `(tv @@ <per-token prefix tsquery> OR <escaped per-token ILIKE AND>)` ordered by `ts_rank(tv, ...) DESC`.
  - **Upserts**: `INSERT OR REPLACE INTO` / `INSERT OR IGNORE INTO` rewrites to `ON CONFLICT (<pk>) DO UPDATE SET ...` / `DO NOTHING` using the `upsertPK` table map. Any new upserted table must be added to `upsertPK`.
- **SQLite WAL read/write pool split**: `internal/db/sqlite/sqlite.go` separates the write pool (`DB()`) and read pool (`ReadDB()`) under WAL mode so concurrent read queries do not block behind write transactions.
- **Atomic interactions**: Star, rating, and scrobble persistence (`repo_interactions.go`) use atomic DB updates to avoid lost increments or race conditions.
- **Parity verification**: `TestRepoParity` (`internal/db/parity_test.go`) runs identical repository suites against SQLite and PostgreSQL (when `ONZOKU_PARITY_PG_DSN` is set) and asserts identical normalized fingerprints.

---

## 4. Permission Scoping (Per-User & Per-Library vs. Server Admin)

Source: `internal/server/routes.go`, `tagger_handlers.go`, `tag_edit_handlers.go`, `sonic_handlers.go`, `integrations_handlers.go`, `lyrics_handlers.go`, `api_key_handlers.go`.

- **Per-user scoped features** (available to any authenticated user, strictly isolated to the caller's own account):
  - Personal API keys (`/rest/onzoku/apiKey`), synced preferences (`/rest/onzoku/user/preferences`), self-service account updates (`/rest/onzoku/user/account`), Discord Gateway presence & QR login (`/rest/onzoku/user/discord-presence`, `/rest/onzoku/discordPresence/*`), per-user lyrics provider rankings (`/rest/getLyricProviders`, `/rest/setLyricProviders`), and per-user ListenBrainz linking/unlinking/sync (`/rest/onzoku/integrations/listenBrainz/*`).
- **Per-library scoped features** (available to any authenticated user, authorized against the caller's accessible libraries):
  - Tagging queue (`/rest/onzoku/tagger/{status,queue,identify,apply,skip,delete}`), safe Beets re-tagging of existing library items (`/rest/onzoku/tagger/enqueue-library`), and direct existing-library tag editing (`/rest/onzoku/tags/{song,album,artist}`). Multi-artist tags in the Beets tagger helper and path templates are separated with `"; "`.
  - Per-library sonic analysis (`/rest/onzoku/sonic/{status,analyze}`) and per-library MusicBrainz artist/album enrichment with live progress reporting (`/rest/onzoku/integrations/musicBrainz/{artistInfo,albumInfo}`).
- **Admin-only (`PermAdmin`)**:
  - Server-wide runtime configuration (`/rest/onzoku/settings`, `/rest/onzoku/server`, `/rest/onzoku/logs*`, `/rest/onzoku/library`), user administration & one-time invite/reset links, transcode profile mutations & cache clearing, and backend Python venv installation/configuration (`/rest/onzoku/tagger/{install,uninstall,config,previewPath}`, `/rest/onzoku/sonic/{install,uninstall,config,stop}`).

---

## 5. Listen-Along Sessions, Guest Access & Federation Routing

Source: `internal/server/shared_sessions.go`, `shared_sessions_handlers.go`, `federated_sessions.go`, `session_page_handlers.go`.

- **Privacy-preserving `GET /session/<CODE>` URI handoff**:
  - Never queries `sharedSessions` or the database so unauthenticated visitors cannot probe session existence, host identity, or track metadata.
  - Immediately hands off to `kikite://session/<CODE>?server=<url>` via `<meta http-equiv="refresh">`, offers **Open in Kikite**, conditional **Open in Web App** (`?web=1`), and a **Download Kikite** callout.
  - Enforces strict privacy/security headers: `Referrer-Policy: no-referrer`, `Cache-Control: no-store`, `X-Robots-Tag: noindex, nofollow`, `X-Frame-Options: SAMEORIGIN`, and strict `Content-Security-Policy`.
- **Temporary Guest Listen-Along**:
  - Unauthenticated guest session lifecycle and media endpoints live under `/rest/onzoku/sessions/guest/{join,leave,state,command,events,stream,track,coverArt,lyrics}`, governed by host-configurable guest permissions and session tokens.
- **Federated peer-track routing (`/rest/onzoku/sessions/peer/{track,stream,coverArt,lyrics}`)**:
  - Authenticated via `X-Onzoku-Session-Token` and restricted by per-session track/peer allowlists.
  - Enforces SSRF validation on outbound peer URLs, zero-hop local short-circuiting when a track resolves to the local server, and transitive host proxying so guests can queue tracks from their own servers without resolving as `"Unknown Track"`.
- **Cross-library access & monotonic seek sync**:
  - **Same-server cross-library fallback**: Active session members with disjoint library permissions can resolve track metadata, streams, cover art, and lyrics for tracks queued by other members of the same session.
  - **Explicit seek tracking (`SeekRevision`)**: `SharedSession` maintains a monotonic `SeekRevision` (propagated across federated mirrors) that increments only on explicit user seeks; clients reposition mid-song only when `SeekRevision` advances, avoiding drift/heartbeat resyncs, while metadata-only commands remain off the playback clock.

---

## 6. Discord Gateway Presence, OpenSubsonic & Streaming Invariants

Source: `internal/server/discord_presence_handlers.go`, `internal/server/handlers.go`, `internal/transcode/`.

- **Discord Gateway Presence**:
  - Formats multi-artist tracks cleanly across server-side presence updates.
  - Emits Gateway `buttons` + `metadata.button_urls` (**"Join Listen-Along"**) for shareable sessions with a public `https://` URL, including solo hosts with `showInDiscordRpc` + `allowOthers` enabled before a second listener joins.
  - Mints and resolves federated Listen-Along cover thumbnails via `publicCover.view`, falls back to disc art in `buildDiscordTrackState` when album cover art is absent, falls back to the reverse-proxy observed public base URL for background session sync, and does not cache transient MusicBrainz/Cover Art Archive errors as empty.
- **OpenSubsonic & Transcode Streaming**:
  - `getTopSongs` returns full artist discographies up to **5,000 tracks**, ordering played tracks first and backfilling unplayed tracks in album order.
  - `artistImageUrl` always resolves to a full absolute `http(s)://...` URL across `getArtists`, `getArtist`, `getArtistInfo`, `getArtistInfo2` (including `similarArtist`), `search`/`search2`/`search3`, and `getStarred`/`getStarred2` while preserving external URLs.
  - Fragmented MP4/AAC FFmpeg transcodes include `-frag_duration 1000000` for smooth linear streaming playback.
  - Third-party OpenSubsonic client compatibility fixes across `search3`, XML serialization, MIME content types, relative/track paths, Jukebox mode, `getIndexes`, transcode decisions/streams, and `getNowPlaying`.

---

## 7. Ops, Trusted Proxies, Smart Playlists & M3U8

Source: `internal/server/ops_handlers.go`, `internal/server/middleware.go`, `internal/config/config.go`, `internal/server/smart_playlist_handlers.go`, `internal/server/playlists_handlers.go`, `internal/sonic/cache.go`.

- **Operational & Observability Endpoints** (unauthenticated, `Cache-Control: no-store`):
  - `GET /healthz`: Lightweight liveness check returning `{"status": "ok"}`.
  - `GET /readyz`: Readiness check verifying DB initialization, non-shutting-down `bgCtx`, and `PingContext` (`2s` timeout) across both write (`DB()`) and read (`ReadDB()`) pools.
  - `GET /metrics`: Prometheus text exposition (`text/plain; version=0.0.4`) reporting uptime, `activeStreams`, transcode cache stats, library counts, scanner status, Sonic analyzer progress, and in-memory Sonic `CorpusCache` hits/misses/scopes.
- **Trusted Proxy Client IP Resolution (`ONZOKU_TRUSTED_PROXIES`)**:
  - Rate limiting and client IP extraction (`middleware.go`) inspect `X-Forwarded-For` / `X-Real-IP` **only** when the direct peer IP matches `ONZOKU_TRUSTED_PROXIES` (or `server.trustedProxies` in `config.json`, validated at startup as IPs or CIDRs).
- **Smart Playlists, Nested Groups & Live Preview**:
  - Supports expanded rule fields (`genre`, `artist`, `album`, `title`, `label`, `explicitStatus`, `mood`, `format`, `year`, `playCount`, `rating`, `bitrate`, `sampleRate`, `bitDepth`, `libraryId`, `duration`, `bpm`, `energy`, `brightness`, `lossless`, `hasLyrics`, `inPlaylist`, `notInPlaylist`, `starred`, `neverPlayed`, `addedWithinDays`, `playedWithinDays`), text/numeric operators, and nested AND/OR rule groups.
  - `POST /rest/onzoku/smartPlaylist/preview` evaluates draft rules on demand (`sampleLimit` capped at `100`, default `20`) and returns `{"totalCount", "sampleTracks"}`.
- **M3U8 Playlist Import & Export (`PermPlaylist`)**:
  - `GET /rest/onzoku/playlist/export.m3u8` exports standard or `smart:<id>` playlists as `#EXTM3U` (`application/vnd.apple.mpegurl`) with `#PLAYLIST:`, `#EXTINF:`, and library-relative paths.
  - `POST /rest/onzoku/playlist/import.m3u8` imports M3U/M3U8 payloads (JSON or multipart form fields `file`/`playlist`/`m3u`/`m3u8`) into a new or existing standard playlist in `replace` or `append` mode (rejecting `smart:` target IDs).

---

## 8. TV / Device QR Pairing Contract

Source: `internal/server/device_pair_handlers.go`, `internal/server/routes.go`, `internal/server/middleware.go`.

- **Session creation (`POST /rest/onzoku/devicePair/start`)**:
  - Unauthenticated endpoint (`Cache-Control: no-store`, `4 KiB` max body) rate-limited per client IP (`20` requests / `1m`) and capped at `512` concurrent active pairing entries (pruning expired sessions before checking capacity).
  - Generates a 6-character code from the unambiguous alphabet `ABCDEFGHJKLMNPQRSTUVWXYZ23456789` (formatted as `XXX-XXX`, `10m` TTL) and a random 32-byte hex `pollToken`.
  - Sanitizes `deviceName` (JSON, form, or query param; strips control characters, max `128` runes, defaults to `"Kikite TV"`).
  - Returns `code`, `pollToken`, `expiresAt` (Unix ms), and `approveUrl` (`<publicBase>/pair/<CODE>`).
- **Polling & one-time secret delivery (`GET /rest/onzoku/devicePair/poll`)**:
  - Unauthenticated endpoint (`Cache-Control: no-store`) rate-limited per client IP (`120` requests / `1m`).
  - Returns `{"status": "pending", "expiresAt": ...}` while awaiting approval, or `{"status": "expired"}` when missing, empty, or past `expiresAt`.
  - On first poll after approval, returns `{"status": "approved", "username", "apiKey", "label", "serverName": "Onzoku"}` and **immediately clears `apiKey` and deletes the pairing entry** so secrets are delivered once only.
- **Authenticated approval (`POST /rest/onzoku/devicePair/approve`, `PermNone`)**:
  - Normalizes `code` (strips hyphens and whitespace, uppercases) and accepts optional `deviceName` override for the API key label.
  - Uses an `approving` guard (`beginApprove` / `completeApprove` / `abortApprove`) so concurrent approvals return `409 Conflict` (`404 Not Found` if missing/expired), generates a personal `db.APIKeyModel` for the signed-in user, and rolls back the DB key if completion races with expiration.
- **Privacy-preserving `GET / HEAD /pair/{code}` handoff & log redaction**:
  - Never queries `devicePair` state or the database, avoiding code-existence probing; rejects malformed codes with `400 Bad Request`.
  - Enforces `Referrer-Policy: no-referrer`, `Cache-Control: no-store`, `X-Frame-Options: SAMEORIGIN`, `X-Robots-Tag: noindex, nofollow`, and strict `Content-Security-Policy`, rendering a `kikite://pair/<CODE>?server=...` deep link and manual **Settings → Server & Account → Pair a TV / Device** instructions.
  - Access logs redact `/pair/<CODE>` to `/pair/***` and redact `pollToken` query parameters.
