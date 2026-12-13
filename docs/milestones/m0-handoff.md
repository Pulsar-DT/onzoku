# M0 — Foundation: handoff & owner test checklist

Status: **built, self-verified, owner manual pass done (2026-11-02),
one-command full pass green 40/40.**
Git is paused per your call — nothing committed or pushed. The file list
at the bottom is everything to commit when you're ready.

Spec: `docs/milestones/m0-foundation.md` (locked). Tech spec delta v1.2
references this slice.

## What was verified (automated, all green)

| Check | Result |
|---|---|
| `go build -tags sqlite_fts5 ./...` | OK |
| `go vet -tags sqlite_fts5 ./...` | OK |
| `golangci-lint run ./...` | 0 issues |
| `go test -tags sqlite_fts5 ./... -count=10` | 5 packages, stable ×10 |
| Conformance **core** (local binary) | 21/21 (20 + tokenInfo positive with API key) |
| Conformance **sweep** (all 81 routes, auth + no-auth) | 162/162 |
| Conformance **all** (inside scratch container) | 182/182 |
| Container boot → ping → SIGTERM → **exit 0** | OK |
| Full owner manual pass (`manual-pass.sh`, 40 checks) | 40/40 (2026-11-02) |
| Fresh `./data` default boot (`make run`, port 4100) | OK |

Unit tests cover: config precedence (flags > env > file > defaults) +
validation, log ring FIFO/eviction, slog fanout (stdout+file+ring) and
level filtering, param parsing + version gate + error matrix, all three
auth modes + `enc:` hex + API-key hashing, middleware auth flow end-to-end
(real DB, real router), XML/JSON/JSONP envelopes, migration idempotence
(9 migrations, double-apply no-op).

Two real bugs the tests caught and are fixed:

1. **Middleware** — error envelopes before auth completed ignored `f=json`
   (responded XML). Params are now put in the request context immediately
   after parsing.
2. **Responder** — when `ParseParams` itself fails (code 10/20/43), the
   format now falls back to the raw `f=` query param so error envelopes
   match the client's ask.
3. **Master key** — `auth.go` silently fell back to a *hardcoded* 32-byte
   constant when `ONZOKU_MASTER_KEY` was unset, so passwords "survived"
   restarts with a key anyone reading the source already knew, and an
   invalid key size surfaced as a cryptic `crypto/aes: invalid key size`
   deep in init. Now `subsonic.InitMasterKey()` (called once from
   `main`) generates a **random per-boot key** when the env var is unset
   (log warns that stored passwords won't survive restart), and rejects
   a set key that isn't exactly 16/24/32 bytes with a clear error.
   Verified end-to-end by manual-pass §6 (same key survives, random key
   does not) and `TestInitMasterKey*`.

## How to run it (manual pass)

```sh
cd onzoku

# build + run with defaults (port 4100, data dir ./data)
make run

# ... or explicit:
./dist/onzoku --data ./data --port 4100 --log-level debug
# flags: --config --host --port --data --log-level
# env:   ONZOKU_* (see tech spec §3.3 table) — ONZOKU_MASTER_KEY is env-only

# in another terminal:
curl "http://localhost:4100/rest/ping.view?c=x&v=1.16.1&u=admin&p=password&f=json"

# conformance:
sh docs/conformance/conformance.sh all          # core + sweep
ONZOKU_APIKEY=... sh docs/conformance/conformance.sh core   # enables tokenInfo positive

# container:
make docker && make smoke                        # build, boot, ping, SIGTERM, assert exit 0

# full CI-equivalent:
make ci                                          # vet, lint, test, docker smoke
```

Default credentials on first boot: **admin / password** (the server logs a
warning telling you to change it). `changePassword.view` exists but isn't
gated at M0 — treat `./data` as throwable.

## Config system

There **is** one — precedence **CLI flag > `ONZOKU_*` env > config file
(JSON, optional) > default**, locked in `m0-foundation.md` §1, implemented
in `internal/config/config.go`:

| Setting | Flag | Env | config.json | Default |
|---|---|---|---|---|
| Host | `--host` | `ONZOKU_HOST` | `server.host` | `0.0.0.0` |
| Port | `--port` | `ONZOKU_PORT` | `server.port` | `4100` |
| Data dir | `--data` | `ONZOKU_DATA` | `paths.data` | `./data` |
| Log level | `--log-level` | `ONZOKU_LOG_LEVEL` | `logging.level` | `info` |
| Config path | `--config` | `ONZOKU_CONFIG` | — | `config.json` in CWD if present |
| Libraries | — | `ONZOKU_LIBRARIES` (comma-sep) | `libraries` | none |
| Scan workers / interval | — | `ONZOKU_SCAN_WORKERS` / `ONZOKU_SCAN_INTERVAL` | `scan.workers` / `scan.interval` | CPU count / off |
| inotify | — | `ONZOKU_INOTIFY` | `scan.inotify` | off |
| ffmpeg path | — | `ONZOKU_FFMPEG_PATH` | `server.ffmpegPath` | `ffmpeg` |
| Transcode dir / size | — | `ONZOKU_TRANS_CACHE_DIR` / `ONZOKU_TRANS_CACHE_SIZE` | `paths.transcode` / `cache.transcodeMB` | `$DATA/transcode` / 1024 |
| Cover cache | — | `ONZOKU_COVER_CACHE_SIZE` | `cache.coverMB` | 512 MB |
| Log ring | — | `ONZOKU_LOG_RING` | `logging.ring` | 5000 lines |
| Auth / metadata cache | — | — | `cache.authSize` / `cache.metadataSize` | 1000 / 5000 |
| Password key | — | `ONZOKU_MASTER_KEY` (env-only) | — | random per boot |

Example (every key optional — partial files keep defaults):

```json
{
  "server":    { "port": 8080, "ffmpegPath": "/usr/bin/ffmpeg" },
  "paths":     { "data": "/var/lib/onzoku", "transcode": "/var/cache/onzoku" },
  "libraries": ["/media/music"],
  "logging":   { "level": "debug", "ring": 10000 },
  "scan":      { "workers": 4, "interval": 3600, "inotify": true },
  "cache":     { "authSize": 2000, "metadataSize": 8000, "coverMB": 1024, "transcodeMB": 2048 }
}
```

Bad values fail fast with a clean error and non-zero exit (no panic) —
covered by `config_test.go` and the manual pass script.

## M0 manual checklist (per locked slice)

**One-command pass (recommended):**

```sh
sh docs/conformance/manual-pass.sh        # add --keep to retain workdirs
```

Runs the *entire* checklist below automatically with per-item
PASS/FAIL — fresh boot, full data-dir layout, log format, the complete
config system (defaults, flag, env, file, implicit CWD `config.json`,
all precedence combos, validation failures incl. bad `ONZOKU_MASTER_KEY`
size), conformance core+sweep (182 checks), all three auth modes,
graceful shutdown + restart integrity, `ONZOKU_MASTER_KEY` persistence
semantics (same key survives / random key does not), SIGKILL recovery
(DB integrity after hard kill), and CLI edge cases (`--help`,
port-already-in-use clean error). Uses throwaway data dirs and runs each
server from its own workdir (so a caller's CWD `config.json` can't leak
in); ports 4100–4960 must be free. Result on 2026-11-02: **40/40 PASS**.

Manual checklist (what the script covers, if you want to do it by hand):

- [ ] **Fresh boot** — `make run` with an empty/absent data dir: creates
      `./data/{onzoku.db,logs/onzoku.log,transcode}`, listens on **4100**,
      structured log lines (`time=... level=... component=...`) visible
      on stdout and in `./data/logs/onzoku.log`.
- [ ] **Clean shutdown** — `Ctrl-C` (or `kill -TERM`): log shows
      `shutdown signal received` → `pause scan` → `shutdown complete`,
      exit code 0. Restart: DB intact, no re-migration (log shows
      `database schema up to date` only, no `applying migration`).
- [ ] **Conformance gate** — `sh docs/conformance/conformance.sh core`:
      ping + getLicense OK in XML+JSON+JSONP; wrong password → 40;
      missing params → 10; conflicting auth → 43; bad API key → 44;
      client newer → 20. (I ran it: 20/20 — re-run on your pass.)
- [ ] **Auth modes** — positive once each: password (`u`/`p`),
      `enc:` hex password, token+salt (`t`/`s`, MD5 of password+salt).
      (I ran all three against the router in tests + password/enc via
      curl.)
- [ ] **Log format** — structured text lines with `component=` field.

No scanning, browsing, or playback at M0 — that's M1+.

## New / changed files (commit inventory)

**New:**

- `cmd/main/main.go` (rewritten — was 19-line placeholder)
- `internal/config/config.go` (rewritten — `Load(LoadOptions)`, full
  precedence chain, derived paths, validation)
- `internal/logging/logging.go` + `internal/logging/logging_test.go`
- `internal/server/server.go` (rewritten — no-panic `NewServer`, `Run()`
  with graceful shutdown: signal → 5 s grace → scan-pause hook → DB close)
- `internal/server/responder.go` (renamed from `reponder.go` + raw-query
  format fallback)
- `internal/server/media_retrieval_handlers.go` (renamed from
  `media_retreival_handlers.go` + `config.DataDir`)
- `internal/server/middleware.go` (params-in-context fix)
- `internal/server/auth_test.go`, `internal/server/responder_test.go`
- `internal/subsonic/auth_test.go`, `internal/subsonic/params_test.go`
- `internal/db/schema/schema_test.go`
- `internal/config/config_test.go`
- `docs/conformance/conformance.sh` (core + sweep, POSIX sh + curl + jq)
- `docs/conformance/manual-pass.sh` (full M0 owner pass, 40 checks)
- `docs/milestones/m0-foundation.md` (locked slice)
- `docs/milestones/m0-handoff.md` (this file)
- `Dockerfile` (golang:1.26-alpine static build → `FROM scratch`
  runtime 14.1 MB + alpine `debug` target 27.8 MB)
- `config.example.json` (documented example of every config-file key)
- `Makefile` (`build run test vet lint conformance docker docker-debug
  smoke ci clean`)
- `.github/workflows/ci.yml` (vet+lint+test, then container boot/SIGTERM
  smoke — runs once you push)
- `.golangci.yml` (govet, ineffassign, staticcheck, unused)

**Changed:**

- `internal/subsonic/auth.go` (master-key fix — `InitMasterKey()`:
  random per-boot key when `ONZOKU_MASTER_KEY` unset, 16/24/32-byte
  validation, ephemeral warning)
- `cmd/main/main.go` (calls `subsonic.InitMasterKey()` at startup)
- `internal/db/schema/apply_schema.go` (slog-based migration logging)
- `internal/cache/cache.go` (`CoverMB`/`TranscodeMB` field renames)
- `internal/server/routes.go` (getChatMessages slash fix)
- `go.mod` / `go.sum` (dropped unused `modernc.org/sqlite`)
- `docs/tech-spec.md` (delta v1.2 header + M0 section)
- `.gitignore` (`dist/`)

## Notes & gotchas

- **`sqlite_fts5` build tag is required** (007_search.sql uses FTS5).
  Every build entry point carries it (`make *`, Dockerfile).
- **Dockerfile: `make docker` builds the `runtime` target = `FROM scratch`**
  (14.1 MB; was 27.7 MB alpine). The binary is now **fully static**
  (`-ldflags "-s -w -extldflags -static"` — musl static libc, the one safe
  static-link case; CGO sqlite amalgamation unchanged). The scratch image
  carries the CA bundle (CGO Go uses the system trust store for TLS).
  No shell in scratch — `make docker-debug` builds the same static binary
  on alpine (27.8 MB) with a shell for `docker exec`. Both run as uid 1000
  with a pre-owned `/data` volume. Verified: scratch boot → ping →
  SIGTERM → exit 0.
- `ONZOKU_MASTER_KEY` is **env-only by design** (locked in slice §1.4) and
  must be exactly 16, 24, or 32 bytes (anything else is a clean error at
  boot). Without it, a random key is generated per boot and the log warns
  that stored passwords won't decrypt after a restart. Set it for
  anything persistent.
- M7 placeholder admin panel + spec §8.3 delta for it still pending
  logging (your call to confirm).
