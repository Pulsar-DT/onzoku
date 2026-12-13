# M7 — Admin API + bundled panel — spec slice (delta v1.9)

Status: **LOCKED 2026-11-13** (delegated authority). Tech-spec §8
(admin model, locked) + M7 block in §9. Every `onzoku/*` endpoint is
real, no stubs; the web host ships a working panel, not a placeholder.

## 1. Scope

1. **Onzoku detection** — `onzoku/v1` extension advertised by
   `getOpenSubsonicExtensions`; build version wiring (ldflags).
2. **`onzoku/apiKey`** — create / list / revoke (label + optional expiry).
3. **`onzoku/scan`** — trigger / status / force / pause, per library.
4. **`onzoku/server`** — vitals: version, uptime, DB size/FTS health,
   FFmpeg presence, library counts.
5. **`onzoku/logs`** — ring-buffer query (level, text search, tail
   cursor, limit) + `.log` download.
6. **`onzoku/integrations`** — M5 surface + per-user scoping (`user`
   param).
7. **`onzoku/transcodeProfile`** — profile CRUD + per-user / per-client
   overrides.
8. **`onzoku/library`** — list / add / remove / force-rescan (DB is
   source of truth).
9. **`/admin/` web host** — embedded panel (five ops essentials),
   bundled into the binary at build time.
10. **Conformance** — `m7-pass.sh` (+ `-pg` twin).

Out of scope (1.0):

- API-key scoping beyond user + expiry (no endpoint scopes).
- Log persistence / rotation beyond the in-memory ring; querying
  historical `onzoku.log` files.
- Admin audit log.
- Panel i18n / themes beyond the client tokens; user management beyond
  list in the web host (tech-spec §8.3: web shows "Users (list)").
- Replacing `webadmin/` with the Flutter web build automatically
  (client-side delta — the directory is the slot; the server contract
  — API + `/admin/` route — does not change).
- Per-key rate limiting.

## 2. Decisions

### 2.1 Code layout + conventions

- New package `internal/admin/` (tech-spec §4.2 slot): response types
  + pure param parsing (unit-tested), consumed by `internal/server`
  handlers — same wiring as every other handler.
- `internal/webadmin/` (tech-spec §4.2 slot): the panel as static
  files, `embed.FS`, served by `internal/server`. Tech-spec says the
  panel source lives in the client; M7 ships a **vanilla static build**
  (no framework, no build step, no external assets) as the web
  artifact in the slot. The client's Flutter web build replaces the
  directory content later; nothing in the server changes.
- Routes: `GET|POST /rest/onzoku/<name>` (no `.view` — matches the
  existing `onzoku/integrations` routes), standard auth chain, all
  `authenticated(subsonic.PermAdmin, …)`. XML + JSON via `f=`.
- **One endpoint per §8.2 row; the `action` param selects the
  operation.** Missing/unknown `action` → error 10.
- Errors: 10 = missing/bad `action` or required param; 70 = unknown id
  (key / profile / library / user); 60 = non-admin (middleware);
  50 = everything else.
- Envelope: the standard `subsonic-response` (`serverVersion` attr
  already = `subsonic.Version`). Onzoku payloads are camelCase
  `onzoku*` elements inside it (no new root — clients already parse
  this envelope):

  | Element | Children |
  |---|---|
  | `onzokuApiKeys` | `onzokuApiKey` items |
  | `onzokuScan` (aggregate attrs) | `onzokuLibraryScan` items |
  | `onzokuServerInfo` | sub-structures, see §2.5 |
  | `onzokuLogEntries` (attrs `next`, `count`, `capacity`) | `onzokuLogEntry` items |
  | `onzokuTranscodeProfiles` | `onzokuTranscodeProfile` items + `prefs` → `onzokuTranscodePref` |
  | `onzokuLibraries` | `onzokuLibrary` items |

### 2.2 `onzoku/v1` detection + version wiring

- `getOpenSubsonicExtensions` (unauthenticated — the probe surface)
  gains one entry: name `onzoku`, versions `[1]`, `serverVersion` attr,
  capability list (exactly):
  `apiKey`, `integrations`, `library`, `logs`, `scan`, `server`,
  `transcodeProfile`.
- `types.OpenSubsonicExtension` gains optional `ServerVersion string`
  + `Capabilities []string` (both omitempty — every other entry is
  byte-identical in both formats, verified in conformance).
- Version wiring: Makefile `build`, Dockerfile, and the CI `test` job
  set `-X internal/subsonic.Version`, `-X …GitCommit`,
  `-X …BuildDate`. Values: `git describe --tags --always --dirty`
  (fallback `dev`) / short hash (fallback `unknown`) / UTC RFC3339
  build date.

### 2.3 `onzoku/apiKey`

- `action=create` — `name` (required, label), `user` (optional
  username, default = caller), `expires` (optional RFC3339). Key =
  16 random bytes → 32 hex chars, stored as SHA-256 (existing
  `HashAPIKey`); the response item carries the plaintext `key`
  exactly once.
- `action=list` — every key, every user (admin view): `id`, `userId`,
  `user`, `name`, `createdAt`, `expiresAt` (absent = no expiry).
- `action=revoke` — `id` (required); unknown → 70.
- Errors: unknown `user` on create → 70; missing `name` → 10.
- Created keys authenticate through the existing
  `apiKeyAuthentication` path — `tokenInfo` already validates +
  enforces expiry; no auth changes.

### 2.4 `onzoku/scan`

- `action=status` — one row per library: `libraryId`, `name`, `path`,
  `state` (`idle` | `scanning` | `paused`), `phase`, `processed`,
  `total`, `lastScan`, `errors[]`. Aggregate on `onzokuScan`:
  `scanning`, `paused`, `processed`, `total`, `lastScan`.
- `action=trigger` — optional `libraryId` (omitted = all). Resumes
  paused scan rows for the target; starts fresh rows for the rest;
  idempotent (an in-flight library gets no new row). Response =
  status.
- `action=pause` — optional `libraryId`. Pauses in-flight scans at
  the next batch boundary; the scan row is persisted `paused`; a
  paused scan is **not** auto-resumed on boot (pause is intent).
  `trigger` resumes. A pause requested after finalize has started
  completes the scan (documented no-op).
- `action=force` — optional `libraryId`. Clears the target root's
  manifest rows before running, so the diff treats every file as new
  → full re-parse + re-hash. In-flight target → no-op, returns status.
- Engine API (`internal/scanner`):
  - `Trigger(ctx, libraryID int) (started, resumed []int, err)` —
    `0` = all libraries.
  - `Pause(ctx, libraryID int) (paused int, err)` — `0` = all.
  - `Force(ctx, libraryID int)` — Trigger + manifest clear.
  - `Start` becomes `Trigger(ctx, 0)` — standard `startScan` /
    `getScanStatus` handlers and payloads are unchanged.
- Pause gate: checked in (a) the hash-resolution loop, (b) between
  parse commit batches, (c) the CAA cover loop. On trip: release
  `writeMu`, mark the row `paused` (phase `paused`), end the
  goroutine. Resume = `begin()` the same scan-row id again →
  `run()` re-runs idempotently (walk + diff are pure functions of
  (filesystem, DB) — the existing resume invariant).
- `scan.status` gains the value `paused` (TEXT column, no DDL change
  on either engine — no CHECK constraint). Repo: the idempotency
  lookup extends to rows with status `scanning` **or** `paused`
  (paused rows must not be double-started). Boot cleanup (`Resume`)
  extends to `paused` rows: missing library ⇒ marked `interrupted`;
  existing library stays `paused`.

### 2.5 `onzoku/server`

`onzokuServerInfo` payload:

- `version`, `gitCommit`, `buildDate` (the build vars),
- `startedAt` (RFC3339), `uptimeSec` — `Server` records its start
  time at construction,
- `db`: `engine` (`postgres` | `sqlite`), `sizeBytes` (sqlite = data
  file size; pg = `pg_database_size(current_database())`),
  `ftsRows`, `mediaFiles`, `ftsHealthy` (drift = 0 ⇒ healthy;
  sqlite = `search_index` vs `media_file` counts; pg = null
  search-vector rows vs 0),
- `ffmpeg`: `path`, `present`, `version` (first line of `-version`
  against the configured path, run at request time; empty path ⇒
  `present=false`),
- `libraries`: `count`, `songs`, `albums`, `artists`, `sizeBytes`,
  `durationSec` (summed across libraries).

### 2.6 `onzoku/logs`

- `logging.Entry` gains `Seq int64` — the ring assigns a
  process-lifetime monotonic counter (0-based) at `Append`.
- `GET /rest/onzoku/logs` params:
  - `level` — omitted | `info` | `warn` | `error`; **minimum-level**
    semantics (`warn` ⇒ warn+error); invalid → 10.
  - `q` — case-insensitive substring on the line.
  - `after` — int64 seq cursor; returns entries with `seq > after`
    (tail).
  - `limit` — default 200, cap 1000; non-numeric or ≤ 0 ⇒ 200.
- Response `onzokuLogEntries`: entries oldest-first
  `{seq, time (RFC3339), level, line}`; attrs `next` = **highest seq
  in the buffer** (a poller passing `after=next` receives only new
  entries), `count` = entries in buffer, `capacity` = ring size.
- `GET /rest/onzoku/logs/download` — `text/plain; charset=utf-8`,
  `Content-Disposition: attachment; filename="onzoku.log"`, one line
  per entry: `<RFC3339Nano> <LEVEL> <line>` (LEVEL upper-case).
- Buffer size = existing `ONZOKU_LOG_RING` (default 5000).

### 2.7 `onzoku/integrations`

- M5 surface unchanged (status / lastFm link·callback·unlink /
  listenBrainz link·unlink).
- Admin scoping: link / unlink / status accept an optional `user`
  param (username, default = caller) — an admin manages any user's
  links. M5 handlers act on the caller today; this is additive.

### 2.8 `onzoku/transcodeProfile`

- Repo additions (`internal/db`): `ListAllProfiles` (incl. disabled —
  the resolver keeps the enabled-only `ListProfiles`),
  `GetProfile(id)`, `CreateProfile` (custom, `enabled=1`,
  `id=<format>-<bitrate>`), `SetProfileEnabled(id, bool)`,
  `DeleteProfile(id)` (repo rejects built-ins).
- Operations:
  - `list` — all profiles `{id, format, bitRate, builtin, enabled}` +
    all prefs `{userId, user, client, format, bitRate}`.
  - `create` — `format` + `bitrate` (kbps; 0 = copy). Format must be
    in the known codec set (reuse `internal/transcode` validation).
    Duplicate (format, bitRate) → 50 "profile exists".
  - `update` — `id` + `enabled` (0|1); unknown → 70.
  - `delete` — `id`; built-in → 50 "built-in profile cannot be
    deleted".
  - `setOverride` — `user` (default caller) + `client` (optional;
    empty = any client) + `format` + `bitrate` → upsert pref
    (existing `UpsertPref`).
  - `clearOverride` — `user` + `client` (empty = any client) →
    delete; missing pref = 200 no-op (idempotent).
- Overrides feed the existing resolution chain (implicit request
  params) — no resolver change.

### 2.9 `onzoku/library`

- `list` — `{id, name, path, songs, albums, artists, size, duration,
  lastScan, scanning}` from `GetAllLibraries` + the in-progress flag.
- `add` — `path` (absolute, existing directory, not already
  registered — else 10); `name` = basename; inserts the library row
  and **grants access to all existing users** (M6 convention: new
  libraries are visible to everyone; `createUser` already grants all
  to new users). No auto-scan — the admin triggers from the Scan
  area.
- `remove` — `id` (unknown → 70); deletes the library + its
  `user_library_access` rows; media rows cascade on `library_id`
  (verify FKs at implementation; where a cascade is missing, explicit
  deletes in one tx).
- `forceRescan` — `id`; the same operation as
  `onzoku/scan?action=force&libraryId=` (one implementation, two entry
  points).

### 2.10 `/admin/` web host

- `internal/webadmin/` ships the panel as static files:
  `index.html`, `app.js`, `style.css`. Vanilla — no framework, no
  build step, no external assets. `go:embed` ⇒ every `go build`
  contains it (tech-spec: "CI bundles it into the binary" = the
  binary always has it; the container-smoke job asserts `/admin/`
  200).
- Design: the client's tokens — dark base, teal accent (client
  default cyan/teal, client spec §6.1).
- Chrome (identical on every surface): Onzoku wordmark, **"‹ Exit
  admin"** row below it (web host: → `/`), server chip (version from
  `onzoku/server`; hidden until authed). Phone width (< 720px): the
  sidebar becomes horizontal segments.
- Login: username + password **or** API key; stored in
  `sessionStorage`, cleared on exit/logout. Every REST call uses
  `u`/`p` or `apiKey` + `f=json`.
- Areas (hash routes; exact names and order):
  **Overview · Scan · Users · Keys · Logs** —
  - **Overview**: vitals from `onzoku/server` (version, uptime, DB size
    + FTS health, FFmpeg, library counts) + a **live scan card**
    (state, phase, processed/total; 2 s poll while active).
  - **Scan**: per-library table (state / phase / progress /
    lastScan) + a **state-paired primary action**: `Trigger scan`
    when idle, `Pause` while any scan is in progress (one primary,
    not both).
  - **Users**: `getUsers` list (username, roles, maxBitRate). List
    only (web host = five ops essentials).
  - **Keys**: create form (label + optional expiry) + list + revoke.
  - **Logs**: level filter (All / Info / Warn / Error) + text search
    + **auto-refresh** (2 s poll, `after` cursor) + `.log` download.
    One layout on every surface — the client's Logs area is the same
    viewer.
- Routes: `/admin/` → index; `/admin/<asset>` → embedded file;
  `/admin` → 302 `/admin/`; traversal guard (`path.Clean`, reject
  `..` / escapes); unknown → 404. The page itself is unauthenticated
  (the API enforces) — headless-first surface.

### 2.11 Conformance — `m7-pass.sh` (+ `-pg` twin)

Same structure as `m6-pass.sh`: flock on the shared conformance lock,
scratch workdir, two fixture libraries, admin + non-admin user,
SQLite port 4340 / PG twin 4341. Checks (~70):

- **Detection**: `getOpenSubsonicExtensions` contains `onzoku` v1 with
  non-empty `serverVersion` + the exact capability list; all standard
  extensions still present and unchanged.
- **AuthZ**: non-admin → 60 on every `onzoku/*` endpoint and
  `createUser`; admin → 200.
- **server**: version non-empty; `uptimeSec` > 0 and increasing
  between two calls; `db.sizeBytes` > 0; `ftsHealthy=true` on a clean
  scan; ffmpeg `present=true` (host has ffmpeg); library counts match
  the fixture.
- **logs**: entries non-empty; `level=error` filters; `q` matches a
  known component string; `after` tailing (poll, advance, strictly
  newer seqs); `limit` caps; download: `text/plain` +
  `Content-Disposition: attachment` + line format check.
- **apiKey**: create → 32-hex key; `tokenInfo` with key → 200;
  `getUsers` with key → 200; `list` contains it; short-expiry key
  works then fails after expiry; revoke → key rejected; revoke
  unknown id → 70.
- **scan**: status idle (per library, none scanning); `trigger` →
  scanning=true with phase/processed/total, completes; second
  `trigger` while idle → 200 idempotent; `pause` on a live scan →
  state=paused and processed stable across two polls; `trigger`
  resumes to completion; `force` → full reprocess (processed ==
  total == file count); non-admin trigger → 60.
- **library**: list = fixture libraries; `add` third fixture dir →
  appears + every user's access includes it; `add` missing path →
  10; `add` duplicate → 10; `forceRescan` works; `remove` → gone
  (list, access rows, media count); unknown id → 70.
- **transcodeProfile**: list = the 11 builtins; `create` custom →
  listed; duplicate create → 50; `update` enabled=0 → it disappears
  from `getTranscodeDecision`'s options; `delete` custom → gone;
  `delete` builtin → 50; `setOverride` → visible in `list`;
  `clearOverride` → gone, second clear 200.
- **integrations**: status 200 with `lastFm` + `listenBrainz`;
  `user` param accepted.
- **admin web**: `/admin/` 200 text/html; `/admin/app.js` 200;
  `/admin` → 302 → `/admin/`; `/admin/../config.json` → 404 (no
  traversal); `/admin/nope` → 404.
- **Regression**: standard `getScanStatus` / `startScan` still 200;
  `ping`, `getIndex`, `getRandomSongs` baseline.

## 3. Endpoint shapes (frozen — the client delta references these)

All: `GET|POST /rest/onzoku/<name>`, admin only, `f=` xml|json,
`action` selects the operation.

### `onzoku/apiKey`

| action | params | response |
|---|---|---|
| `create` | `name` (req), `user`, `expires` (RFC3339) | `onzokuApiKey` with `key` (plaintext, once), `id`, `userId`, `user`, `name`, `createdAt`, `expiresAt` |
| `list` | — | `onzokuApiKeys` → items `id`, `userId`, `user`, `name`, `createdAt`, `expiresAt` |
| `revoke` | `id` (req) | OK |

### `onzoku/scan`

| action | params | response |
|---|---|---|
| `status` | — | `onzokuScan` (aggregate `scanning`, `paused`, `processed`, `total`, `lastScan`) → `onzokuLibraryScan` items `libraryId`, `name`, `path`, `state`, `phase`, `processed`, `total`, `lastScan`, `errors` |
| `trigger` | `libraryId` | status |
| `pause` | `libraryId` | status |
| `force` | `libraryId` | status |

### `onzoku/server`

`onzokuServerInfo`: `version`, `gitCommit`, `buildDate`, `startedAt`,
`uptimeSec`, `db{engine,sizeBytes,ftsRows,mediaFiles,ftsHealthy}`,
`ffmpeg{path,present,version}`,
`libraries{count,songs,albums,artists,sizeBytes,durationSec}`.

### `onzoku/logs`

Params: `level` (info|warn|error, minimum-level), `q`, `after`,
`limit` (200/1000). Response `onzokuLogEntries` attrs `next`, `count`,
`capacity`; items `seq`, `time`, `level`, `line`.

`onzoku/logs/download` → `text/plain` attachment `onzoku.log`.

### `onzoku/transcodeProfile`

| action | params | response |
|---|---|---|
| `list` | — | `onzokuTranscodeProfiles` (items `id`, `format`, `bitRate`, `builtin`, `enabled`) + `prefs` (items `userId`, `user`, `client`, `format`, `bitRate`) |
| `create` | `format`, `bitrate` | the created profile item |
| `update` | `id`, `enabled` (0\|1) | OK |
| `delete` | `id` | OK |
| `setOverride` | `user`, `client`, `format`, `bitrate` | OK |
| `clearOverride` | `user`, `client` | OK (idempotent) |

### `onzoku/library`

| action | params | response |
|---|---|---|
| `list` | — | `onzokuLibraries` → items `id`, `name`, `path`, `songs`, `albums`, `artists`, `size`, `duration`, `lastScan`, `scanning` |
| `add` | `path` (req) | the added item |
| `remove` | `id` (req) | OK |
| `forceRescan` | `id` (req) | scan status |

### `onzoku/integrations` (M5 surface + delta)

Status: `lastFm{linked,username?}`, `listenBrainz{linked,token?}`
(existing shape). Link/unlink accept optional `user` (admin manages
any user; default caller).

## 4. Owner test (tech-spec M7 block)

- **browser:** full panel pass — trigger scan from the Scan area,
  watch live progress, Pause/Trigger pairing; create + revoke a key;
  user list; Logs area: level filter, search, auto-refresh, `.log`
  download.
- **curl:** every `onzoku/*` endpoint conformance; non-admin user →
  403; `getOpenSubsonicExtensions` lists `onzoku/v1`.
- **Dino:** still fully functional (regression).

## 5. Result (2026-11-13)

Code complete, conformance green on both engines. Owner manual
pass (§4) still pending.

- **Unit:** `go test -tags sqlite_fts5 ./...` fully green; repo
  parity (`ONZOKU_PARITY_PG_DSN` PG leg) green. New coverage: admin
  pure layer (`internal/admin` — key generation/expiry, logs query
  parsing, ring filtering).
- **Conformance:** `m7-pass.sh` (SQLite) and `m7-pass-pg.sh`
  (Postgres) **130/130 each, 0 fails**, stable across repeat runs —
  all §2.11 phases: detection, authZ (60 on every `onzoku/*` route
  for non-admin), server vitals (version/uptime/db/ffmpeg), logs
  (filters/cursor/limit/download), apiKey (create/list/revoke/expiry),
  scan (trigger/pause/resume/force per library), library
  (create/remove + cascade), transcodeProfile (CRUD + decision
  override), integrations (admin scoping), `/admin/` web panel,
  version wiring, standard-endpoint regression.
- **PG-leg bugs found + fixed:** transcode profile insert used int
  literals for boolean columns; `builtin = 0` lacked a rewriter
  rule; `onzoku/server` FTS row count now filters
  `item_type='track'` on PG (matches SQLite semantics).
- **Regression sweep, both engines:** m1 57/57, m4 62/62,
  m5 47/47 (harness updated: integrations `user` param takes a
  username per §2.7), m6 70/70; gofmt + vet clean.
