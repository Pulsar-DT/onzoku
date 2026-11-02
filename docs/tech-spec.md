# Lyra (provisional name) — OpenSubsonic Media Server
## Technical Specification

> Status: **LOCKED v1.0** — locked 2026-11-02 (v0.9 draft 2026-11-01,
> §8/§1/§9 synced to the unified admin model from mockup rounds 16–17)
> + **delta v1.1** (2026-11-02, additive — 1.0 scanner moods §5.2,
> optional AcousticBrainz enrichment §5.8; P2 AudioMuse-AI integration
> model §13);
> + **delta v1.2** (2026-11-02, additive — M0 spec slice at
> `docs/milestones/m0-foundation.md` + M0 process deltas: CI-automated
> container smoke, M0 owner pass on the local binary, git paused per
> owner);
> + **delta v1.3** (2026-11-03, additive — music upload: 1.0 scope,
> §5.9 design, `upload` registration, M6 milestone);
> implementation starts on owner signal at M0 (Lyra is pre-production
> until then)
> Date: 2026-11-02
> Source of truth: this spec supersedes the planning writeup
> (`~/.opencode/plan/lyra-server-writeup.md`); the client contract is the
> frozen `greenfield/docs/tech-spec.md` v1.0.

---

## 1. Product definition

**Lyra** is a single-binary Go server: an **OpenSubsonic-compatible media
server** with a real scanner, FFmpeg transcoding, lyrics providers,
scrobbling integrations, and the client's admin panel served at `/admin/`
(the same panel, bundled in). It is the primary
target server for the **greenfield** Flutter client (repo `greenfield`,
spec frozen v1.0), but must work against **any** OpenSubsonic client —
the existing `Dino` (Expo) and `dino-desktop` (React/Electron) apps are the
test harness during the server phase.

- **Greenfield, not a port:** `dinosonic` (Deno) is a **behavioral reference
  only** — its `MediaScanner.ts` jank list is the anti-requirements, and its
  admin panel / transcoding / lyrics behavior is consulted for *what a
  feature should do*. Nothing is ported.
- **Pre-production:** spec first; implementation starts on the owner's
  signal at M0. Dinosonic keeps developing in parallel.
- **One binary, one build:** the admin panel (web build of the client's) is
  `go:embed` at `/admin/` into every build (no lite/full variants).
  Estimated binary 15–25 MB (mattn sqlite + go-taglib cgo; FFmpeg is an
  external exec, not linked).

### Identity

| Item | Value |
|---|---|
| Server name | **Lyra** (provisional placeholder — same rename batch as the client) |
| Module | `github.com/ctag07/Lyra` |
| Versioning | `0.0.x` per milestone → **`1.0.0` at M8** |
| Default port | **4100** (replaces the `5972` placeholder; matches deployment shown in client mockups) |
| Default data dir | `./data` (SQLite DB, cover cache, transcode cache, logs) |
| API token client name (`c=`) | `Lyra` (admin API uses `LyraAdmin`) |
| Naming constants | single rename-cheap block in `internal/identity/` — server name, `c=` values, deep-link strings, `/admin/` path |

---

## 2. 1.0 scope — LOCKED (decided 2026-11-01)

**In 1.0:**

- Library scan + tag parsing + FTS search (§5)
- Streaming: **raw + FFmpeg transcode** (`maxBitRate`/`format`, `transcodeOffset`) (§6)
- Cover art: embedded → folder art → **CAA fill only (last resort, never
  overwrites local art)**; resize tiers **120 / 220 / 384** (§5.5)
- Structure 100% from local tags — **no MBZ lookups in 1.0** (CAA uses MBZ
  only to *find* a release for art, never to touch structure/info)
- Playlists · stars / ratings · local play stats
- **All 3 auth modes** (API token, `md5(password+salt)`, legacy `u/p`) +
  **API keys with deep linking** (§4.1)
- Lyrics: embedded (USLT/SYLT/LRC) + `.lrc` sidecars + **LRCLIB / Musixmatch
  providers** + `songLyrics` extension — line types + **v2 karaoke** (§7)
- `startScan` / `getScanStatus` with **true progress** (persisted, resumable)
- **Multi-user** — user management, per-user permissions / libraries / stats
- **Scrobbling: local history + `getScrobbles` · Last.fm (OAuth, async
  scrobble, loved sync) · ListenBrainz**
- **Shares** (public URLs, optional expiry/password)
- **Podcasts** (RSS worker, episode downloads)
- **Internet radio** (station CRUD)
- **Uploads** (`upload.view` — client uploads audio files into a folder;
  ingested through the scanner stack, §5.9)
- **Similar tracks: `getSimilarSongs2`** (tag-based, in-process) — the
  client's instant-mix/auto-extend path. `getSonicSimilarTracks`
  (AudioMuse) is **not in 1.0** — client falls back to `getSimilarSongs2`.
- **Admin surface (locked):** **one admin panel — the client's — two
  hosts.** The panel is the greenfield client's admin UI (entered only via
  Settings → [server] → **Server admin**, shown when the server advertises
  the Lyra extension **and** the account is `isAdmin`); the **server
  bundles a web build of the same panel** and serves it at `/admin/`
  (`go:embed`, always present). One area set, same names and order, both
  hosts: **Overview · Scan · Users · Keys · Integrations · Transcode ·
  Logs** — the web host shows the five ops essentials (Overview · Scan ·
  Users · Keys · Logs); the client shows all seven. Chrome is identical on
  every surface — Lyra logo, **‹ Exit admin** row below it, area nav,
  server chip; exit is host-provided (client: back to the app exactly where
  you left off; web: server root). **One admin API, no logic in the
  panel.** Bundling = version lock: the panel the server serves is the
  panel of its own build, never out of sync with its admin API (§8).
- Version: 0.0.x during development → **1.0.0 at M8**

**Out of 1.0 (dormant routes/tables, light up later):**

- **Jukebox** — definitely later, with a proper design pass (dinosonic's was
  janky; do not port it)
- HLS + captions · chat (route registered, stays stubbed)
- Spotify covers · `sonicSimilarity` (AudioMuse — integration model
  locked, §13; P2)

---

## 3. Current state → target

The existing `lyra/` codebase (Go 1.25, ~5,000 lines, 65 files) is the
**starting point, not a rewrite base**. Verified 2026-11-01:

### 3.1 What's real (keep)

- **Route surface complete on paper** — ~80 routes in
  `internal/server/routes.go:11-119` (full Subsonic + OpenSubsonic core).
- **Auth — all three modes work**: encrypted passwords
  (`subsonic/auth.go:30-51`), salted-MD5 tokens (`auth.go:90-93`), **API
  keys** — hashed storage, expiry, auth-result caching
  (`system_handlers.go:42-63`, `middleware.go:25-35`). `apiKeyAuthentication
  v1` advertised.
- **DB schema is good** — 9 embedded `.sql` migrations
  (`internal/db/schema/`): core library/folder tree · normalized
  artists/albums · `media_file` with audio specs + replay gain +
  `embed_art_path` · users + props + api keys + library access · playlists ·
  interactions (stats/scrobbles/shares) · **FTS5** · internet radio +
  podcasts. Migration runner with `schema_migrations` ledger.
- **Response layer**: XML/JSON/JSONP negotiation, error envelope, LRU image
  cache with HIT/MISS headers.
- **Stream/download**: real file serving with Range support.

### 3.2 What's stub (to be filled, per milestone)

| Area | State | Milestone |
|---|---|---|
| Scanner | Zero `Walk`/`WalkDir` — both handlers 2-line fakes | M1 (v1) → M2 (complete) |
| Ingestion | No path for data to enter the DB | M1 |
| Tag parsing | No metadata library | M1 |
| Transcoding | Raw passthrough; FFmpeg configured, never executed | M3 |
| Lyrics | Skeleton; no line types, no v2, `enhanced` never read | M4 |
| Cover resize | `size` used only in cache key | M2 |
| Podcasts | Tables + routes, no RSS worker | M6 |
| Scrobbling | Local table only; `getScrobbles` not registered | M5 |
| Multi-user API | Tables exist; admin endpoints thin | M6 |
| Admin API + bundled client panel | None | M7 |
| Ops | **0 tests, no CI, no Dockerfile, no Makefile, no flags, no graceful shutdown** | M0 |
| Config | Hardcoded `./config.json`, auto-generated defaults, no env vars | M0 |

### 3.3 Bugs fixed in M0

1. `routes.go:98` — `rest/getChatMessages.view` missing leading slash →
   dead route.
2. Two SQLite drivers — drop unused `modernc.org/sqlite`; keep
   `mattn/go-sqlite3`.
3. Filename typos — `reponder.go` → `responder.go`,
   `media_retreival_handlers.go` → `media_retrieval_handlers.go`.

### 3.4 Missing registrations (add as the feature lands)

`getScrobbles` (M5) · `getSonicSimilarTracks` / `findSonicPath`
(only when AudioMuse is linked — P2, §13; they replace the earlier
placeholder name `getSonicSimilarity`) ·
`getJukeboxStatus` / `userPresence` / `getLyricsByArtist` (with their
features; `getLyricsByArtist` is part of the songLyrics extension family →
M4) · `upload` (M6, §5.9).

---

## 4. Architecture

### 4.1 Stack

| Concern | Choice | Notes |
|---|---|---|
| Language / runtime | Go (current module, 1.25) | single binary |
| Database | SQLite — `mattn/go-sqlite3` (cgo) | existing 9-migration schema + new migrations for scan state |
| HTTP | existing stdlib router surface | no framework change |
| Tag parsing | **go-taglib** (cgo, libtag) | tags, pictures, USLT/SYLT, replay gain |
| Audio probe | **avo** | duration/sample rate/bitrate/channels/bit depth without full-file reads |
| Image resize | **imaging** | cover tiers 120/220/384 |
| Transcoding | **FFmpeg** — external `exec`, binary on PATH or `LYRA_FFMPEG_PATH` | never linked |
| Caching | `maypok86/otter` LRU (existing) + disk caches | images, transcode, provider lyrics |
| Admin panel (web) | web build of the client's panel, `go:embed` at `/admin/` | bundled at build time (M7) |
| Docker | `CGO_ENABLED=1` static build | boring, well-trodden |

### 4.2 Target layout (evolves from current, no restructure)

```
cmd/lyra/                     # main, flags, graceful shutdown
internal/
  server/                     # routes + handlers (current)
  subsonic/                   # auth, response envelope (current)
  db/                         # repos + schema/ migrations (current)
  scanner/                    # M1/M2 — walk/diff/work-items/state
  ingest/                     # tag parse + probe + commit (go-taglib/avo)
  stream/                     # M3 — FFmpeg pipeline, profiles, cache
  cover/                      # M2 — chain, tiers, CAA fill
  lyrics/                     # M4 — parsers, providers (LRCLIB/Musixmatch)
  scrobble/                   # M5 — local, Last.fm, ListenBrainz
  admin/                      # M7 — admin API + log ring buffer
  config/                     # M0 — env + file + defaults
  identity/                   # naming constants block (rename-cheap)
  webadmin/                   # M7 — go:embed build output (web build of the client panel; source lives in the client)
docs/
  tech-spec.md                # this file
  conformance/                # curl-based conformance script + fixtures
```

### 4.3 Configuration & environment (redesigned in M0)

Replace the hardcoded `./config.json` with: **defaults → config file (JSON,
optional) → `LYRA_*` env vars (win)**, plus CLI flags for the few things
that matter at launch.

| Setting | Env | Default | Notes |
|---|---|---|---|
| Listen host / port | `LYRA_HOST` / `LYRA_PORT` | `0.0.0.0` / **4100** | |
| Data dir (DB, caches, logs) | `LYRA_DATA` | `./data` | |
| Libraries (initial) | `LYRA_LIBRARIES` | — | comma-separated absolute paths; DB remains source of truth after first run (admin API adds/removes) |
| Log level | `LYRA_LOG_LEVEL` | `info` | `debug/info/warn/error` |
| Scan workers | `LYRA_SCAN_WORKERS` | CPU count | §5.3 |
| Auto-scan interval | `LYRA_SCAN_INTERVAL` | `0` (off) | seconds; per-library override in admin |
| Inotify watcher | `LYRA_INOTIFY` | `off` | opt-in — flaky on network mounts (§5.3) |
| FFmpeg path | `LYRA_FFMPEG_PATH` | `ffmpeg` (PATH) | |
| Transcode cache dir/size | `LYRA_TRANS_CACHE_DIR` / `_SIZE` | `$DATA/transcode` / 1 GB | LRU eviction by age |
| Cover cache | `LYRA_COVER_CACHE_SIZE` | 512 MB | |
| Log ring buffer | `LYRA_LOG_RING` | 5 000 | lines, §8.4 |

**Graceful shutdown (M0):** SIGINT/SIGTERM → stop accepting → in-flight
streams finish or get 5 s grace → active scan persists state and pauses →
DB flushed → exit 0. A restart resumes any in-progress scan (§5.3).

**Structured logging (M0):** every line carries `time · level · component ·
message · kv`; feeds (a) stdout (Docker), (b) optional file, (c) the **log
ring buffer** consumed by the admin API + `/admin/` Logs area (§8.4).

### 4.4 New schema (on top of the existing 9 migrations)

- **`scan_file`** — the per-file manifest (path, type, mtime, size, track id
  link). Created in M1 with the first scanner; *every* later incrementality
  hangs off this table (decision: built from day one, not retrofitted).
- **`scans`** — persisted scan state per library: status, phase, processed,
  total, started/finished, error list (§5.3).
- **`transcode_profile`** + per-user/per-client overrides (M3).
- **`lyric`** — stored lyrics with **source** column (§5.6).
- **Integration link tables** (Last.fm / ListenBrainz per user, M5).
- Existing `share`, `internet_radio`, `podcast_*` tables are used as-is.

---

## 5. Scanner design — LOCKED (decided 2026-11-01)

The scanner is the part of dinosonic the owner considers most janky; this
is the from-scratch replacement design.

### 5.1 Architecture — three phases

1. **Walk + manifest** — `filepath.WalkDir` over each library; stat
   *everything* (audio, `.lrc` sidecars, folder art) into `scan_file`
   (path, type, mtime, size). No parsing. This pass defines the **true
   total** for progress.
2. **Diff → work items** — manifest vs DB:

   | Detected change | Work item | Cost |
   |---|---|---|
   | Audio file mtime/size changed | **full re-parse** (tags + probe + embedded art + embedded lyrics) | high |
   | `.lrc` appeared / changed / deleted beside a track | **lyrics refresh for that track only** — no audio re-read | trivial |
   | Folder art appeared / changed | **cover re-evaluation for that album** (new folder art replaces a CAA fill, never an embedded cover) | trivial |
   | File appeared | add | — |
   | File disappeared + appeared elsewhere with same size+mtime | **move** — keep track ID, all history preserved (content-hash tiebreaker) | — |
   | File disappeared, no match | delete (orphan cleanup removes cover *files* too, not just rows) | — |
   | Nothing changed | skip — file not opened | zero |

3. **Parse + commit** — worker pool (default = CPU count,
   `LYRA_SCAN_WORKERS`) executes work items; SQLite transactions in batches
   (~50 files per commit).

**Milestone split:** M1 ships *full scans only* (walk → stat → parse →
commit) built on the `scan_file` manifest from day one; M2 adds the diff →
work-item engine, move detection, sidecars, and multi-library.

### 5.2 Incrementality & identity

- **Skip key: (path, mtime, size)** — single open per file (parse reads
  stat from the same handle).
- **Move detection** — (size, mtime) match preserves track ID, stars,
  counts, scrobbles across folder reorgs; content hash as tiebreaker.
  (Dinosonic loses all of this on a move — the headline fix.)
- **Album identity: (album artist, album name), tag-based only** —
  same-named albums (deluxe/standard) merge; missing TPE2 can split.
  Accepted as standard tag-based behavior; no folder-override in 1.0.
- **Artists: structured parsing** — `feat.` / `ft.` / `with` etc. mark a
  *role* (featured), not a new artist; TPE2 = album artist; no union-hack of
  split-string + TPE array.
- **Formats:** flac, mp3, ogg, opus, m4a, aac, wav, aiff, **ape, wv, dsf**
  (hi-res extras included per owner).
- **Moods (delta v1.1):** the scanner is the only **1.0 writer** of
  `moods_json` — ID3 `TMOO` when present, else a small fixed
  genre→moods mapping (few dozen genres; unknown genre → empty). The
  column/API field already exist (`Media.Moods`, album `moods_json`,
  `ArtistInfo2.Moods`); previously nothing populated them.

### 5.3 Scan state, triggers, resumability

- Scan state **persisted in DB** (`scans`): status, phase, processed, total,
  started/finished, errors — **survives restart, resumable**.
- `getScanStatus` reports real progress:
  `{scanning, phase, processed, total, lastScan, errors}`.
- Triggers: `startScan` (client) + auto interval (`LYRA_SCAN_INTERVAL`,
  0 = off) + **inotify opt-in** (off by default) + **manual force-rescan
  per library** (admin API / panel).
- Known edge: a tag editor that preserves mtime *and* swaps
  size-identical tags is invisible → backstops are inotify (catches the
  write event) + force-rescan.
- **Multi-library**: each library walks/diffs/scans independently with its
  own status; per-user library access via existing `user_library_access`.

### 5.4 Stack notes

go.senan.xyz/taglib (TagLib 2.1.1 embedded Wasm via wazero — pure Go, no
cgo) for tags/pictures/USLT/replay gain **and** probe (duration/bitrate/
rate/channels/depth via `ReadProperties`) · imaging for cover resize (one
original + pre-generated 120/220/384 tiers) · Docker static cgo build
(cgo remains only for the SQLite amalgamation).

> **Delta v1.4 (2026-11-03, M1 build):** the original "go-taglib (cgo,
> libtag) + avo" plan is superseded. The canonical libtag Go binding
> (`vbatts/go-taglib`) is an unmaintained 2012 clone, and no current
> `avo` module exists at the recorded path. The modern TagLib binding
> `go.senan.xyz/taglib` (sentriz/go-taglib) embeds TagLib 2.1.1 as Wasm:
> zero new C dependencies, no libtag build step in Docker, and
> `ReadProperties` covers the probe the avo dep was for. Confirmed by
> the M1 flac parse spike (tags, properties, embedded-image
> read/write all green).

### 5.5 Cover art (per locked art-fill-only decision)

Chain: **embedded front cover → folder art (`cover.jpg`, `folder.*`,
`front.*`, …) → CAA fill only when nothing exists**. Local always wins;
**no source-priority scoring** (the dinosonic bug where a 3000px CAA
vinyl-photo outscores a 1000px embedded official). Orphan cleanup deletes
files *and* rows. Artist cover = most-frequent album cover. **CAA fill is
album-only** and runs as a **separate background phase after the scan** —
rate-limited, parallel, cached; never a serial HTTP tail blocking scan
completion. Served via `getCoverArt?size=` tiers 120/220/384
(pre-generated; larger `size` requests downscale from 384).

### 5.6 Lyrics (ingestion side)

- Ingest: embedded USLT/SYLT + `.lrc` sidecars (same stem,
  case-insensitive). **Sidecar wins over embedded** (explicit per-file
  choice).
- Every stored lyric records its **source**
  (`embedded` / `sidecar:<path>` / `provider`) → deleting a `.lrc` falls
  back correctly; changing one refreshes only that track's lyrics.
- Provider lyrics (LRCLIB/Musixmatch, §7) are the last fallback, only when
  the track has neither embedded nor sidecar.

### 5.7 Dinosonic jank → fix map

| # | Dinosonic jank | Lyra fix |
|---|---|---|
| 1 | Fake progress (totalFiles == count) | True total from walk phase; phase + processed/total in persisted scan state |
| 2 | Serial parse, full-file reads | Worker pool + avo probe (no full read for duration) |
| 3 | mtime-only incremental, double open | (path, mtime, size) key, single open, inotify + force-rescan backstops |
| 4 | Multi-artist string-split union hack | Structured artist/featured parsing |
| 5 | Album merge/split edge cases | Accepted (tag-based, standard); no folder override in 1.0 |
| 6 | KV read-modify-write per track, unbounded song[] | Normalized SQLite schema, batched transactions |
| 7 | Full-DB-walk cleanup every scan | Per-scan diff from manifest; cleanup = manifest vs DB only |
| 8 | Orphaned cover files leak on disk | Cleanup deletes files + rows |
| 9 | Source-priority cover scoring | Chain with local-always-wins, no scoring |
| 10 | Serial MBZ/Last.fm/Spotify tail | CAA fill only, background phase, rate-limited, parallel |
| 11 | History lost on file move | Move detection, ID + history preserved |
| 12 | In-memory scan state | Persisted, resumable scan state |

### 5.8 Mood enrichment (optional, config-gated, off by default — delta v1.1)

1.0 ships the tag/genre moods from §5.2 only. As an **opt-in background
phase** (same pattern as CAA fill — runs after the scan, rate-limited,
parallel, never blocks scan completion):

- **AcousticBrainz** via the MusicBrainz recording IDs the CAA phase
  already resolves: per-recording acoustic features (valence/arousal,
  energy, danceability) mapped into the same small mood vocabulary
  (Navidrome-style). Public API, no auth beyond a rate limit.
- **AudioMuse-AI** (P2, §13) — when linked, its per-track mood/axis data
  takes precedence over AcousticBrainz values.

Enriched values overwrite scanner-derived moods; a re-parse (tag change)
restores the tag/genre baseline, and the next enrichment run re-applies.

### 5.9 Music upload (`upload.view`, M6 — delta v1.3)

Standard OpenSubsonic `upload` (multipart POST; params: `file`, optional
`sid` target folder, optional `album`/`artist` hints). Behavior:

- **Auth:** any authenticated user (no extra permission in 1.0).
- **Target folder:** `sid` → that library folder; absent → a configurable
  default upload folder (default `<library>/Uploads`, created on first
  upload). A `sid` outside the library → standard error.
- **Filename:** sanitized (path separators and control chars stripped);
  collision → `name (1).ext` dedup, never an overwrite.
- **Format:** extension whitelist = the §5.4 scanner format list;
  anything else is rejected with a standard error, file not written.
- **Size cap:** `upload.max_mb` config (default **500 MB**); over the cap
  → error, temp file cleaned up.
- **Ingest:** once the write lands, parse through the §5.4 stack as a
  single file and commit its `media_file` + `scan_file` rows — the file
  is browseable/streamable immediately, no rescan needed. `album`/
  `artist` hints are ignored in 1.0 (local tags are truth).
- **Response:** standard `UploadResponse` (id + id3 fields populated from
  the parsed tags).

---

## 6. Streaming & transcoding (M3)

- **Raw:** existing `serveFile` (Range support kept).
- **Transcode:** FFmpeg external exec. Pipeline:
  `ffmpeg -i src [profile args] -f <container> pipe:1` → stream to client
  with correct `Content-Type`, `Accept-Ranges`, Range support, and
  client-disconnect → process kill.
- **Request resolution (the client's quality chip depends on this):**
  client sends `maxBitRate` (kbps) and/or `format`
  (`mp3|ogg|opus|aac|flac|...`).
  1. No `maxBitRate`/`format` → raw.
  2. `format` set → transcode to that format (best quality tier ≤
     `maxBitRate` if also set, else default tier).
  3. `maxBitRate` only → raw if source is playable at ≤ maxBitRate in its
     native format (opus/ogg/mp3/flac/aac); else transcode to the best
     profile at or under maxBitRate.
  The *effective* (format, bitrate) actually delivered is what the client's
  quality chip displays — the server must never silently under- or
  over-deliver vs the params.
- **Profiles:** built-in set (opus 96/128/160, aac 96/128/160, mp3
  128/192/320, flac copy) + admin-managed custom profiles (§8.2).
  **Per-user and per-client overrides** (dinosonic behavior kept):
  e.g. phone client → opus 96.
- **`transcodeOffset` extension:** seek/offset streaming —
  `-ss <offset>` before `-i` (fast seek); combined with Range on raw.
- **Transcode cache:** disk LRU (dir/size configurable §4.3), key =
  (track id, mtime, profile) → serves repeated/low-power clients without
  re-encoding; eviction by age; invalidated when the track re-parses.
- **Concurrent transcodes** bounded (default: workers); queue behind a
  busy profile.

---

## 7. Lyrics (M4)

- **Ingestion** per §5.6 (embedded USLT/SYLT + sidecar, source recorded).
- **Providers (last fallback only):** **LRCLIB** (public API, no key) and
  **Musixmatch** (owner-supplied API key, optional). Cache results
  (disk, per track + source version); rate-limit; failures fall through to
  "no lyrics" — never block a request on a provider.
- **`songLyrics` extension — full conformance:**
  - `getLyricsBySongId` + `enhanced` param
  - `getLyrics` (artist/text), `getLyricsByArtist`
  - **line types**: verse / chorus / bridge / intro / outro / instrumental
  - **v2 payload: token-level (karaoke) timing** — synced lines with
    per-token offsets, so the client can render word-level highlighting.
  - Payload source: sidecar/embedded LRC (synced or unsynced) → provider
    synced/unsynced → plain text. Line types derived from LRC `[...]`
    metadata tags / provider fields where present, else `unknown`.
- **Conformance proof:** the conformance script inspects real v2 payloads
  (old clients can't render them; the greenfield client will).

---

## 8. Admin API + admin panel (M7) — one panel, two hosts, LOCKED

One admin API, one panel (the client's), two hosts, no logic in the panel.

### 8.1 Access

- Any of the 3 auth modes; the account must carry the **admin** permission
  (existing `user_props`). `tokenInfo` already exposes it.
- **Client-side gating (greenfield spec delta):** the client shows
  "Server admin" (Settings → [server]) **only when** the server advertises
  the Lyra extension (below) **and** `isAdmin` — on any other server there
  is no admin surface anywhere in the app.

### 8.2 Lyra detection + admin API surface

- **Detection:** `getOpenSubsonicExtensions` advertises a
  **`lyra/v1`** extension (name + server version + capability list). This is
  the only thing the client probes; it doubles as the Lyra version signal.
- **Standard admin** (Subsonic): `createUser` / `modifyUser` / `deleteUser`
  with permission flags + `user_library_access` management.
- **Lyra-namespaced endpoints** (`/rest/lyra/…`, XML+JSON, admin only):
  | Endpoint | Purpose |
  |---|---|
  | `lyra/apiKey` (create / list / revoke; label + optional expiry) | same hashed, expiring, cached tokens the client + deep links use |
  | `lyra/scan` (trigger / status / force, per library) | drives the Scan area on both hosts |
  | `lyra/server` | version, uptime, DB size/FTS health, FFmpeg presence, library counts |
  | `lyra/logs` | ring-buffer query: level filter, text search, tail cursor, limit (§8.4) |
  | `lyra/logs/download` | current buffer as `.log` (plain text) |
  | `lyra/integrations` | Last.fm / ListenBrainz link-unlink per user (OAuth flows) |
  | `lyra/transcodeProfile` | CRUD custom profiles + per-user/per-client overrides |
  | `lyra/library` | list/add/remove/force-rescan (DB is source of truth) |

- **API key deep linking:** stream/download/cover URLs accept the API key
  directly (existing) — the client's `dino://add-server` / share deep links
  embed a scoped, optionally expiring key.

### 8.3 Web host at `/admin/` (bundled client panel)

- The panel is the client's admin UI (§1); the server bundles a **web build
  of it** and serves it at `/admin/` (`go:embed`, always present — single
  binary, version-locked to its own admin API).
- **One area set, same names and order on every surface: Overview · Scan ·
  Users · Keys · Integrations · Transcode · Logs.** The web host shows the
  five ops essentials: **Overview** (vitals, live scan card with
  phase/processed/total, server info) · **Scan** (per-library status /
  trigger) · **Users** (list) · **Keys** (quick create/revoke) · **Logs**
  (§8.4); the client shows all seven. Chrome is identical on every surface
  — Lyra logo, **‹ Exit admin** row below it, server chip — and exit is
  host-provided (web: server root; client: back to the app where you left
  off); at phone width the sidebar becomes horizontal segments (back header
  = exit). (Client's former "Server" area is split: server info → Overview,
  log preview → Logs as the full viewer — no "View all" step.)
- Design tokens are the client's (teal accent, dark) — the panel is the
  client.
- While a scan is in progress the primary action is **Pause**; idle shows
  **Trigger scan** (state-paired buttons, not both primary).
- Headless-first: this is the surface for when no client app is open.

### 8.4 Server logs (decision #30)

- **Ring buffer: last 5 000 lines** in memory (`LYRA_LOG_RING`), fed by the
  structured logger.
- `lyra/logs`: query params `level` (info/warn/error), `q` (substring
  search), `after` (sequence cursor for tailing), `limit`. The viewer is
  **one identical layout on every surface** (level filter · text search ·
  auto-refresh · `.log` download): the web-host Logs area and the client's
  Logs area both poll with `after` for auto-refresh.
- **Client app logs are a separate thing** (greenfield spec, client side):
  Settings → Diagnostics → App logs — drift-backed ring buffer in the app,
  filter All/Warn/Error (same labels as the server viewer), clear, export via OS share sheet with versions
  attached; visible to all users, no admin needed. Server never sees them
  except in bug-report exports.

---

## 9. Milestone plan (vertical slice — spec slice first, then build)

**Method (locked):** every milestone = (1) **spec slice written + locked** →
(2) types/DB/pure logic with unit tests, then handlers → (3) self-verify:
CI green + conformance pass on touched endpoints → (4) **owner manual test,
one-by-one, against live Docker + real library** → (5) freeze.
Per-milestone **feature branch**; merge to `main` + 0.0.x bump only after
the test pass. `main` is always runnable. **Gate (all three):** CI unit
tests green · conformance pass · owner manual list fully passed.

**Test harness legend (per test below):**
- **Dino** — old Expo mobile app (speak OpenSubsonic)
- **dino-desktop** — old React/Electron app
- **curl** — conformance script in `docs/conformance/` (XML/JSON + error
  codes)
- **browser** — `/admin/` (web host of the panel)
- every milestone is tested against a **live Docker container + the
  owner's real library**, never stubs.

### M0 — Foundation
- Config/env/flags per §4.3 (default port 4100); graceful shutdown;
  structured logging + ring buffer; CI (build / `go vet` / golangci-lint /
  `go test -race` / Docker build); Dockerfile (cgo static); Makefile.
- Fix the 3 known bugs (§3.3); drop `modernc.org/sqlite`.
- Unit tests: auth (all 3 modes + API keys), XML/JSON/JSONP encoding,
  param parsing, migration runner.
- Conformance script v1: `ping` / `getLicense` / `tokenInfo` / error codes.
- **Spec slice:** §4 (config/shutdown/logging) + conformance harness
  format — **written + locked at `docs/milestones/m0-foundation.md`
  (delta v1.2).**
- **Owner test (M0 process delta, delta v1.2):** runs against the
  **local binary** (container boot/SIGTERM smoke is CI-automated): fresh
  boot from empty config → starts on 4100; SIGTERM exits clean, DB
  uncorrupt; ping / tokenInfo conform in XML and JSON; wrong password /
  bad API key → correct error codes. **From M1 onward: live Docker +
  real library per legend.**

### M1 — First playable (thin end-to-end)
- Scanner **v1: full scans** — walk+manifest (`scan_file` from day one) →
  go-taglib + avo parse → batched commits; worker pool.
- Ingestion: tracks/albums/artists/folders normalized; FTS5 populated.
- Browse: `getMusicDirectory` / `getArtists` / `getAlbum` /
  `getAlbumList2` / `getSong` / `search2` / `getGenres` / `getIndexes`.
- Raw stream + download (Range); embedded covers served as-is.
- Real `startScan` / `getScanStatus` — persisted state, **true totals**
  (jank #1, #12 fixed).
- **Spec slice:** §5.1 (v1 subset) + §3.4 registrations.
- **Owner test:**
  - **Dino + dino-desktop:** add Lyra server (all 3 auth modes, each once) →
    scan the real library → browse → **music plays** → covers show.
  - **curl:** scan status during scan shows real `processed/total` and
    completes; `getScanStatus` after restart is consistent; stream Range
    request returns 206.

### M2 — Scanner completion + cover pipeline
- Incremental: diff → work items (§5.1 table); (path,mtime,size) skip;
  single open per file.
- **Move detection** (size+mtime, hash tiebreaker) — ID + history preserved.
- `.lrc` sidecar pickup (trivial work item, no re-parse).
- **Cover chain v2**: folder art → CAA fill-only (background phase,
  rate-limited) + resize tiers 120/220/384 via imaging; orphan cleanup
  deletes files + rows.
- FTS5 incremental per work item; **multi-library** (independent
  scans/status); inotify opt-in; persisted resumable scan state
  (kill mid-scan → restart → continues).
- **Spec slice:** §5 (full) + §5.5/§5.6.
- **Owner test:**
  - **curl:** incremental rescan speed on a 12k-track library (expect
    seconds, not minutes); change one tag → only that track re-parsed (log
    assertion); add/remove/rename files → correct DB + FTS.
  - **Dino:** move a folder → stars/play counts survive; delete a `.lrc`
    → lyrics fall back; add `cover.jpg` to an art-less album → appears.
  - **Dino + dino-desktop:** albums with no local art get CAA-filled
    covers; albums with local art are never overwritten (check before/
    after on a tagged sample).
  - **curl:** kill -9 mid-scan → restart → `getScanStatus` resumes;
    force-rescan per library.

### M3 — Streaming + transcoding
- FFmpeg pipeline + profiles + per-user/client overrides (§6).
- `maxBitRate`/`format` resolution rules; `transcodeOffset`; Range/resume
  on raw and transcode; transcode cache + eviction; concurrency bound.
- **Spec slice:** §6.
- **Owner test:**
  - **curl:** `stream?maxBitRate=96&format=opus` → actual delivered
    bitrate/format within contract (probe the response); no params → raw;
    `format=mp3&maxBitRate=128` → 128k mp3; mid-stream seek via
    `transcodeOffset` + Range 206.
  - **Dino:** quality selection over Wi-Fi vs a throttled profile (cellular
    simulation) — effective quality matches the request; kill client mid-
    stream → ffmpeg process reaped.

### M4 — Lyrics
- LRCLIB + Musixmatch providers (cache, rate-limit, fail-through).
- `songLyrics` full: `getLyricsBySongId` + `enhanced`, line types,
  **v2 karaoke tokens**; `getLyrics` / `getLyricsByArtist`.
- Embedded/sidecar precedence with source recorded (§5.6).
- **Spec slice:** §7.
- **Owner test:**
  - **curl:** v2 payload inspection on 3 classes of tracks — synced
    sidecar, embedded-only, provider-only (line types present, token
    timing valid offsets, unsynced fallback for plain-text).
  - **Dino:** synced lyrics still render (old app = v1 consumer
    regression); provider lyrics appear for a track with no local source.

### M5 — Scrobbling
- Local history + **`getScrobbles`** (register route).
- **Last.fm:** OAuth link (admin integration), **async** scrobble queue,
  loved (star) sync; **ListenBrainz** per-user submit.
- Threshold: submit only ≥ `min(duration/2, 240s)`; correct scrobble-on-skip.
- **Spec slice:** threshold rules + queue/retry semantics.
- **Owner test:**
  - **Dino:** play 5 tracks (1 skipped early) → `getScrobbles` (curl)
    shows exactly the right 4, no dupes on re-play.
  - **Dino + curl:** scrobble → verify on **Last.fm** web (async, ≤
    minutes) + **ListenBrainz** submissions page; star a track → loved
    sync on Last.fm.

### M6 — Library features
- Multi-user surface: user mgmt API depth (permissions,
  `user_library_access`), per-user stats isolation.
- **Shares** — public URLs, optional expiry/password, list/edit/delete.
- **Podcasts** — RSS worker (channel add/refresh, episode download,
  `getPodcasts` family).
- **Internet radio** — station CRUD, stream pass-through.
- **Uploads** — `upload.view` per §5.9 (folder target, default upload
  folder, format whitelist, size cap, immediate single-file ingest).
- **Spec slice:** share URL scheme + expiry/password; podcast worker
  cadence/limits.
- **Owner test:**
  - **Dino + dino-desktop:** create second user (curl admin) → login as
    both → library access respected; stats isolated.
  - **Dino:** create share → open URL in a browser (logged-out) → streams;
    expiry/password variants.
  - **Dino:** add podcast feed → episodes appear → play; radio station
    CRUD + stream.
  - **Dino:** upload a file (folder target + default folder) → appears
    in the library and streams; bad extension rejected; >500 MB
    rejected.

### M7 — Admin API + bundled client panel
- Admin API per §8.2 (standard + Lyra-namespaced), incl. **log ring-buffer
  query + download**; `lyra/v1` extension advertised.
- Web host: the client panel's **web build** at `/admin/` (`go:embed`;
  five ops essentials — Overview / Scan / Users / Keys / **Logs**); CI
  bundles it into the binary.
- **Spec slice:** §8 (endpoint shapes frozen for the client delta).
- **Owner test:**
  - **browser:** full panel pass — trigger scan from the Scan area, watch
    live progress, Pause/Trigger pairing; create + revoke a key; user
    list; Logs area: level filter, search, auto-refresh, `.log` download.
  - **curl:** every `lyra/*` endpoint conformance; non-admin user →
    403; `getOpenSubsonicExtensions` lists `lyra/v1`.
  - **Dino:** still fully functional (regression).

### M8 — Hardening → 1.0.0
- Load test (N concurrent streams + transcodes; DB contention).
- Error-code conformance sweep (all endpoints, XML+JSON).
- Security review: auth edge cases, path traversal on stream/download,
  key hashing, share URL entropy, rate limits on CAA/LRCLIB/Musixmatch.
- Changelog, docs, release **1.0.0** (Docker + standalone binary).
- **Spec slice:** conformance sweep matrix.
- **Owner test:**
  - **Dino + dino-desktop:** full regression pass — one feature at a time
    against the 1.0.0 binary (auth ×3, browse, play raw/transcoded,
    playlists, stars, shares, lyrics, scrobble, scan, downloads).
  - **curl:** conformance sweep 100% pass.

---

## 10. Testing strategy

**Philosophy (same as client):** pure logic is the backbone and gets heavy
unit testing; everything else is verified manually, one feature at a time,
by the owner, per milestone.

### 10.1 Unit tests (heavy)

| Module | What gets tested |
|---|---|
| **Scanner diff** | every row of the §5.1 work-item table (change/add/move/delete/sidecar/folder-art/skip) on fixture trees, incl. (path,mtime,size) edge cases |
| **Move detection** | size+mtime match, hash tiebreaker, ID + history preservation |
| **Artist parsing** | featured-artist roles, TPE2 album-artist, structured split fixtures |
| **Tag ingest** | go-taglib/avo output per format (flac/mp3/ogg/opus/m4a/aac/wav/aiff/ape/wv/dsf fixture files) |
| **Cover chain** | embedded → folder → CAA precedence; folder art replaces CAA fill, never embedded; tier generation |
| **Lyrics** | LRC parse (multi-timestamp lines, offsets), USLT/SYLT extract, source recording + fallback, v2 token-timing construction |
| **Stream resolution** | §6 maxBitRate/format decision table (raw vs transcode, per-user/client override) |
| **Scrobble** | threshold `min(dur/2, 240s)`, skip/seek cases, dedupe, async queue retry |
| **Auth** | 3 modes + API keys (hash, expiry, cache), error codes |
| **Encoding** | XML/JSON/JSONP envelope, error mapping |
| **Scan state** | resumability (persist → restore), phase/processed/total accounting |

- `go test -race` in CI; fixture audio files committed under
  `internal/*/testdata/`.

### 10.2 Conformance script (`docs/conformance/`)

- curl-based (or Go, same runner), per-milestone endpoint list; asserts
  envelope, error codes, **and content** (delivered codec/bitrate via
  `ffprobe`, v2 lyrics token shape, scan status math).
- Runs in CI against a throwaway container with a fixture library; the full
  matrix runs against the owner's live Docker box at gate time.

### 10.3 Manual (owner, one-by-one)

- Every §9 milestone has its explicit **owner test list** above; a milestone
  freezes only when the list is fully passed. The harness is marked per
  test (Dino / dino-desktop / curl / browser).

---

## 11. Risk register

| Risk | Blast radius | Mitigation | Fallback |
|---|---|---|---|
| go-taglib coverage of **ape/wv/dsf** | M1 ingest | format-coverage unit tests with real fixtures per format | avo-probe-only metadata for exotic formats (stream raw, minimal tags) |
| cgo static Docker build (libtag) | M0/M1 | standard static recipe; CI builds the image every push | multi-stage with static libtag from a pinned toolchain image |
| FFmpeg absent/mismatched at runtime | M3 | startup check + `lyra/server` reports version; clear error in stream | raw-only mode with a logged warning (server still playable) |
| CAA rate limits during big backfills | M2 fill phase | background phase, rate-limited + parallel + cached; never blocks scans | fill resumes later; local art untouched either way |
| LRCLIB / Musixmatch API drift | M4 | provider adapters behind one interface; conformance fixtures | fail-through to "no lyrics"; other provider; local sources always win |
| SQLite write contention (streams + scan + stats) | M8 | single writer (WAL), batched commits, scan pauses writes under load | per-milestone load test surfaces it early |
| Transcode CPU saturation (concurrent) | M3 | bounded worker pool, queue; per-profile limits | lower concurrency default |
| 12k+ track library scan time regression | M2 | true-incremental by design; CI fixture library sized ~10k | worker count knob |

---

## 12. Open items (non-blocking)

1. **Final naming** — "Lyra" / client "Dino" / `dino://` are placeholders;
   settled together in one rename batch (constants block §1 makes it cheap).
2. ~~Default port 4100 vs 5972~~ — **resolved at v1.0 lock: 4100** (matches
   mockups); the `5972` code placeholder is replaced in M0.
3. Musixmatch API key (owner-supplied) — optional; LRCLIB works without it.
4. Jukebox design pass — later, with a proper design (not 1.0).
5. **AudioMuse-AI** — owner decides whether to run the service; the
   integration model is already locked in §13 (P2), so the decision is
   "flip it on", not "design it".

---

## 13. P2 — AudioMuse-AI integration (delta v1.1, decided 2026-11-02)

Post-1.0 **optional** integration. When AudioMuse is not linked, Lyra
behaves exactly as specified in §1–§12 — the client falls back to
`getSimilarSongs2` (§2). Nothing in 1.0 assumes AudioMuse exists.

- **Integration model — server-level, not per-user** (mirrors dinosonic):
  one link for the whole server — `AUDIOMUSE_URL` + `AUDIOMUSE_API_TOKEN`
  (env vars + admin API, §4.3/§8). Admin panel → **Integrations**: a single
  server-wide link row (same row pattern as Last.fm / ListenBrainz, but
  one row — no OAuth, no per-user state).
- **Prerequisite:** AudioMuse-AI is a **separately self-hosted service**
  (own Postgres + workers; full-library analysis run; 8 GB RAM / AVX2
  class). The owner decides whether to run it — Lyra never bundles it.
- **When linked:**
  - **Moods enrichment** — background phase (§5.8, same pattern as CAA
    fill): per-track mood/axis data pulled into `moods_json`, taking
    precedence over AcousticBrainz and scanner values.
  - **Sonic similarity endpoints** — `getSonicSimilarTracks` +
    `findSonicPath` registered, and **`sonicSimilarity` advertised in
    `getOpenSubsonicExtensions` only while linked** — the client's
    capability probe then switches its instant-mix source (client spec
    §5.2 / §6.11). Implementation is a **precomputed-embedding lookup**
    (AudioMuse computes similarity at analysis time, no live analysis) —
    must land in tens of ms.
  - **Mix generation — overscan + sample (anti-repetition):** the
    embedding lookup is deterministic — the same seed would return the
    same list on every request. So a request for `size` tracks first
    resolves the **top `3× size` candidates** (min 30) and then **samples
    the final queue**: the top quartile of that candidate set (closest to
    the seed) is always included, the remainder is filled by uniform
    random from the rest. The final queue is **ordered by sonic distance
    to the seed** so the mix still flows (seed first). Fresh sample on
    every request → Radio on the same track yields a **different mix each
    time**. (`findSonicPath` stays deterministic — a path is a path.)
  - **Mix cache — cache the candidate set, not the final queue:** keyed
    `(seed id, size)`, short TTL (~1 h). It stores the deterministic
    top-`3×size` candidate list (the expensive AudioMuse lookup), never
    the sampled queue; the per-request sampling above runs against the
    cached set, so a repeat Radio is both fast *and* fresh.
  - **`lyra/v1 getQuickPicks`** — promoted from the client spec's v1.1
    candidate: server-side pick cards + prebuilt queues (seed + 30–50
    tracks). The listening-history half is computed from Lyra's own
    `track_stats` (AudioMuse cannot read Lyra's scrobbles — Lyra is not a
    server it supports); the sonic half from AudioMuse. Sampling here is
    **seeded by (date, user)** instead of per-request random — stable
    within a day, consistent across devices, mirroring the client's
    daily-seed recipe (client spec §6.11). Makes the Quick picks row
    cross-device consistent.
- **Out of scope for this integration:** per-user AudioMuse state, any
  UI of our own for the AudioMuse service, live (non-cached) similarity
  computation in the request path.
