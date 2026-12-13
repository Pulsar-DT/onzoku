# M6 — Library features — spec slice (delta v1.8)

Status: **LOCKED 2026-11-13** (delegated authority). Tech-spec M6
block (§9): multi-user surface, shares, podcasts, internet radio,
uploads. Five work packages; every endpoint real, no stubs.

## 1. Scope

1. **Multi-user** — library access grant/revoke, enforcement across
   all reads, per-user stats isolation verified.
2. **Shares** — public URL (browser-openable, logged-out), expiry,
   password, list/edit/delete, anonymous stream.
3. **Internet radio** — CRUD hardening + `stream.view` pass-through.
4. **Uploads** — `upload.view` per tech-spec §5.9, single-file
   immediate ingest.
5. **Podcasts** — RSS feed worker: channel add/refresh, episode
   download + ingest, `getPodcasts` family fed with real data.

Out of scope (1.0): podcast auto-refresh on a schedule (manual only),
video podcasts, share editing of file list (create-with-ids only,
per current API), per-share per-user stats.

## 2. Decisions

### 2.1 Multi-user (library access)

Current state: the scanner walk grants every user access to every
scanned library (`scanner.go` walk; delta v1.28: an **owned**
library — `library.user_id != ''` — is granted to its owner only).
`createUser` grants nothing; `updateUser` handles roles +
`maxBitRate` only. Most track/album/folder reads are **not**
filtered by `user_library_access` (only `queryGetGenreStats` and
`queryTracksByArtistTitleBase` are).

Locked behavior:

- **`createUser`**: after insert, grant access to **all existing
  shared libraries** (id ASC) — same convention as the scanner
  walk (delta v1.28: per-user private upload libraries are
  excluded — a new user starts with nothing of their own).
- **`updateUser`**: the standard repeatable **`id`** param is the
  full library-access set; **replaces** the current set. Absent →
  no change. New repo op `SetUserLibraryAccess(userID, []int)`
  (delete + insert in one tx). Delta v1.28: the user's own
  private upload library (if it exists) is always force-unioned —
  a replacement that omits it cannot make the user lose their own
  uploads. **`deleteUser`** (delta v1.28): drops the owned
  library (media rows first, in the delete tx); files stay on
  disk.
- **Enforcement** — every library-scoped read filters by the
  caller's `user_library_access`:
  - tracks: `queryGetTrackByID`, `queryGetTracksByAlbum`,
    `queryGetTracksByFolder`, `GetTracksByArtist`,
    `GetTracksByGenresExcludingArtist`, `GetSongsByGenre`
    (all gain the `library_id IN` subquery the two existing ones
    already carry).
  - albums: album by-id + album lists (albums carry `library_id`).
  - folders: `GetFolder` / `GetFoldersByParent` / `GetRootFolders`
    (folders carry `library_id`).
  - artists: an artist is visible iff it has ≥ 1 track in an
    accessible library (existing `GetArtists(userID, …)` path).
  - search2/3: post-filter hits — track hits via the filtered
    track read, album hits via the album library check, artist
    hits via the artist visibility rule; invisible hits are
    dropped (not just blanked).
  - stats/annotations are already per-user (`track_stats` etc.
    keyed by `user_id`) — no change; verified in conformance.
- Default boot user (admin) keeps access to everything (walk
  grants it; existing DBs unchanged).

### 2.2 Shares (public URLs, expiry, password)

Existing: CRUD handlers + repo (description, expires, visit_count).
Gaps: no public `url` value, no logged-out access path, no
password.

Locked behavior:

- **Public URL** = `<publicURL>/share/<id>`. New config
  `ONZOKU_PUBLIC_URL` (default `http://<host>:<port>`, `0.0.0.0`
  rendered as `127.0.0.1`). `getShares`/`getShare` populate the
  Share `url` from it.
- **Public page** `GET /share/{id}` — one small embedded HTML
  document (no external assets, no JS framework): shows
  description + owner + expiry; if the share is protected, prompts
  for the password (form field `pass`); renders one
  `<audio controls>` row per entry. Pure stdlib `embed`.
- **New unauthenticated REST endpoints** (Onzoku extensions, like
  `getScrobbles`):
  - `GET /rest/getShare.view?shareId=[id]&pass=[pw]` → single
    `<share>` with entries (`Child[]`). Unknown or expired
    shareId → error 404; wrong password → error 400.
  - `GET /rest/shareStream.view?shareId=[id]&id=[trackId]&pass=[pw]`
    → streams the entry as the **share owner** (standard
    transcode params honored via `serveMedia`). Track not in the
    share, or unknown/expired share → 404; wrong password → 400.
- **Password**: optional; `share` table gains `password` column
  (sha256 hex of the plaintext; `''` = no password).
  `createShare`/`updateShare` accept an extra `password` param
  (Onzoku extension; on update, present = set, empty string =
  clear). `getShares`/`getShare` expose a `hasPassword` attribute
  (never the hash).
- **Expiry**: existing `expires` (unix-ms). Expired shares:
  `getShare`/`shareStream` → 404; still listed by `getShares`
  (owner can delete).
- **`visit_count`**: incremented once per 60 s per share
  (in-memory last-timestamp map), on successful `getShare.view`.

### 2.3 Internet radio

Existing: CRUD handlers + repo (global, not per-user). Gaps:
silent-OK on unknown id, no stream pass-through.

Locked behavior:

- `createInternetRadioStation`: empty `name` or `streamUrl` →
  error 400.
- `updateInternetRadioStation` / `deleteInternetRadioStation`:
  unknown id → error 404 (no more silent OK).
- **Stream pass-through**: `stream.view` resolves the id as a
  radio station when no track matches. The server issues a GET
  against the station's `streamUrl` and proxies the body to the
  client (content-type passed through, no size cap, 15 s dial
  timeout). Both lookups miss → 404 (unchanged).

### 2.4 Uploads (`upload.view`, tech-spec §5.9)

- **Auth**: any authenticated user (no extra role in 1.0).
- **Target folder** (delta v1.28 — per-user targets): `sid` = a
  folder id (the absolute-path id the scanner uses) inside one of
  the caller's accessible libraries, else error 400. Where the file
  lands depends on the target:
  - **sid = the ROOT of a shared library** → per-user subfolder
    `<lib>/Uploads/<username>/` (created on demand; `Uploads`
    default, config `ONZOKU_UPLOAD_FOLDER`) — uploaders into one
    shared library never collide.
  - **sid absent** → the caller's **private upload library**,
    created lazily on first use: path `<data>/users/<username>/`,
    name `<username>'s uploads`, `library.user_id` = caller.
    Private by default (owner-only access); an admin shares it
    explicitly via updateUser's `id` list. The file lands at the
    library root.
  - **sid = any other folder** → into that folder (unchanged).
  - **sid = a numeric library id** (delta v1.51) → resolved as that
    library's root with the two rules above (owned → root, shared →
    `<lib>/Uploads/<username>/`), so a client that only knows
    `getMusicFolders` can target a library. Unknown ids still error.
  The directory and its folder row (id = absolute path, parent =
  the containing folder) are created on first upload.
- **Filename**: basename only; `/`, `\` and control chars
  stripped; empty result → 400. Collision → `name (1).ext`,
  `name (2).ext`, … — never an overwrite.
- **Format whitelist** (delta v1.29: + archives): the scanner audio
  list (flac, mp3, ogg, opus, m4a, aac, wav, aiff, ape, wv, dsf),
  plus the archive formats zip / tar / tar.gz (`.tgz`) / tar.bz2
  (`.tbz2`); anything else → 400, nothing written. `.txz` is
  recognized and rejected with a specific message — xz is not in
  the Go stdlib and this build is stdlib-only (documented
  deviation from the originally approved format list).
- **Size cap**: `ONZOKU_UPLOAD_MAX_MB`, default **500**. Over → 400,
  partial file removed.
- **Archives (delta v1.29):** an uploaded archive is unpacked into
  the SAME resolved target as a single upload, with its directory
  structure preserved. Per-entry disposition: audio files are
  ingested one by one through `IngestOne` (the same
  parse+commit+post-scan-passes path as a single upload — tag-based
  stable ids dedupe an archive's tracks against existing library
  content; a parse failure removes that one file, the rest still
  lands); art files (jpg/jpeg/png/gif/bmp/webp) and `.lrc` sidecars
  are kept on disk next to the audio (the sidecar lyrics are
  ingested with the track); everything else — other extensions,
  nested archives (never unpacked recursively), tar
  symlinks/hardlinks (never followed), entries over the per-file
  cap — is dropped and reported. Caps: per entry
  `ONZOKU_UPLOAD_MAX_MB` (over → skipped + reported, not an error);
  per archive `ONZOKU_UPLOAD_MAX_UNPACKED_MB` (default **4096** MB —
  total unpacked bytes), 500 file entries, 10 000 total entries;
  zip-slip (an entry resolving outside the target after
  `filepath.Clean`) rejects the whole upload with a named message.
  Archive lifecycle: the archive file itself stays in the target
  folder until full success, then is removed; any failure keeps it
  (+ whatever was already ingested) and the response is an error
  naming the first failure — a rescan converges the rest (ingest
  dedupes on stable ids).
- **Ingest**: new `scanner.IngestOne(ctx, store, dataDir, path,
  libID)` — `parseFile` (same tag stack), embedded art extracted
  to the data dir, one commit tx (upsert artist/album,
  `UpsertTrack`, `SetTrackArtists`, `SetScanFileMedia`), parent
  folder row upserted. The scanner's batch commit path is
  untouched; `IngestOne` is standalone (single-file, used by
  upload and podcast download). Parse failure → 400, written file
  removed. FTS follows via the existing DB triggers — the file is
  browseable + streamable + searchable immediately, no rescan.
- **Post-scan passes on ingest (delta v1.27)**: after the commit,
  `IngestOne` re-runs the scanner's post-scan passes scoped to the
  ingested album under the engine's `writeMu` — the album
  aggregate (`songCount`, `duration`, `size`, `genre`, year,
  display artist, compilation) is recomputed from the real
  committed rows (the `CreateAlbum` zero row is replaced without a
  rescan) and the cover chain resolves the album's + scoped
  artist's cover from the materialized art. Failure = warn log,
  never an error response (the file is committed; the next scan
  converges). The ingest also invalidates the per-user metadata
  cache entries for the new track, its album and the credited
  artists (same convention as the mutation handlers), so a view
  served just before the upload does not stay stale.
- **`album`/`artist` params**: accepted, ignored (1.0).
- **Response** (delta v1.29): `upload.view` answers
  `upload: { upload: [...], skipped: [...] }` — one `upload` entry
  per ingested file (a single-file upload carries exactly one) and
  one `skipped` entry (`name` + `reason`) per dropped archive
  entry.

### 2.5 Podcasts (RSS worker)

Existing: `podcast_channel` / `podcast_episode` tables,
getPodcasts/getNewestPodcasts/delete* handlers read real rows.
Gaps: `createPodcastChannel`, `refreshPodcasts`,
`downloadPodcastEpisode` are stubs; no RSS parsing, no download
manager.

Locked behavior:

- **IDs** (deterministic, idempotent re-adds): channel id =
  `stableID("podcastchannel|" + lower(feedURL))`; episode id =
  `stableID("podcastepisode|" + lower(enclosureURL))`.
- **`createPodcastChannel?id=<url>`**: http/https required else
  400. Feed fetched (15 s timeout, 5 MB body cap) and parsed as
  RSS 2.0 + itunes namespace (`<itunes:title>`, `<itunes:author>`,
  `<itunes:image>`, `<itunes:duration>`; item `guid`, `title`,
  `pubDate`, `description` (CDATA ok), `enclosure` url/length/
  type). On success: channel row `status=completed`, episodes
  upserted `status=new` (≤ 100, newest `pubDate` first). On
  fetch/parse failure: channel row created `status=error` with
  `error_message`, response ok. Duplicate feed URL → 400.
- **`refreshPodcasts`**: synchronous re-fetch of every channel
  (sequential, 15 s timeout each), episode upserts (new episodes
  land `status=new`). **No background auto-refresh in 1.0**
  (cadence locked: manual only).
- **`downloadPodcastEpisode?id=<ep>`**: episode must exist (404);
  `status` new or error → set `downloading`; response ok
  immediately. A background worker (started at boot, like the
  M5 outbox worker) processes downloads **sequentially, 1 at a
  time**: downloads the enclosure to
  `<data>/podcasts/<channelID>/<episodeID><ext>` (extension from
  the content type, fallback `.mp3`; a non-audio content type →
  `status=error`). Size cap `ONZOKU_PODCAST_MAX_MB` default **500**.
  On success: `scanner.IngestOne` into the Podcasts library,
  `status=completed`, `media_file_id` + `stream_id` set (episode
  then streams via the normal `stream.view`). On failure:
  `status=error` (message in the server log; the user retries by
  calling download again).
- **Podcasts library**: `<data>/podcasts`, name `Podcasts`,
  created lazily on first channel creation (`UpsertLibrary` +
  grant to all users — the scanner-walk convention). Episode files
  live there, so they are browsable and streamable like any track
  (and a later rescan is idempotent: track id = `stableID` of the
  path, `scan_file` row present).
- **getPodcasts / getNewestPodcasts**: unchanged shape, now fed
  with real channels/episodes; `streamId` = `media_file_id` once
  completed, empty before.

### 2.6 DB (migration `013_shares_m6.sql` + PG `ddl.sql`)

- `share` table: add `password varchar(64) default '' not null`.
- Delta v1.28: `library` table: `user_id varchar(255) default ''
  not null` (`''` = shared, non-empty = the owning user's id) —
  SQLite migration `015_per_user_uploads.sql`; PG ddl.sql column +
  trailing `ADD COLUMN IF NOT EXISTS`. No FK (an owned library is
  dropped explicitly in deleteUser).
- No new tables (podcast, radio, share, `user_library_access`
  already exist).

## 3. Code layout

- `internal/server/user_management_handlers.go` — createUser
  library seeding; updateUser `id` access-set replace.
- `internal/server/sharing_handlers.go` — password param,
  `hasPassword`, public URL population.
- `internal/server/share_public_handlers.go` (new) — `/share/{id}`
  page, `getShare.view`, `shareStream.view`.
- `internal/server/upload_handlers.go` (new).
- `internal/server/internet_radio_handlers.go` — hardening;
  `media_retrieval_handlers.go` — station stream pass-through.
- `internal/podcast/` (new) — `feed.go` (RSS parse), `worker.go`
  (download manager), unit tests.
- `internal/scanner/ingest.go` (new) — `IngestOne`.
- `internal/db` — access-filter changes (tracks/albums/folders/
  artists/search), `SetUserLibraryAccess`, share password,
  podcast channel/episode repo ops (mostly present).
- `internal/config` — `ONZOKU_PUBLIC_URL`, `ONZOKU_UPLOAD_MAX_MB`,
  `ONZOKU_UPLOAD_FOLDER`, `ONZOKU_PODCAST_MAX_MB`.

## 4. Tests

- **Unit**: RSS parser (fixtures: itunes fields, CDATA, missing
  fields, >100 items, non-http URL); upload filename
  sanitize/dedupe; share password set/verify/clear + expiry;
  public URL builder; podcast worker state machine (transitions,
  size cap, non-audio content type, retry after error);
  `SetUserLibraryAccess` replace semantics; `IngestOne` on a
  temp file (SQLite).
- **Repo parity** (`TestRepoParity`, both engines): share
  password round-trip, access-set replace, access-filtered track
  reads (two users, disjoint libraries), podcast
  channel/episode upsert + delete.
- **Conformance** (new `m6-pass.sh` + `m6-pass-pg.sh`):
  1. **multi-user**: admin creates user B → B sees all
     libraries; `updateUser` restricts B to a subset → B's
     `getMusicDirectory` / `getSong` / `stream` / `search2`
     reflect only that subset, A unaffected; stats isolation:
     B's scrobble + star invisible to A, visible to B.
  2. **shares**: create share (2 tracks) → `getShares` url;
     logged-out `getShare` + `shareStream` (bytes match the
     file); wrong password → 400; expired → 404; password set /
     cleared via `updateShare`; `deleteShare` → 404;
     `visit_count` increments (once per 60 s).
  3. **radio**: CRUD happy path; empty name/streamUrl → 400;
     unknown update/delete → 404; `stream.view?id=<station>`
     proxies a mock HTTP audio server (bytes + content-type).
  4. **uploads** (delta v1.28 per-user targets + delta v1.29
     archives): upload into the
     ROOT of a shared library → per-user subfolder
     `<lib>/Uploads/<user>/` (bytes match); upload without `sid`
     → private `<user>'s uploads` library created (DB asserts:
     name + `user_id` owner), file at the private lib root,
     invisible to the restricted user B (getMusicFolders +
     getSong 404); `onzoku/library` list carries the `owner` field;
     collision → `name (1).ext`; bad extension → 400 + no file;
     over-cap → 400 + no file (small cap via env); file
     browseable, searchable, streamable; tags parsed;
     **v1.29 archives**: a zip with an album subdirectory
     unpacks into the per-user subfolder with structure
     preserved (bytes match), audio ingested per file (one
     `upload` entry each), non-audio reported in `skipped[]`
     with a reason (not kept), the archive file removed on
     full success; a zip-slip `../` entry -> 400 + named
     message + no escape + archive kept.
  5. **podcasts**: mock RSS server (channel + 2 episodes) + mock
     enclosure server → create channel → episodes visible
     (`getPodcasts` includeEpisodes); download episode → file on
     disk, `status=completed`, streams; refresh picks up a 3rd
     episode; duplicate feed URL → 400; dead feed URL → channel
     `status=error` + message.

## 5. Owner manual test (pending)

Per tech-spec M6 block:

- **Dino + curl:** create second user (admin) → login as both →
  library access respected; stats isolated.
- **Dino:** create share → open URL in a browser (logged-out) →
  streams; expiry/password variants.
- **Dino:** add podcast feed → episodes appear → play; radio
  station CRUD + stream.
- **Dino:** upload a file (folder target + default folder) →
  appears in the library and streams; bad extension rejected;
  >500 MB rejected.

## 6. Result (2026-11-13)

Code complete, conformance green on both engines. Owner manual
pass (§5) still pending.

- **Unit:** `go test -tags sqlite_fts5 ./...` fully green (both
  engines via `ONZOKU_PARITY_PG_DSN`) — new coverage for the RSS
  parser (itunes fields, CDATA, missing fields, >100 items,
  non-http URL), upload filename sanitize/dedupe, share password
  set/verify/clear + expiry, public URL builder, podcast worker
  state machine, `SetUserLibraryAccess` replace semantics.
- **Repo parity:** `TestRepoParity` green on SQLite and Postgres —
  share password round-trip, access-set replace, access-filtered
  track reads (two users, disjoint libraries), podcast
  channel/episode upsert + delete.
- **Conformance:** `m6-pass.sh` (SQLite) and `m6-pass-pg.sh`
  (Postgres) **70/70 each, 0 fails**, stable across repeat runs —
  all five §4 phases: multi-user (14 checks), shares (17),
  internet radio (8), uploads (10), podcasts (16), plus boot/scan
  (5).
- **Regression sweep on touched shared code:** `m1-pass.sh` /
  `m1-pass-pg.sh` **57/57 each**, `m5-pass.sh` / `m5-pass-pg.sh`
  **47/47 each**, `go vet` clean.
- **Tooling (conformance harnesses):** self-boot harnesses
  `pkill -x onzoku` at boot, which is process-global — two runs
  started at once SIGTERM each other's in-flight server. Seen live
  during the regression sweep: an m5-pass-pg run lost 21/47 checks
  after a sibling m6-pass.sh killed its server 23 s in. Fixed by
  serializing all self-boot conformance harnesses (m1–m6, both
  engines, plus manual-pass.sh and conformance.sh) on a shared
  `flock` (/tmp/opencode/onzoku-conformance.lock) — concurrent
  invocations now queue instead of clobbering.
- **Bugs found + fixed during verification:**
  1. **Multipart uploads 100% broken (both engines):**
     `subsonic.ParseParams` called only `r.ParseForm()`, which
     never parses a multipart body — no auth fields reached the
     handler, so every `upload.view` returned code 10 (and XML
     errors, since `f=json` was never seen). Fix: call
     `ParseMultipartForm` first (tolerating `ErrNotMultipart`),
     then merge `MultipartForm.Value` into `r.Form` so query,
     urlencoded, and multipart fields form one view
     (params.go). Go 1.26 fact verified in isolation:
     `ParseForm` alone leaves `Form`/`PostForm`/`MultipartForm`
     empty for multipart requests.
  2. **`getArtists` lost "Various Artists" (m1 regression, both
     engines):** the new `artistVisible` access filter (this
     milestone) only counted `media_file_artists` rows, but
     compilation tracks carry VA solely as album artist
     (`album.album_artist_id`), so VA was filtered out. Fix: the
     predicate now also matches the album artist of any album in
     an accessible library (repo_artists.go, all four call sites).
  3. **Share expiry + all PG time columns zone-skewed (Postgres
     only, host-TZ dependent):** two compounding pgx v5 issues.
     (a) The DDL used `timestamp` (no-tz): pgx's
     `pgtype.Timestamp` codec encodes a `time.Time` with its local
     wall clock ("time zone will be ignored when encoding") but
     decodes the naive value as UTC — on a UTC+8 host every
     Go-written timestamp came back +8 h (an `expires` one hour
     in the past still compared as future, so expired shares
     stayed live). Fix: all 46 PG time columns are now
     `timestamptz` (ddl.sql), which round-trips the absolute
     instant in UTC. (b) Scanned `timestamptz` values were
     returned in the process's local zone (`TimestamptzCodec.
     ScanLocation` defaults nil → `time.Unix` local), so PG and
     SQLite rendered the same instant with different zones.
     Fix: `Open` pins `ScanLocation` to `time.UTC` via
     `stdlib.OptionAfterConnect` (postgres.go), so both engines
     hand back identical time.Time values and wire formats.
     Existing PG data dirs with tables created before this change
     keep the old naive `timestamp` columns (the DDL replay is
     `CREATE TABLE IF NOT EXISTS` and never alters existing
     columns) — rebuild them, or
     `ALTER TABLE <t> ALTER COLUMN <c> TYPE timestamptz USING <c> AT TIME ZONE 'UTC'`.
     Every database that currently holds data (harness legs +
     onzoku_parity) was rebuilt with the new DDL; the dev
     environment runs SQLite (data/onzoku.db), unaffected.
  4. **SQLite concurrent-scan flake (pre-existing):** parallel
     scans occasionally hit "database is locked" — root-caused to
     deferred read/write lock escalation under WAL; fixed with
     `_txlock=immediate` in the SQLite DSN (verified 0/8020 vs
     1/8020 busy errors), with a permanent regression test
     (`concurrent_scan_test.go`, 250-iteration stability run).
  5. **Search param name (both engines, pre-existing):**
     `search2`/`search3` read `query`, but the OpenSubsonic
     parameter is `q`. Fixed in searching_handlers.go.
- **Out of scope 1.0** (locked §2): podcast auto-refresh, video
  podcasts, share file-list editing, per-share per-user stats.


## 6.1 Result (delta v1.28 — per-user upload libraries, 2026-11-21)

Code complete, conformance green on both engines.

- **Unit:** `go test -tags sqlite_fts5 ./...` fully green (12
  packages) — new `v128_test.go`: private-lib creation (name +
  `user_id` owner + file at lib root), owner-only visibility
  (other user's getSong -> 70), per-user subfolder landing for a
  shared-lib-root upload (two users, no collision), updateUser
  keeps the own lib, deleteUser drops the owned row.
- **Conformance:** `m6-pass.sh` + `m6-pass-pg.sh` rewritten for
  v1.28 phase 4 — **76/76 each, 0 fails** (was 70/70; the new
  asserts: per-user subfolder landing + bytes, private-lib DB
  asserts, bob-can't-see via getMusicFolders + getSong, `owner`
  field on the `onzoku/library` list).
- **Bugs found + fixed during verification:**
  1. **Touch-rename hazard (repo):** `upsertLibrary`'s
     rename-on-touch path would rename an owned library to the
     directory basename on any walk of `users/` ("bob's uploads"
     -> "bob"). Fix: the touch path reads the existing row's
     name + `user_id`; owned libs are never renamed, shared libs
     only touch when the name actually differs.
  2. **Scanner walk leak (scanner.go):** the walk granted every
     user every library on (re)scan — a forced rescan would leak
     a private upload library. Fix: owned libs grant the owner
     only.
  3. **Conformance harness (PG leg):** `select id from user` —
     bare `user` does not resolve as a table name in Postgres (it
     is a built-in). Fix: quote the identifier (`"user"` — valid
     in both engines).

## 6.2 Result (delta v1.29 — archive + multi-file uploads, 2026-11-21)

Code complete, conformance green on both engines.

- **Unit:** `go test -tags sqlite_fts5 ./...` fully green (12
  packages) — new `v129_test.go`: zip unpacks in place with
  structure preserved (audio ingested + `.lrc` sidecar lyrics
  ingested + art kept + README/nested.zip skipped-not-kept +
  archive removed on full success), tgz multi-track deterministic
  ingest order, zip-slip `../` rejected (nothing escapes, archive
  kept), unpacked-MB cap rejects the whole upload (archive kept),
  per-file cap skips + reports the entry (rest still lands), tar
  symlink reported + never followed, corrupt audio removed after a
  failed ingest with the archive kept.
- **Conformance:** `m6-pass.sh` + `m6-pass-pg.sh` v1.29 phase 4
  archive legs added — **82/82 each, 0 fails** (was 76/76; the 6
  new asserts per engine: archive ok, both audio files ingested
  (2 `upload` entries), unpacked in place with bytes match,
  non-audio skipped-not-kept + archive removed on full success,
  `skipped[]` reports the entry with a reason, zip-slip `../` → 10
  + named + no escape + archive kept).
- **Response rework (breaking, both legs):** `upload.view` now
  answers `upload: { upload: [...], skipped: [...] }` (was a single
  `upload` object). Single-file uploads carry exactly one `upload`
  entry, so the payload stays honest for both paths. `types.Upload`
  is unchanged; new `types.UploadSkipped` + `types.UploadResult`.
  The panel's Uploads page renders the per-file rows + the skipped
  table. m6 jq paths and the v127/v128 unit tests updated to
  `upload.upload[0]` / `firstUploadV127`.
- **Config:** new `upload.maxUnpackedMB` (env
  `ONZOKU_UPLOAD_MAX_UNPACKED_MB`, file `upload.maxUnpackedMB`,
  default **4096** MB) — total unpacked bytes per archive. Fixed
  caps: 500 file entries, 10 000 total entries per archive. Per-file
  cap reuses `upload.maxMB` (an over-cap archive entry is skipped +
  reported, not an error).
- **Formats:** stdlib-only — zip, tar, tar.gz/`.tgz`, tar.bz2/
  `.tbz2` (`archive/zip`, `archive/tar`, `compress/gzip`,
  `compress/bzip2`). `.txz`/xz is recognized and rejected with a
  specific message (xz is not in the Go stdlib and
  `golang.org/x/z` is unreachable in this build) — the documented
  deviation from the originally approved format list.

 ## 6.3 Result (delta v1.30 — relative-path, duplicate-library, deleted-file fixes, 2026-11-21)

Code complete, conformance green on both engines.

- **Root cause (verified):** `config.json` ships `paths.data: "./data"`
  (relative) → resolved against the server cwd; `ensureUserUploadLibrary`
  stored the relative root as a library row; a library manually added
  from the panel at the same directory (absolute) became a second,
  duplicate row; files deleted from disk kept their `media_file` rows
  because (a) `IngestOne` never wrote a `scan_file` manifest row for a
  file no scan ever walked (it only ran `SetScanFileMedia`, an UPDATE
  that touched nothing for uploads) and (b) `Force` clears the library
  manifest before the scan, so the diff's gone-set was empty. Deletion
  cleanup is per-owning-library by design — force-scanning a different
  library cannot remove another library's rows.
- **Fix A (config):** `config.Load()` applies `filepath.Abs` to
  `data`, `transcode`, and every library path before validation and
  `MkdirAll`.
- **Fix B (dedupe):** `ensureUserUploadLibrary` Abs-ifies the target
  and looks it up via new `ScannerRepo.LibraryIDByPath`; a pre-existing
  library row at that path is reused (grant access only) — name and
  ownership untouched, no duplicate row.
- **Fix C (boot normalization):** new `internal/db/normalize.go` —
  `Store.NormalizeRelativeLibraryPaths` (idempotent; one transaction
  per relative-root library: rewrite the library path, folder rows
  under it including the root's parent row, media-file paths + folder
  ids, and scan-manifest paths to absolute). Hooked in `server.go`
  before the scanner starts; warn-on-failure, count logged.
- **Fix D (deletion reconciliation):** `IngestOne` now upserts the
  ingested file's `scan_file` row (real mtime + size from the
  parse-time stat) inside its commit transaction; `diff()` additionally
  treats a `media_file` row with no manifest row and no walk hit as a
  delete (zero (size,mtime) key — it can never pair into a false move).
  A file deleted from disk converges to error 70 on the next scan of
  its owning library — force or incremental.
- **Fix E (panel):** the Uploads page gains per-row **Scan** (force the
  owning upload library via `onzoku/scan` `action=force`) and **Remove**
  (`onzoku/library` `action=remove`) buttons.
- **Unit:** `go test -tags sqlite_fts5 ./...` fully green (12
  packages) — new `v130_test.go` (pre-added-library dedupe + keep-
  ownership; relative-path normalization) + `diff_test.go` (media-only
  orphan deletes; mixed with manifest rows; no false move with a walked
  file; on-disk orphan re-added, not deleted).
- **Conformance:** `m6-pass.sh` + `m6-pass-pg.sh` v1.30 legs added —
  **90/90 each, 0 fails** (was 82/82; the 8 new asserts per engine:
  panel pre-add of a user's future private dir, sid-less upload reuses
  the one row at the path, pre-registered library keeps shared
  ownership, file lands at the library root, force scan of the owning
  upload library, file deleted from disk + force scan → getSong 70,
  `onzoku/library` remove unregisters the library, user back to their
  shared folders only).
- **m5 sanity:** `m5-pass.sh` + `m5-pass-pg.sh` still **50/50 each**
  (the `IngestOne` manifest-row write is transparent to the
  Last.fm/scrobble path).

## 6.4 Result (delta v1.31 — owner-controlled global visibility of upload libraries, 2026-11-21)

Code complete, conformance green on both engines.

- **Owner intent (verbatim):** "users uploaded library should become
  like a normal library not through shares, it should appear in
  searches in the home page and shit. act like an actual library not
  just a share. thats why i told u a global toggle." The protocol has
  no global flag, so "global" = an access row for every user, driven
  purely by the `user_library_access` table that every visibility
  query already filters on. No new state, no second mechanism.
- **Owner endpoint:** `GET /rest/onzoku/uploadLibrary`
  (`onzokuUploadLibraryHandler` + shared `setLibraryGlobal` helper,
  upload_handlers.go) — the caller's own private upload library.
  Bare call = `action=status` (an empty action is defaulted, not
  rejected with 10): `{id, name, path, owner, shared, songs,
  accessCount, userCount}`, `shared` true only when EVERY user
  holds a row; no upload yet → ok with no payload. `action=share`
  grants every user (the library then behaves exactly like a
  shared library for them: home folders, search2, browse,
  getSong, stream). `action=unshare` strips every row except the
  owner's. Unknown action → 10; share/unshare with no library → 70.
- **Admin side:** `onzoku/library` gains `action=share` /
  `action=unshare` (admin_handlers.go, same helper; `lib.UserID`
  as owner). Unknown id → 70.
- **Repo:** `RevokeLibraryAccessForAllExcept(libraryID, keepUserID)`
  (keeps the owner's row; a missing row is a no-op) +
  `CountLibraryAccess(libraryID)` in repo_users.go.
- **Cache invalidation (the real bug the unit test caught):** the
  per-user track/album/artist metadata LRU (`track:<user>:<id>`
  keys, no TTL) kept serving a cached `getSong` after unshare —
  a user still streamed a track after it went private. Unshare now
  deletes the entries for every user who lost access (NEW
  `TrackRepo.ListLibraryTrackRefs` — all track rows of the library
  regardless of access; the middleware already re-reads access rows
  per request, so list endpoints were never stale). `updateUser`'s
  per-user checkboxes have the same pre-existing gap; v1.31 covers
  the owner/admin global toggle, which is the hot path.
- **Panel:** Uploads page row gains **Visible to all** / **Private**
  buttons (admin-side of the same actions) + the `onzoku/library`
  JSON-shape fix at the 3 parse sites (list response nests
  `onzokuLibraries → onzokuLibrary[]`; the panel read one level too
  shallow and always rendered `[]`) + Users page gains a **New
  user** form (username/password/optional email →
  `createUser.view`; grants stream + settings roles and shared
  libraries only, as the API defines).
- **Unit:** `v131_test.go` `TestUploadLibraryOwnerGlobalToggle` —
  private-by-default; owner share → carol's folders + getSong ok;
  status counts (4 users incl. the boot admin); unshare → carol 70
  immediately + owner keeps; admin share/unshare; unknown id 70;
  no-upload status/share. `go test -tags sqlite_fts5 ./...`
  12/12 green.
- **Conformance:** `m6-pass.sh` + `m6-pass-pg.sh` v1.31 legs added —
  **114/114 each, 0 fails** (was 90/90; 24 new asserts per engine:
  upload library owned by bob; erin (createUser, shared-only
  grants) sees the 2 shared libs not bob's; erin getSong/stream
  70 private-by-default; owner share → erin sees + streams
  bytes-match + status accessCount 1/3 → 3/3; unshare → erin
  immediately 70, bob ok; admin share/unshare round-trip; unknown
  id 70; no-upload ok/70; cleanup remove + bob back to lib1).
  PG gotcha fixed in the leg: `user` is a reserved keyword in
  Postgres — the ownership probe queries `"user"` (quoted), which
  SQLite accepts too.
