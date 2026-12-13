# M5 — Scrobbling — spec slice (delta v1.7)

Status: **LOCKED 2026-11-12** (delegated authority; owner manual pass
pending). Tech-spec M5 block (§9): local history + `getScrobbles`,
Last.fm (web-auth session-key link, async scrobble queue, loved sync), ListenBrainz
per-user submit, threshold rules + queue/retry semantics.

## 1. Scope

| Item | State before | State after |
|---|---|---|
| `scrobble.view` | local insert + play_count, no dedupe, `time` parsed but the insert always uses `now()` | dedupe window, reported `time` honored, outbox enqueue |
| `getScrobbles.view` | not registered | registered: from/to/limit/id filters |
| Last.fm | — | per-user web-auth (session-key) link, async `track.scrobble` + `track.love`/`unlove` |
| ListenBrainz | — | per-user token link, async `submit-listens` |
| `onzoku/integrations` admin endpoints | — | link/unlink/status (M7 panel consumes) |

Out of scope: client-side threshold enforcement (client spec — the
server cannot know play position; it records what clients send),
AlbumInfo/TopSongs (legitimately empty, no MBZ in 1.0), anything
podcast/radio/upload (M6), admin panel UI (M7).

## 2. Decisions

### 2.1 Scrobble recording (`scrobble.view`)

- Per (id, time) pair: `time` = reported epoch-ms, else now (existing).
- **Unknown track id → error 70** (was: FK violation → generic).
- **Dedupe window — 30 min:** a second scrobble for the same
  (user, track) whose previous row is < 30 min old **updates** that
  row's `submission_time` (replay/crash-resend within the window)
  instead of inserting a new row. ≥ 30 min → new row. This is what
  makes "no dupes on re-play" hold even for a naive client.
- `track_stats`: `play_count++`, `play_date = time` (existing, kept).
- `submission=false` → now-playing notification (OpenSubsonic
  scrobble semantics): no row, no stats — but a `nowplaying` outbox
  row per linked service: Last.fm `track.updateNowPlaying` (no
  timestamp), ListenBrainz `playing_now` (one track, no
  `listened_at`).
- If the user has Last.fm / ListenBrainz linked → enqueue outbox rows
  (best-effort; outbox is the source of truth for submission).

### 2.2 `getScrobbles` (new route, `PermNone`)

Standard params: `from`, `to` (ISO 8601, optional), `limit` (default
100, max 1000), `id` (optional, restrict to one track). Response
`scrobbles.scrobble[]` = `{ mediaFileId, time }` (time ISO 8601),
ascending by `submission_time`. Empty → 200 + empty list.

### 2.3 Outbox + worker (queue/retry semantics)

- Table `scrobble_outbox(id pk, user_id, track_id, kind
  ('scrobble'|'nowplaying'|'love'|'unlove'), attempts int default 0,
  next_attempt_at, created_at)`. Durable → restarts keep unsubmitted
  work; due rows retry on the first tick after restart.
- **Worker:** one goroutine, tick **10 s**, started in `Server.Start`,
  drained on `Shutdown` before the DB closes (same lifecycle as the
  scan triggers). Sequential — one batch per (user, service) in
  flight; no cross-user concurrency (fine at 1.0 scale).
- **Batch:** up to **50** oldest-due rows per (user, service) per tick
  (LF `track.scrobble` cap).
- **Retry:** max **5** attempts, backoff `[1, 5, 25, 120, 600]` min
  (attempt → next delay); row then dropped + logged. LF partial
  success: rows whose item came back `success=0` keep their row
  (attempts+1), successes are deleted.
- **Unlink** deletes that user's pending rows for that service (dead
  credentials should not retry forever; count logged).
- Outbox rows are only created while the corresponding integration is
  linked at write time (no retroactive backfill).

### 2.4 Last.fm

- **Server config:** `ONZOKU_LASTFM_KEY` + `ONZOKU_LASTFM_SECRET`
  (API-app credentials). Both unset → Last.fm disabled: link
  endpoints error, no LF outbox rows enqueued, worker skips LF.
- **Link (web-auth / session key, MD5 api_sig):** Last.fm retired the
  OAuth 1.0a surface (both `auth.getSignature` and `auth.getAuthToken`
  return "Invalid Method", error 3 — verified 2026-11-20 against the
  live API), so the flow uses the long-lived web-auth page:
  1. `POST onzoku/integrations/lastFm/link?user=<id>` → respond
     `{ authorizeUrl, state }`; `authorizeUrl` is the web-auth page
     `https://<host>/api/auth/?api_key=…&cb=<callback?state=…>`
     (host derived from `ONZOKU_LASTFM_BASE`; `cb` on the public base).
     Pending (user, state) kept in memory, 15 min TTL (re-link
     replaces the pending entry).
  2. User authorizes in browser → redirect hits
     `GET onzoku/integrations/lastFm/callback?state=&token=&success=1`
     (unauthenticated — it is the web-auth redirect) →
     `auth.getSession` (temporary token → permanent session key) →
     `user.getInfo` (session key → username) → upsert `user_lastfm`
     (session key, username) → `302 /admin/#integrations?lastfm=1`
     (`?lastfm=0` on failure).
- **Scrobble:** `track.scrobble` (batch ≤ 50; `track[i].track/
  artist/album/duration` + `timestamp[i]` seconds = submission_time).
- **Loved sync:** `star.view`/`unstar.view` on a **track** id for a
  linked user enqueues `love`/`unlove` (album/artist stars are local
  only).
- Base URL `https://ws.audioscrobbler.com/2.0/`, overridable via
  `ONZOKU_LASTFM_BASE` (harness mock). 15 s HTTP timeout.

### 2.5 ListenBrainz

- No server config — pure per-user token.
- **Link:** `POST onzoku/integrations/listenBrainz/link?user=<id>&
  token=...` → verify via `GET /1/validate-token` (`Authorization: Token <token>`) →
  store `(token, username)`; invalid token → error, nothing stored.
- **Submit:** `POST /1/submit-listens` (`listen_type=single`,
  `Authorization: <token>`, `listened_at` = submission_time unix s,
  `track = {artist_name, track_name, album_name}`). One batch per
  tick. Base URL overridable via `ONZOKU_LISTENBRAINZ_BASE`.
- No love concept → scrobbles only.

### 2.6 `onzoku/integrations` admin endpoints (registered in M5, panel in M7)

`PermAdmin`, standard subsonic envelope:

| Route | Effect |
|---|---|
| `GET onzoku/integrations?user=<id>` | `{ lastFm: {linked, username}, listenBrainz: {linked, username} }` (default: caller) |
| `POST onzoku/integrations/lastFm/link?user=` | `{ authorizeUrl, state }` |
| `GET onzoku/integrations/lastFm/callback?...` | unauthenticated web-auth redirect; 302 as above |
| `POST onzoku/integrations/lastFm/unlink?user=` | upsert-delete + drop pending outbox rows |
| `POST onzoku/integrations/listenBrainz/link?user=&token=` | `{ username }` |
| `POST onzoku/integrations/listenBrainz/unlink?user=` | delete + drop pending outbox rows |

### 2.7 DB (migration `012_integrations_m5.sql` + PG `ddl.sql`)

- `user_lastfm(user_id pk → user(id) cascade, api_token, api_secret,
  username, linked_at)`
- `user_listenbrainz(user_id pk → user(id) cascade, token, username,
  linked_at)`
- `scrobble_outbox(...)` per §2.3; index `(next_attempt_at)`.
- `scrobbles` unchanged (dedupe is query-based, no new constraint —
  keeps both dialects plain).

## 3. Code layout

- `internal/integrations/` (new pkg): `lastfm.go` (web-auth /
  session-key client + scrobble/love; MD5 api_sig signing with test
  vectors), `listenbrainz.go`, `outbox.go` (worker + backoff).
- `internal/db`: `repo_integrations.go` (link get/set/delete, outbox
  enqueue/claim/mark/drop, `GetScrobbles`), migration 012, PG DDL.
- `internal/server`: `scrobbleHandler` rewrite (dedupe + 70 +
  outbox), `starHandler`/`unstarHandler` love-sync hook, new
  `getScrobblesHandler` + `integrations_handlers.go`, worker wiring in
  `server.go` Start/Shutdown.
- `internal/config`: `ONZOKU_LASTFM_KEY/SECRET/BASE`,
  `ONZOKU_LISTENBRAINZ_BASE`.

## 4. Tests

- **Unit (pure):** 30-min dedupe decision; backoff schedule; MD5
  api_sig (test vectors); LB/Last.fm request building;
  `getScrobbles` param parsing (from/to/limit clamps).
- **Parity:** new repo ops — outbox enqueue/claim/mark/drop,
  link get/set/delete, `getScrobbles` filters (both engines green).
- **Conformance** (new `m5-pass.sh` + `m5-pass-pg.sh`, fixture
  library, mock Last.fm + ListenBrainz servers like the M2 CAA mock):
  1. scrobble 5 tracks (2 with past `time`) → `getScrobbles` = 5 rows,
     exact times, ascending; `play_count` = 1 each.
  2. re-scrobble same id within window → still 1 row, time updated.
  3. `getScrobbles` from/to/limit/id filters exact.
  4. unknown id → error 70.
  5. LB link (mock) → scrobble → mock receives `submit-listens`
     within ≤ 2 ticks; unlink → no further submits.
  6. LF link (mock web-auth: callback → auth.getSession →
     user.getInfo) → scrobble → `track.scrobble` batch received;
     star → `track.love`; unstar → `track.unlove`.
  7. retry: mock 500 once then 200 → row succeeds, outbox empty.
  8. unlinked user: scrobble → outbox empty.
  9. **(delta v1.32, phase 4)** the mock Last.fm now also serves
     `artist.gettoptracks` and `track.getsimilar` with deterministic
     fixture names: `getTopSongs?artist=Test Artist` emits the
     mock's LF rank order with non-local entries filtered; a
     `track.getsimilar` match boosts its in-pool song to the front of
     `getSimilarSongs`; the mock request log proves the LF calls;
     the similar list stays deterministic across repeated calls.

## 5. Owner manual test (pending)

- **Dino:** play 5 tracks (1 skipped early) → `getScrobbles` (curl)
  shows exactly the right 4, no dupes on re-play.
- **Dino + curl:** scrobble → verify on **Last.fm** web (async, ≤
  minutes) + **ListenBrainz** submissions page; star a track → loved
  sync on Last.fm.

## 6. Result (2026-11-13)

Code complete, conformance green on both engines. Owner manual pass
(§5) still pending.

- **Unit:** `go test -tags sqlite_fts5 ./...` fully green — new
  coverage for the MD5 api_sig signer (test vectors), the
  outbox worker (batching, backoff, drop-after-5, LF partial
  success), and the integrations repos.
- **Repo parity:** `TestRepoParity` phase 9 (outbox enqueue/claim/
  done/drop, link get/set/delete, `getScrobbles` filters, scrobble
  dedupe window) green on SQLite and Postgres.
- **Conformance:** `m5-pass.sh` (SQLite) and `m5-pass-pg.sh`
  (Postgres) **47/47 each, 0 fails** — §4 items 1–8 plus the LF
  fail-once retry and LB/LF unlink-no-submit assertions.
- **Bugs found + fixed during verification (both legs):**
  1. **LF OAuth callback** read `r.Form` before the auth middleware
     ran `ParseForm` on the unauthenticated route, so the callback
     always saw an empty `state`. Fixed by calling `r.ParseForm()`
     at the top of `lastFMPendingHandler`/callback.
  2. **`event_time` timezone skew (Postgres only):** the outbox
     worker stored `time.Now()` (process-local wall clock) into the
     `timestamp` column and pgx decodes it back as UTC, so on a
     +08:00 host the ListenBrainz `listened_at` / Last.fm
     `timestamp` came back +8 h. Fixed by canonicalizing
     `EventTime` to UTC in `EnqueueOutbox` (the bookkeeping columns
     `next_attempt_at`/`created_at` stay in the process-local
     convention they are written and compared in).
  3. **Non-deterministic similar-songs order (Postgres only):** the
     similar/genre track queries ordered by `sort_title` alone, so a
     title tie (two `Track A`) let Postgres reorder rows across
     calls. Added a `, t.id` tie-break to
     `GetTracksByArtist`, `GetTracksByGenresExcludingArtist`, and
     `GetSongsByGenre` (the last also stabilizes `LIMIT/OFFSET`
     paging). Re-verified `m1-pass`/`m1-pass-pg` **57/57 each**.
- **Read-path fix (pre-existing, surfaced by the harness):** the
  track SELECT joined `track_stats` for `rating`/`starred_at` but
  never read `play_count`/`play_date`, so `getSong`/`getAlbum`
  reported `playCount` = 0 after a scrobble. Both track queries now
  select `play_count`/`play_date`, `TrackModel` carries them, and
  `ToAPI` populates `Child.PlayCount` + `Played` (preferring the
  per-user stats last-played over the scanner's `played_at`).
