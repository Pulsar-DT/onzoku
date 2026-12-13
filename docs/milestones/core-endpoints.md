# Core endpoint completion — spec slice (delta v1.6)

Status: **LOCKED 2026-11-12** (delegated authority; owner manual pass
pending). Covers the two 1.0-scope endpoints that were still TODO stubs
plus one standard Subsonic gap. Everything else in `routes.go` is either
real, spec-stubbed (HLS/captions/chat/jukebox — §2 "Out of 1.0"), or
legitimately empty without external integrations (`getArtistInfo/2`,
`getAlbumInfo/2` — no MBZ in 1.0, matching Navidrome's behavior).
`getTopSongs` gained its real behavior in delta v1.32 (Last.fm
fallback chain — §2.6).

## 1. Scope

| Endpoint | State before | State after |
|---|---|---|
| `getSimilarSongs2` (artist id) | TODO, empty list | tag-based, in-process, deterministic |
| `getSimilarSongs` (song id) | TODO, empty list | same engine, anchored on the song's artist |
| `search` (v1: any/artist/album/title) | all fields merged into one FTS query, artist/album sections always empty | per-section FTS; all three sections populated |

Not in scope (verified against the OpenSubsonic API endpoint list +
Navidrome v1.16.1 compatibility table, 2026-11-12): `getAllTracks` and
`getRecentlyChanged` are **not** OpenSubsonic endpoints — no route
required.

## 2. Design

### 2.1 getSimilarSongs2 — tag-based, in-process

OpenSubsonic contract: `id` = **artist ID** (required), `count` (default
50). Onzoku design (no acoustic analysis in 1.0 — `getSonicSimilarTracks`
is the P2 AudioMuse path, implemented in delta v1.33, tech-spec §13):

- Unknown artist id → error **70**.
- Candidates, two tiers:
  1. **own** — the artist's own tracks (`artist_id = id`), weight 10;
  2. **fill** — tracks by *other* artists sharing any of the artist's
     non-empty genres, weight 5. Fetched only when own < count.
- **Deterministic** (no randomness — reproducible responses, client
  shuffles for UI): tier 1 before tier 2; within a tier the DB's
  `sort_title` order is preserved; de-duped by id; truncated to count.
- Response: `similarSongs2.song` as `Child` list (existing type).

The client uses this as the instant-mix / auto-extend fallback
(`getSonicSimilarTracks` → `getSimilarSongs2` → local heuristic); it
dedupes the response against the queue and against itself, so a
deterministic list is exactly what it needs.

### 2.2 getSimilarSongs (v1, song id)

Unknown song id → error 70. **Rewritten in delta v1.32** (Dinosonic as
behavioral reference) — the v1.6 anchor-on-artist tier engine was
replaced by a scored pool mix:

- **Pool:** the caller's whole visible track set (`GetVisibleTracks`)
  minus the anchor — any artist, not just the anchor's.
- **Score per candidate** (exactly Dinosonic's weights): genre 20
  exact (case-insensitive) / 15 GenresJSON tag overlap; shared artists
  4, +2 when ALL of the anchor's artists match (multi-artist credits
  via ArtistsJSON); same album 2; BPM Δ≤5/10/20 → 12/8/4; year
  Δ≤3/7/15 → 8/5/2; both starred 25; user-rating Δ0/1/2 → 20/15/8;
  play-count proximity Δ≤20 → `max(0, 20−Δ/5)` (Dinosonic's literal
  formula).
- **Last.fm boost:** when Last.fm is enabled, `track.getsimilar`
  adds `match×10` for candidates whose `normTitle(artist)|normTitle
  (title)` key matches — in-pool candidates only; absent locally →
  absent in payload (no invented tracks).
- **Mix:** score tiers (≥0.6·max / ≥0.25·max / >0 / 0), seeded shuffle
  within tiers, per-artist round-robin, then a final pass re-placing
  any track within 3 positions of a same-artist track when a
  non-forced spot exists.
- **Deterministic (deliberate deviation from Dinosonic):** Dinosonic
  shuffles with `Math.random`; onzoku seeds the RNG FNV-64a over
  `user.ID+"|"+anchor.ID`, so identical requests return identical
  sequences (asserted in m1 + m5).
- **Both endpoints accept both id types (OpenSubsonic note +
  spec-noncompliant clients):** `getSimilarSongs` accepts an artist
  id (result == songs2 for that id), and `getSimilarSongs2`
  accepts a song id (result == v1 for that id). For a given id the
  two endpoints return identical results, wrapped in the endpoint's
  own payload field; neither type → 70 (asserted in m1 both ways).
- `offset` stays ignored (Dinosonic parity). `getSimilarSongs2` is
  untouched (still the tag-based §2.1 engine).

### 2.3 search (v1)

Standard Subsonic: params `any`, `artist`, `album`, `title`, `count`
(default 20), `offset`. Per-section FTS via the existing
`SearchByType` — each section queries its own field, falling back to
`any`:

- artists ← `artist` if given, else `any`
- albums  ← `album` if given, else `any`
- songs   ← `title` if given, else `any`

All four fields empty → `200` with an empty `searchResult` (not an
error). Hydration identical to `search2` (artist → `Artist`, album →
`Child`, song → `Child`).

**FTS scoping fix (found while verifying):** the SQLite FTS5 table
indexes all three columns, so an unscoped `MATCH` false-matched the
`item_type`/`item_id` values ("album*" hit every row whose item_type is
'album'), while the PG side builds its tsvector from `text_content`
only — a real cross-engine parity gap. Both search queries now scope
the MATCH to `text_content` (`repo_search.go`), the rewriter's match
anchor follows (`postgres/rewrite.go`). Existing parity search pins
re-verified on both engines.

### 2.4 DB (dual-engine, parity-tested)

- `TrackRepo.GetTracksByArtist(ctx, userID, artistID, limit)` —
  `queryGetTrackBase` + `artist_id = ?`, `ORDER BY sort_title`.
- `TrackRepo.GetTracksByGenresExcludingArtist(ctx, userID, genres
  []string, artistID, limit)` — `genre IN (…)` + `artist_id <> ?`,
  `ORDER BY sort_title` (deterministic candidate feed for the fill
  tier).

Both added to the repo parity suite (`track.byartist`,
`track.bygens.xartist` fingerprint ops) so the rewriter and DDL stay
proven on both engines.

### 2.5 Pure logic

`internal/server/similar.go` — `rankSimilar(own, fill
[]*db.TrackModel, count int) []*db.TrackModel`: tier-merge (own first,
fill second), tier order preserved from the DB (`sort_title`), de-dupe
by id, truncate. Unit-tested standalone (`similar_test.go`).

### 2.6 getTopSongs (delta v1.32)

Previously: own play history only (empty without scrobbles). Now:

- **No `artist`/`id`:** the caller's own play history, by play count
  (unchanged; still empty without scrobbles — absence is real).
- **`artist=`/`id=` (artist name or artist id):** fallback chain,
  first non-empty wins —
  1. Last.fm `artist.gettoptracks` (mbid preferred, count×2)
     **intersected** with the artist's local tracks by normalized
     (trim+lowercase) title → Last.fm rank order, local titles only;
  2. own play counts for that artist (`GetTopSongsByArtist`);
  3. album/disc/track order of the artist's local tracks
     (`GetArtistTracksAlbumOrder`) — the artist path is never empty
     when the artist has local tracks.
- Unknown artist → error 70 (unchanged). Last.fm disabled/error →
  silent degrade to step 2/3 (the chain never surfaces LF failures).

## 3. Conformance (added to m1-pass.sh / m1-pass-pg.sh, phase B)

1. `getSimilarSongs2` for a known artist → `count` songs, **all tier-1
   first**: every own-artist track outranks every fill track (assert
   the artist boundary: first N own, then fill; N = min(own, count)).
2. `getSimilarSongs2` twice in a row → byte-identical `song[].id`
   sequences (determinism).
3. `getSimilarSongs2` unknown id → error 70.
4. `getSimilarSongs` (delta v1.32) for a known track id → the whole
   visible pool minus the anchor (14 on the 15-track fixture), does
   not include the anchor, no dupes; twice in a row → identical
   `song[].id` (determinism); `count=5` is a prefix of the full
   list; `artist` id in v1 → byte-identical to `getSimilarSongs2`
   for the same id (OpenSubsonic tag-server note); `song` id in
   v2 → byte-identical to `getSimilarSongs` (spec-noncompliant
   clients).
   `getTopSongs` (delta v1.32, Last.fm off): `artist=Test Artist`
   with no scrobbles → album/disc/track order (14, never empty);
   `artist=Artist X` → its 1 song; unknown artist → error 70; no
   artist + no scrobbles → empty.
   m5 phase 4 (both engines, mock Last.fm): `getTopSongs` emits the
   mock's LF rank order with non-local entries filtered; a
   `track.getsimilar` match boosts its in-pool song to the front;
   the mock request log proves the LF calls; deterministic.
5. `search` v1: `title=Track` → songs only (artist/album sections
   empty); `album=Album` → album section only; `any=Track` → all three
   sections populated; no params → 200 + empty sections.

## 4. Owner manual test (pending)

- **Dino:** open an album → Instant mix → queue auto-extends with
  tracks from the same artist (then same-genre fill when the artist is
  exhausted); no duplicates in the appended tail.
- **curl:** the phase-B assertions above (both engine legs).

## 5. Result (2026-11-12)

All three endpoints real, verified on both engines:

- **Unit:** `go test -tags sqlite_fts5 ./...` green (5 `rankSimilar`
  tests + existing suites).
- **Repo parity:** `TestRepoParity` green on SQLite and Postgres, incl.
  the new `track.byartist` / `track.bygens.xartist` ops.
- **Conformance:** `m1-pass.sh` (SQLite) and `m1-pass-pg.sh` (Postgres)
  **57/57 each, 0 fails** — the 5 phase-B items above plus all
  pre-existing M1 checks (incl. FTS search2/3, rescan idempotency).
- **Parity bug found + fixed during verification:** the FTS5 index
  matched all three columns, so a query like `album=Album`
  false-matched the `item_type`/`item_id` values (PG builds its
  tsvector from `text_content` only). Both search queries now scope
  the MATCH to `text_content` (`repo_search.go`, `postgres/rewrite.go`
  anchor); verified end-to-end: `album=Album` → exactly Album One +
  Album Two, `artist=Artist` → the 4 artists with an `artist` token.
