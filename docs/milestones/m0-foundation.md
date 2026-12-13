# M0 — Foundation: spec slice (locked 2026-11-02)

Scope per tech-spec §9/M0. This slice locks the exact M0 contracts that
§4.3 describes in prose: config precedence, CLI flags, config-file shape,
logging line format, ring buffer semantics, shutdown sequence, and the
conformance harness format. Locked before code; deviations are deltas,
not silent changes.

## 1. Configuration — precedence

**CLI flags > `ONZOKU_*` env vars > config file (JSON, optional) > defaults.**

- The config file is **optional**. Its path: `--config` flag, else
  `$ONZOKU_CONFIG`, else `config.json` in the working directory **if it
  exists**. A missing file is not an error (unlike the old code, which
  auto-generated one).
- Env vars only override when set; unset = inherit file/default.
- Flags only override when explicitly given at launch.

### 1.1 Settings table (exact)

| Setting | Env | Flag | Default | Notes |
|---|---|---|---|---|
| Listen host | `ONZOKU_HOST` | `--host` | `0.0.0.0` | |
| Listen port | `ONZOKU_PORT` | `--port` | **4100** | 1–65535 |
| Data dir (DB, caches, logs) | `ONZOKU_DATA` | `--data` | `./data` | created if missing |
| Libraries (initial) | `ONZOKU_LIBRARIES` | — | — | comma-separated absolute paths; DB is source of truth after first run |
| Log level | `ONZOKU_LOG_LEVEL` | `--log-level` | `info` | `debug/info/warn/error` |
| Scan workers | `ONZOKU_SCAN_WORKERS` | — | CPU count | 0 = CPU count |
| Auto-scan interval (s) | `ONZOKU_SCAN_INTERVAL` | — | `0` (off) | consumed by M2 |
| Inotify watcher | `ONZOKU_INOTIFY` | — | `off` | `on/off/true/false`; consumed by M2 |
| FFmpeg path | `ONZOKU_FFMPEG_PATH` | — | `ffmpeg` | consumed by M3 |
| Transcode cache dir | `ONZOKU_TRANS_CACHE_DIR` | — | `$DATA/transcode` | created |
| Transcode cache size (MB) | `ONZOKU_TRANS_CACHE_SIZE` | — | `1024` | LRU by age |
| Cover cache size (MB) | `ONZOKU_COVER_CACHE_SIZE` | — | `512` | in-memory |
| Log ring buffer (lines) | `ONZOKU_LOG_RING` | — | `5000` | §8.4, consumed by M7 admin API |

Derived paths (not settable): `DB = $DATA/onzoku.db`,
`logs = $DATA/logs/onzoku.log`.

**Out of the config table (decision, logged here):** `ONZOKU_MASTER_KEY`
stays env-var-only (read in `internal/subsonic/auth.go` as today) — it is
secret material, not config-file material, for 1.0.

### 1.2 Config file shape (JSON)

```json
{
  "server":  { "host": "0.0.0.0", "port": 4100, "ffmpegPath": "ffmpeg" },
  "paths":   { "data": "./data", "transcode": "" },
  "libraries": ["/absolute/path/one"],
  "logging": { "level": "info", "ring": 5000 },
  "scan":    { "workers": 0, "interval": 0, "inotify": false },
  "cache":   { "authSize": 1000, "metadataSize": 5000, "coverMB": 512, "transcodeMB": 1024 }
}
```

Partial files are valid — absent keys keep their current value (the file
is unmarshalled over the defaults, then env/flags apply). `paths.transcode`
empty = default `$DATA/transcode`. Old `config.json` fields
(`dbPath`, `log`, `imageSizeMB`, `transcodeSizeMB`) are replaced by the
derived paths / renamed fields; the old file is not migrated.

## 2. Graceful shutdown (exact sequence)

SIGINT/SIGTERM →

1. stop accepting new connections (`http.Server.Shutdown`),
2. in-flight requests finish or get a **5 s grace** (grace constant),
3. scan pause hook (M1/M2 fills it; at M0 it is a no-op with a log line),
4. DB closed (SQLite clean close),
5. log `shutdown complete`, exit 0.

Errors during shutdown are logged; a clean-shutdown path exits 0.

## 3. Structured logging + ring buffer (exact)

- Every log line carries **time, level, component, message, key-values** —
  rendered as `log/slog` text format (e.g.
  `time=2026-11-02T10:00:00.000Z level=INFO msg="..." component=server`).
  That is the canonical format; it is boring, greppable, and what Docker
  shows.
- Sinks: **(a) stdout** (always), **(b) file** `$DATA/logs/onzoku.log`
  (always, created), **(c) in-memory ring buffer** (fixed capacity
  `ONZOKU_LOG_RING`, FIFO eviction). The ring stores `time + level + line`
  per entry, oldest→newest, for the M7 admin API (level filter / search /
  `.log` download happen in the admin API, not in the ring).
- Per-package component via `logger.With("server")` etc. (slog `With`).
- No log rotation at M0 (single file; admin `.log` download is the read
  path). Rotation is an open item, not 1.0 scope.

## 4. Conformance harness format (locked)

Location: `docs/conformance/` (per §4.2 layout). Implementation: POSIX
shell + `curl` + `jq` (both present on the owner's machine; JSONP/XML
checks use grep). No Go, no framework.

- Entry point: `docs/conformance/conformance.sh <core|sweep|all>`
- Server address: `$ONZOKU_URL` (default `http://localhost:4100`),
  credentials: `$ONZOKU_USER`/`ONZOKU_PASS` (default `admin`/`password`) or
  `$ONZOKU_APIKEY`.
- **`core` (the M0 gate):** `ping` / `getLicense` / `tokenInfo`, each in
  **XML, JSON, JSONP**; then the error-code matrix — wrong password →
  `40`, missing credentials → `10`, unknown `apiKey` → `44`,
  `u`+`p`+`apiKey` together → `43`, client version newer than server →
  `20`. Each assertion = exact error `code` in the envelope (or
  `status="ok"`), checked in both XML (grep on attributes) and JSON
  (`jq` on `.["subsonic-response"].status` / `.error.code`).
- **`sweep` (route health):** hit **every registered route** authenticated,
  assert: HTTP 200 + a well-formed `subsonic-response` envelope (XML tag or
  JSON key). Endpoints needing IDs legitimately return error envelopes
  (`10`/`50`) — that is a pass (the pipe works). `startScan` /
  `getScanStatus` are asserted **envelope-only** and reported as
  "registered, unverified" (their content is the M1 fake at this point).
  Unauthenticated sweep: every route without credentials → envelope with
  error `10` or `40`.
- Output: one line per check `PASS/FAIL <route> <case>`, summary +
  non-zero exit on any FAIL.

## 5. M0 boundary (what does NOT change)

- All 80 routes stay registered; handler bodies stay as-is except the
  `routes.go:98` slash fix. Fakes stay fakes (`startScan`/
  `getScanStatus` are the 2-line fakes until M1 — the sweep marks them
  accordingly).
- No scanner, no ingest, no admin API, no `/admin/`.
- Existing 9 migrations + `Apply()` untouched (pinned by unit tests).
- Default first-run admin user (`admin`/`password`, all roles) is kept —
  it becomes a logged warning instead of a silent insert.

## 6. Process deltas for this milestone (owner-agreed 2026-11-02)

1. **Container boot/SIGTERM smoke is CI-automated** (image build → run
   from empty volume → `ping` on 4100 → `docker stop` → assert exit 0).
2. **The M0 owner manual pass runs against the local binary**
   (`make run` / built binary + curl), not the container — the container
   is what CI already verified. **From M1 onward the owner pass is
   live Docker + real library** per the §9 legend.
3. Git is paused per owner: M0 work lands on `main`'s working tree
   uncommitted; the handoff note lists every new/changed file for the
   later commit split (spec vs M0 code).
