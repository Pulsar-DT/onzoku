# Onzoku Domain Contracts

Authoritative invariants for subsystems whose behavior must stay consistent across changes. Conformance scripts live in [`docs/conformance/`](conformance/).

---

## 1. Lyrics Resolution & Provider Rules

Source: `internal/server/lyrics_handlers.go`, `lyrics_providers.go`, `lyrics_prefs.go`, `lyrics_ttml.go`, `lyrics_netease.go`, `lyrics_sidecar.go`.

- **Sidecar priority & upgrade**: Local sidecars (`.lrc`, `.lyricsfile.yaml`) next to the audio file are served directly without external calls unless bypassed (`skipStored` / trace). On `enhanced=true` requests where a sidecar only has line/plain lyrics, resolution falls through to word-sync providers (auto-saving external hits back to sidecars) while keeping the sidecar as a guaranteed fallback.
- **Tiered word-priority walk**: Default order is:
  `lrclib:word → lrc.red:word → netease:word → embedded:line → lrclib:line → lrc.red:line → netease:line → embedded:plain → lrclib:plain`.
  Each external provider is fetched at most once per request, paced by a 1-slot semaphore (`1s` min gap, `12s` HTTP timeout). Classic (`enhanced=false`) requests skip `word` tiers; legacy non-tiered prefs hold non-word hits as fallback while continuing the walk for word sync.
- **Provider lookup & duration rules**:
  - **LRCLIB**: Queries `/api/get` (`artist_name`, `track_name`, `album_name`, `duration`); on `404`, falls back to `/api/search` filtered by exact title, substring artist match, and `|duration - trackDuration| ≤ 4s`.
  - **lrc.red**: **ISRC-first** via `/s/<ISRC>.json` (12–13 alphanumeric chars). Rejects records whose duration differs by `> 2s` (`|record - track| > 2`) or `byModel: true` records (via `/s/<ISRC>.song.json`) unless the user enabled `lrared_allow_by_model`. Falls back to `/search.json?q=<artist> <title>` ranked by exact title + artist + `±2s` duration. Fetches LRC (stripping inline word markers), optional `lyricsfile` YAML (`sync == "word"`), and optional TTML.
  - **NetEase**: EAPI (AES-ECB) `cloudsearch/pc` + `song/lyric/v1`, ranked by exact title + artist + `±2s` duration. Prefers `yrc` (word-synced) over `lrc`, converts YRC `(start,dur,0)` cues to LRC + `lyricsfile` YAML, and strips JSON metadata lines, pure-music notices (`纯音乐…`), and leading CN/EN credit lines or `Title - Artist` headers within the first `5s`.
- **Provisional cache upgrade**: Disk cache (`<data>/lyrics/<sha256>.txt`, keyed by artist/title/album + tiered pref signature + `allowByModel`) uses `30d` hit TTL and `6h` miss TTL. When `enhanced=true` hits a non-word cached entry and an enabled `word` tier precedes it, the cached entry is held as a provisional fallback while live providers run; a word-sync hit overwrites the cache, otherwise the higher-ranked fallback (or provisional cache) is returned.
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
- **Parity verification**: `TestRepoParity` (`internal/db/parity_test.go`) runs identical repository suites against SQLite and PostgreSQL (when `ONZOKU_PARITY_PG_DSN` is set) and asserts identical normalized fingerprints.
