# M1 — First playable (scanner v1): spec slice

**Status: M1 PASSED 2026-11-03 — §8 owner gate green (Dino + dino-desktop
playback verified against a real library).**
Locked 2026-11-03 (owner green-lit M1). Deviations are deltas, not
silent changes.

Scope per tech-spec §9/M1: scanner **v1 = full scans only**, built on the
`scan_file` manifest from day one. The core media schema
(`media_file`/`artist`/`album`/`library`/`folder` + FTS5 triggers) already
exists from the M0 baseline — M1's job is to **populate** it and wire the
browse/stream endpoints, not to redesign it.

**Goal:** the thinnest end-to-end that makes a real library **playable**
in Dino / dino-desktop. Nothing M2+ leaks in.

---

## 1. Hard scope boundary

**IN (M1):**

- Scanner v1: **full scans only** — walk → stat (manifest) → parse → commit.
  Worker pool, batched commits.
- `scan_file` manifest table, written on **every** scan (day one, so M2
  incrementality has a foundation).
- `scan` progress table (true totals, persisted state).
- Ingestion: normalize artists/albums/tracks/folders into the existing
  tables; FTS5 populated via the existing triggers.
- Browse: `getMusicDirectory` / `getArtists` / `getAlbum` /
  `getAlbumList2` / `getSong` / `search2` / `getGenres` / `getIndexes`.
- Raw `stream` + `download` with **Range (206)**; embedded front cover
  served as-is via `getCoverArt`.
- Real `startScan` / `getScanStatus` with **true `processed/total`**
  (jank #1, #12) and **restart-consistent** state.
- Static-cgo Docker build (unchanged — delta v1.4 removed the libtag C
  dep; cgo remains SQLite only).
- Self-test harness (deterministic synthetic library) + fixture set.

**OUT (M2+ — do not build, only leave clean seams):**

- Incremental **diff → work items**, `(path,mtime,size)` skip.
- **Move detection** (rename keeps track ID + history). M1 treats a rename
  as delete + add (new ID).
- `.lrc` sidecar pickup. M1 *stats* `.lrc` into the manifest but does not
  attach lyrics to tracks.
- Cover chain v2: folder art, CAA fill, resize tiers (120/220/384), orphan
  cleanup. M1 = embedded front cover only.
- **Multi-library** independent scans/status. M1 = one scan job over the
  configured library set, single aggregated status.
- inotify watcher, auto-scan interval, per-library force-rescan, resumable
  mid-scan state (kill → continue).

---

## 2. New schema (migration `009_scanner.sql`)

### 2.1 `scan_file` — per-file manifest (the backbone)

```sql
CREATE TABLE scan_file (
    id            integer primary key autoincrement,
    path          text not null unique,     -- absolute file path
    type          text not null,            -- 'audio' | 'art' | 'lrc' | 'other'
    mtime         integer not null,         -- unix seconds
    size          integer not null,
    media_file_id varchar default '' not null  -- set for parsed audio
);
CREATE INDEX idx_scan_file_media ON scan_file (media_file_id);
```

Written by the walk pass for **every** file under the libraries (audio, art,
lrc, other). M1 uses it for **deletion detection** and as the M2 diff base.

### 2.2 `scan` — persisted progress (true totals)

```sql
CREATE TABLE scan (
    id            integer primary key autoincrement,
    started_at    datetime not null,
    finished_at   datetime,
    status        text not null,            -- 'scanning' | 'complete' | 'interrupted'
    phase         text not null default '', -- 'walk' | 'parse' | 'done'
    total         integer not null default 0,
    processed     integer not null default 0,
    errors_json   jsonb not null default '[]'
);
```

- The walk pass **knows `total` before parsing starts** (it counted the
  audio files) — this is what makes progress real, not a live recount.
- `processed` advances in batches (~50) as commits land.
- On clean completion: set `status='complete'`, update the owning
  `library` row's `last_scan_at` + `total_*` stats, flip
  `full_scan_in_progress=0`.

### 2.3 Existing tables reused (no new columns in M1)

`library` (state + stats), `media_file`, `artist`, `album`, `folder`, and
the FTS5 `search_index` (auto-filled by the `007_search.sql` triggers on
insert/update/delete of artist/album/track). M1 does **not** add columns to
these.

---

## 3. Scan semantics (M1 = honest full scan)

1. **Walk + manifest** — `filepath.WalkDir` over each configured library.
   Stat every file into `scan_file` (type by extension). **This pass sets
   `total`** (count of audio files) and defines the deletion baseline.
2. **Parse (full)** — worker pool re-parses **every** audio file. M1 does
   *not* skip unchanged files (that's M2's `(path,mtime,size)` skip). A
   rescan costs the same as a first scan by design; the manifest is still
   written so M2 can diff.
3. **Commit** — SQLite transactions in **batches (~50 files)**; each commit
   advances `scan.processed`.
4. **Deletion** — audio rows in `media_file` whose `path` is absent from the
   final manifest are deleted (FTS cleaned by triggers). Rename = delete +
   add (new ID) in M1.

**Scan state lifecycle (restart consistency):**

- Start: insert `scan` row `status='scanning'`, `phase='walk'`.
- Walk done: `phase='parse'`, `total` set.
- Parse done: `status='complete'`, `phase='done'`, library updated.
- **Process dies mid-scan:** the `scan` row stays `status='scanning'` but is
  stale. On next boot, any orphan row with `status='scanning'` is marked
  `status='interrupted'` (M1 does **not** resume — that's M2).
  `getScanStatus` after restart therefore reports `scanning=false` and a
  consistent (non-lies-about-progress) state.

**`getScanStatus` contract (extended type):** the M0 `ScanStatus`
`{scanning, count}` is **insufficient**. M1 widens it to match §5.3:

```go
type ScanStatus struct {
    Scanning  bool     `json:"scanning" xml:"scanning,attr"`
    Phase     string   `json:"phase,omitempty" xml:"phase,attr,omitempty"`
    Processed int      `json:"processed,omitempty" xml:"processed,attr,omitempty"`
    Total     int      `json:"total,omitempty" xml:"total,attr,omitempty"`
    LastScan  string   `json:"lastScan,omitempty" xml:"lastScan,attr,omitempty"`
    Errors    []string `json:"errors,omitempty" xml:"errors>error,attr"`
    Count     int      `json:"count,omitempty" xml:"count,attr,omitempty"` // total audio, back-compat
}
```

This is a **client-visible contract change** — logged as a delta. Dino reads
`scanning` + `processed`/`total`; `count` stays for back-compat.

**`startScan`:** if a scan is already running, return the current
`ScanStatus` (idempotent no-op, no error). Otherwise kick off a new full
scan in the background and return the initial status.

---

## 4. Parse stack & field mapping

**Stack (per §5.4, delta v1.4 — 2026-11-03):** `go.senan.xyz/taglib`
(TagLib 2.1.1 embedded Wasm via wazero; pure Go, **no cgo**) for
tags/pictures/USLT/replay gain **and** probe via `ReadProperties`
(length/bitrate/rate/channels/depth/images — the `avo` dep is gone; no
libtag static build in Docker). (imaging is **M2** — no cover resize in
M1.)

**Formats:** flac, mp3, ogg, opus, m4a, aac, wav, aiff, **ape, wv, dsf**.
Fixture test per format. (Owner's current library is flac-only; the hi-res
three are future-proofing.) **Owner decision 2026-11-03: keep all 11
formats — no delta; hand-crafting cost is fixture-generation only, TagLib
2.1.1 parses all three natively, exact-value fixtures committed.**

**Mapping to `media_file`:**

| Source | Column(s) |
|---|---|
| taglib TIT2 / TPE1 / TALB / TPE2 / TCON / TYER | `title`/`artist`/`album`/`album_artist`/`genre`/`year` |
| taglib TPOS/TRCK | `track_number`/`disc_number` |
| taglib **TMOO**, else fixed **genre→moods** map (few dozen; unknown → empty) | `moods_json` |
| taglib TCON (list) | `genres_json` |
| taglib TIT3/TIT1/display | `display_*` |
| taglib USLT | `lyrics` (source `embedded`) |
| taglib **first front-cover picture** | extracted to `$DATA`, path → `embed_art_path` (track + album) |
| taglib ReplayGain (REAA / `replaygain_*`) | `rg_*` columns |
| taglib TBPM | `bpm` |
| **avo probe** | `duration`/`bit_rate`/`sample_rate`/`channels`/`bit_depth` |
| filesystem | `path`/`size`/`suffix` |

- **Moods:** the scanner is the only 1.0 writer of `moods_json` (delta
  v1.1). TMOO when present, else the genre map, else `[]`.
- **Album identity:** `(album_artist, album)`, tag-based only (§5.2).
- **Artists:** structured parse — `feat.`/`ft.`/`with` mark a *role* in
  `media_file_artists`, not a new artist row.
- **Sort fields:** `order_*` = raw tag; `sort_*` = order value with leading
  articles stripped (thin implementation; deeper sorting is M2+).
- **avo fallback:** if avo can't probe but taglib has a duration, use the
  taglib value; else `0` + a logged warning (never fail the whole scan on
  one file).

**Cover art (M1):** first embedded front cover → written to `$DATA` (stable
path), `embed_art_path` set, served as-is by `getCoverArt` (the `size`
param is accepted but M1 serves the original — no tiering).

---

## 5. Handlers to make real (currently stubs)

| Endpoint | M1 behavior |
|---|---|
| `getMusicDirectory` | folder tree from `folder` table + child tracks; `id=''` = library root |
| `getArtists` | indexed artist list (name, count) |
| `getIndexes` | first letters of artists |
| `getAlbum` | album → tracks + `coverArtId` |
| `getAlbumList2` | id/type/size filters over `album` |
| `getSong` | single track by id |
| `search2` | FTS5 over title/artist/album (track/artist/album types) |
| `getGenres` | distinct genres + counts |
| `stream` | raw file, **Range → 206**, correct `Content-Type` |
| `download` | same as stream + `Content-Disposition` |
| `getCoverArt` | serve `embed_art_path` bytes |
| `startScan` / `getScanStatus` | per §3 |

**Not touched in M1** (stay stubs): getArtist/getArtistInfo2, playlists,
radio, podcasts, bookshelves, jukebox, scrobbling, etc.

---

## 6. Dependencies & Docker

**Delta v1.4 (2026-11-03):** the planned `go-taglib` (cgo, libtag) +
`avo` pair is replaced by `go.senan.xyz/taglib v0.15.0` (TagLib 2.1.1
embedded Wasm via wazero; pure Go). See tech-spec §5.4.

- `go.senan.xyz/taglib` (only new Go dep).
- Docker: **no new C deps** — the existing musl static build is
  unchanged (cgo still SQLite only). Verified: `ReadProperties` supplies
  duration/bitrate/rate/channels/bit depth, so no separate probe lib.
- `imaging` is added in M2, not now.

---

## 7. Self-test (what I verify before handing off)

- **Fixtures:** small real files for **all 11 formats**, plus a TMOO file,
  a replay-gain file, an embedded-art file, a USLT-lyrics file — generated
  with the local `ffmpeg` and committed under `test/data/fixtures/`.
- **Unit:** per-format tag round-trip (assert exact tag values), moods map,
  avo duration, worker pool, FTS query, sort-articles.
- **Integration — `docs/conformance/m1-pass.sh`** (one command,
  deterministic synthetic library: fixed artists/albums/tracks incl. a
  `feat.` track, a compilation, a hidden dir, `.lrc` sidecars, folder art,
  non-audio junk):
  1. boot → walk → **`total` is real** → parse → commit.
  2. `scan_file` row count matches filesystem; artist/album/track counts
     exact; spot-assert specific tag values, moods, replay gain.
  3. `getScanStatus` mid-scan shows real `processed<total`, then
     `processed==total`, `status=complete`, `lastScan` set.
  4. All 8 browse endpoints return exact expected JSON.
  5. `stream` with `Range:` → **206** + exact bytes; `download` sets
     `Content-Disposition`.
  6. `getCoverArt` bytes == embedded art bytes.
  7. **kill -9 mid-scan** → restart → `getScanStatus` consistent
     (`scanning=false`, interrupted), re-scan completes.
  8. delete files → rescan → rows + FTS gone.
- **Docker:** static build (cgo = SQLite only, delta v1.4); container
  boot → ping → SIGTERM → exit 0; conformance re-run in-container.

**Then the owner takes over the client side** (see §8).

---

## 8. Owner test gate (your part)

- **Dino + dino-desktop:** add the Onzoku server (all 3 auth modes, once
  each) → scan your real `~/Music` → browse → **music plays** → covers show.
- **curl:** scan status during a scan shows real `processed/total` and
  completes; `getScanStatus` consistent after restart; a stream `Range`
  request returns **206**.

Your current library (`~/Music`) is a **flat directory of 48 FLAC + `.lrc`
sidecars**, no subfolders, no hi-res — so the first real pass is small and
fast; good baseline before a bigger library.

---

## 9. Risks

- **taglib-wasm coverage of ape/wv/dsf** — mitigated by per-format
  fixtures; your library has none yet, so low near-term risk.
- **Wasm runtime overhead vs cgo** — benchmark in the README shows
  ~0.3 ms/tag read; 12k library in seconds. M2's incremental skip
  removes the recurring cost anyway.
- **`ScanStatus` shape change** — client-visible; Dino must read
  `processed`/`total` (it does, per spec). Logged as a delta.

---

## 10. Build order (my sequence)

1. Schema `009_scanner.sql` (`scan_file` + `scan`) + store queries.
2. Deps in: go-taglib + avo; **single-format (flac) parse spike** to
   de-risk libtag + the static Docker build *first*.
3. Walk + manifest (true `total`).
4. Worker pool + batched commit + field mapping (all formats).
5. `startScan`/`getScanStatus` + restart consistency.
6. Browse endpoints + `stream`/`download` (Range) + `getCoverArt`.
7. Fixtures + unit tests + `m1-pass.sh`.
8. Docker image rebuild (no new C deps, delta v1.4) + in-container
   conformance.
9. Run against real `~/Music`; hand off the §8 gate.

---

## 11. Verification (2026-11-03 — self-test green, ready for §8)

- **`docs/conformance/m1-pass.sh`: 50/50 PASS** (one command, scratch
  workdir, own build):
  - Phase A (3300-track library): first-boot auto-scan, mid-scan
    `getScanStatus` shows the real walked `total` with
    `processed<total`; kill -9 → orphan scan row `interrupted` on
    reboot; rescan → `complete`, count 3300.
  - Phase B (committed fixture library): manifest + exact counts,
    23 exact field values on the full-tag fixture, feat. split,
    compilation heuristic, all 8 browse endpoints against exact
    expected JSON, stream/download Range 206 + byte-exact payloads,
    getCoverArt byte-identical to the fixture art, rescan idempotency
    (stable IDs).
  - Phase C (delete album2 → rescan): media_file/scan_file/album rows
    pruned, FTS no longer matches the deleted album.
- **Real library**: `/home/rapid/Music` (48 FLAC + 14 `.lrc`) → 48
  tracks / 21 artists / 17 albums, 0 scan errors; feat. splits, 96 kHz
  / 24-bit files, embedded + sidecar lyrics all populated.
- **Behavior notes** (per locked heuristic, not bugs): a single-track
  album whose ARTIST tag lists two leads (e.g. a duet, no feat.
  marker) is flagged `compilation=1` — "album with >1 distinct main
  track artist".
- **Fixes landed during self-test**: `getIndexes` without
  `musicFolderId` falls back to the user's accessible libraries
  (mirrors `getMusicDirectory id=""`); `getArtists` index letters are
  sorted (map iteration is not); stale `scan_file` rows are pruned
  each scan (and `DeleteFoldersNotIn` rewritten to a temp-table
  keep-set, which the old chunked `NOT IN` got wrong past 500 dirs).

## 12. Addendum — scan phase instrumentation + worker-pool bench (2026-11-03)

**Background.** The owner asked for a single- vs multithreaded scan
comparison. Finding first: the worker pool was **already implemented
in M1 exactly per spec §5.1.3** (`parse()` = N goroutines over a jobs
channel, `ONZOKU_SCAN_WORKERS` wired through config, default CPU count,
single-writer commit funnel, batches ~50). The "sequential parse"
note in the M1 handoff was a misread of the code, not a deviation.
This addendum therefore adds the measurement story, not new threading.

**Changes:**
- `scanner.go`: the `scan complete` log line now carries
  `walk_ms` / `parse_ms` / `commit_ms` (and the walk-complete line
  carries `walk_ms`). `parse()` returns cumulative time spent inside
  commit batches (the serial single-writer share).
- `test/scan-bench.sh`: worker-count sweep harness
  (`sh test/scan-bench.sh [LIBRARY]`). Per worker count: fresh
  throwaway `ONZOKU_DATA` (a real one is never touched), first-boot
  auto-scan discarded as warmup, then an explicit `startScan` timed
  from the scan row's `started_at`/`finished_at` (ns precision, no
  poll jitter) plus process CPU time — `cpu/wall > 1` proves the
  parse phase actually parallelizes. Median/min over iterations,
  warmup discarded, phase breakdown from the server log.
- `TestParseFileConcurrent` (`fixtures_test.go`): the full 13-file
  fixture set parsed concurrently in the production pool shape
  (goroutines over a jobs channel, NumCPU workers, 3 rounds),
  asserted against a sequential baseline. Under `go test -race` this
  is the TagLib concurrency proof the pool relies on.

**Results (2026-11-03, 12-core box, warm page cache; rescan of an
already-scanned DB, which is the steady-state case).**

Head-to-head — single-threaded (`ONZOKU_SCAN_WORKERS=1`) vs
multi-threaded (12 workers = CPU count = the server default):

| library       | single-threaded | multi-threaded | speedup |
|---------------|----------------:|---------------:|--------:|
| 3300 tracks   |          8363 ms |        7396 ms |  1.13x  |
| 48 tracks     |            173 ms |          120 ms |  1.44x  |

The 48-track case also shows cpu/wall = 2.8 at 12 workers — the
threads are genuinely running at once, the library just has little
parallel work.

Scaling sweep behind the vs (median over iterations, ms; the
single-threaded row is the `1` worker run):

3300-track library (300 copies of the 11-file album, 493 MB):

| workers | wall_med | walk_med | parse_med | commit_med | cpu/wall |
|--------:|---------:|---------:|----------:|-----------:|---------:|
| 1       |     8643 |     1367 |      7233 |       5605 |       0.9 |
| 2       |     8230 |     1508 |      6717 |       5800 |       0.9 |
| 4       |     9201 |     2767 |      6440 |       5906 |       0.9 |
| 8       |     8659 |     1784 |      6555 |       6240 |       1.0 |

Owner's 48-track library:

| workers | wall_med | walk_med | parse_med | commit_med | cpu/wall |
|--------:|---------:|---------:|----------:|-----------:|---------:|
| 1       |      192 |       28 |        149 |         67 |       1.0 |
| 2       |      167 |       26 |        126 |         74 |       1.2 |
| 4       |      147 |       29 |        113 |         74 |       1.5 |
| 8       |      136 |       29 |         95 |         62 |       1.9 |

**Reading:** the parallel parse share (parse − commit) scales ~5×
from 1→8 workers on the big library (1628 → 315 ms), and
cpu/wall rising to 1.9 on the small one is the parallelism proof.
Full-scan wall time does not scale beyond that, because two phases
are serial by design: the walk (spec-locked sequential) and the
single-writer commit (~5.6 s of the 8.6 s rescan at 3300 files —
Amdahl). Rescan commits cost ~2× a first scan (upserts hit existing
rows + FTS churn); M2's incremental skip on `(path,mtime,size)`
removes that work entirely, which is where the big-library win
actually lands. Small libraries sit on the serial floor, so the
delta there is tens of ms — the expected "ms in difference" the
owner anticipated.

**Re-verification (final code):** `go vet` + `go test -race
-tags sqlite_fts5 ./...` green; `golangci-lint run` 0 issues;
`docs/conformance/m1-pass.sh` **50/50 PASS** (the phase-timing
changes are log-only + a return value, no behavior change; phase A
kill window unaffected — first-scan parse+commit still runs ~3 s
after the walked total appears).
