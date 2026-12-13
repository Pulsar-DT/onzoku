# M2 — Scanner completion + cover pipeline (spec slice)

Status: **locked** (2026-11-12). Normative design is §5 (full), §5.5, §5.6
of `docs/tech-spec.md` (locked 2026-11-01); this file records the M2 build
decisions where the spec leaves room, plus the conformance list.

## 1. Scope (from tech-spec §9/M2)

- Incremental: diff → work items (§5.1 table); (path,mtime,size) skip;
  single open per file.
- Move detection (size+mtime, content-hash tiebreaker) — ID + history
  preserved.
- `.lrc` sidecar pickup (trivial work item, no re-parse).
- Cover chain v2: embedded → folder art → CAA fill-only (background
  phase) + resize tiers 120/220/384 via imaging; orphan cleanup deletes
  files + rows.
- FTS incremental per work item; multi-library (independent
  scans/status); inotify opt-in; persisted resumable scan state.

## 2. Build decisions (spec gaps, decided 2026-11-12)

### 2.1 Diff data source

The walk pass writes the new manifest *before* the diff runs, so the diff
snapshots the **old manifest from the DB into memory first** (one
`SELECT` of `scan_file`; 12k rows is trivial). The walk then overwrites
rows; the diff is a pure in-memory function of (old manifest, new walk
result, media_file paths) — unit-testable without a DB.

### 2.2 Content-hash tiebreaker (lazy)

`scan_file` gains `hash text not null default ''` (SHA-256 hex of file
content, audio only). Hashes are computed **only when a (size, mtime)
move collision is ambiguous** (≥2 gone × ≥2 appeared sharing the pair)
and persisted to the manifest row (`SetScanFileHash`) so future scans
resolve the same collision without re-reading. Unambiguous pairs never
hash. If a gone row has no stored hash, the pair is resolved
deterministically by path order (documented fallback; a same-size,
same-mtime tag edit that preserved size is the known invisible edge —
spec §5.3 backstops: inotify + force-rescan). The walk upsert does not
touch the `hash` column (preserves stored hashes across scans).

### 2.3 Lyrics list = preference-ordered sources

`media_file.lyrics` is a JSON list of `{text, source}` entries stored in
**preference order**: sidecar first (when a sidecar exists at parse
time), embedded second (when present). Sidecar work items then become
pure DB operations — no audio re-read, per the §5.1 table:

- sidecar appeared/changed → replace/prepend its entry
  (source `sidecar:<path>`);
- sidecar deleted → drop that entry (embedded survives) — the spec's
  "delete a `.lrc` → lyrics fall back" without touching the audio file.

### 2.4 Scan rows are per-library

`scan` gains `library_id integer not null default 0`. One scan row per
library per run; `startScan` inserts a set, `getScanStatus` aggregates
(scanning = any row scanning; processed/total = sums; phase = the
scanning row's phase). Per-library force-rescan (M7 admin API) deletes
that library's manifest rows first, which turns its next scan into a
full re-parse of that library only.

### 2.5 Resume semantics

Boot: any `scan` row still `scanning` is **resumed, not interrupted** —
`Start()` re-runs the scan with the existing rows. Walk + diff are pure
functions of (filesystem, DB), so resume is idempotent: already-committed
files re-diff as "unchanged → skip". The M1 "mark interrupted" behavior
is replaced (m1-pass.sh phase A asserts the new behavior).

### 2.6 Cover materialization

Per album, post-scan **covers phase** resolves the §5.5 chain and
materializes one canonical copy at `$DATA/art/album/<albumID>.<ext>`:

1. **embedded** — first track with `embed_art_path` (M1 rule); the
   embedded art file is *copied* (not moved) so deleting/re-parsing the
   track can't dangle the album cover.
2. **folder** — an `art` manifest file in any of the album's track
   directories whose basename (lowercase, sans ext) is one of
   `cover`, `folder`, `front`, `frontcover`, `coverart` or starts with
   `cover`/`folder`/`front`.
3. **CAA fill** — separate background phase *after* the scan completes
   (§5.5): albums with no local cover **and** a MusicBrainz release id
   (tag `ALBUMRELEASEID`, captured at parse into `album.mbz_album_id`).
   CAA API `coverartarchive.org/release/<mbid>`, first image
   (front-preferred), 1 req/s rate limit, 4 parallel, fill resumes on
   the next scan. Never overwrites a local source.

Tiers 120/220/384 are pre-generated from the canonical via imaging into
`$DATA/art/album/<albumID>.<size>.<ext>` and stored in the existing
`small/medium/large_image_url` columns; `embed_art_path` = canonical;
new `cover_source` column records the source (drives
"folder art replaces a CAA fill, never an embedded cover").
`getCoverArt?size=` on an album id serves the largest tier ≤ size
(>384 serves the 384 tier). Track-level (`mf-`) covers keep M1
as-is serving.

Orphan cleanup (post-scan): delete `$DATA/art/*.ext` not referenced by
any track `embed_art_path`; delete `$DATA/art/album/<id>.*` for ids no
longer an album; clear DB cover fields whose files vanished. Artist
cover = **most-frequent album cover** (mode over the artist's albums by
cover path, tie → lexicographically first) via `SetArtistCover`
(replaces the M1 first-art fallback).

### 2.7 Single-open principle

The skip path opens zero files (manifest stat only, from the walk).
The parse path keeps M1's per-category taglib reads (ReadTags /
ReadProperties / ReadImage) — one open per category, one file. Sidecar
work items open only the `.lrc` file.

### 2.8 inotify

Opt-in (`ONZOKU_INOTIFY=1`, default off, per spec): fsnotify recursive
watch on the library roots, 2 s debounce, any event → `scanner.Start()`.
Start is idempotent (returns the active scan), so debounced re-triggers
are no-ops.

## 3. Schema (migration 010 + PG DDL)

- `scan_file.hash text not null default ''` (SQLite) /
  `hash text default '' not null` (PG).
- `scan.library_id integer not null default 0` /
  `library_id bigint not null default 0`.
- `album.cover_source varchar default '' not null`.

## 4. Conformance (docs/conformance/m2-pass.sh)

Self-contained (regenerates its own small fixture library with the
committed fixtures + ffmpeg); one command, engine per run:

- **A. incremental:** full scan of the fixture library → mutate: change
  one track's mtime+size (re-tag), add one file, delete one file, move
  one file (mkdir new dir; mv), add a `.lrc` beside a track, delete a
  `.lrc`, add `cover.jpg` to an art-less album dir → incremental scan →
  assert: DB counts; changed track re-parsed (new comment visible,
  stable id); added file present; deleted file gone (+FTS); **moved
  file: same track id, stars/play-count preserved** (star + scrobble
  before the move); added `.lrc` served with source `sidecar:*`;
  deleted `.lrc` fell back to embedded; folder art served as the album
  cover.
- **B. speed:** 300×album1 big library → full scan wall time T1 → second
  scan (no changes) wall time T2 → assert T2 < T1/2 and processed
  reflects skips (log: `work items` line with `reparse=0`).
- **C. resume:** kill -9 mid-scan on the big library → reboot →
  `getScanStatus` shows scanning (resumed, not interrupted) → scan
  completes → `getScanStatus` consistent; scan rows: no `interrupted`
  rows from this run.
- **D. multi-library:** two library roots → per-library scan rows →
  aggregate status; delete one library's contents → only that library's
  rows removed.

Plus: unit tests (diff table-driven, lrc parsing, cover tiers, orphan
cleanup), parity suite extension for the new repo methods, M1
conformance re-run (phase A now asserts resume).
