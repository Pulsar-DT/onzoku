# Configuration & Environment

Onzoku resolves bootstrap configuration in strict precedence order:

```text
CLI flags  >  ONZOKU_* environment variables  >  JSON config file  >  defaults
```

Live runtime settings edited in **Kikite → Settings → Server admin → Settings** (via `/rest/onzoku/settings`) are persisted to `<data>/server_settings.json` and overlaid at startup and runtime without restarting the server.

---

## CLI Flags

The `onzoku` binary accepts five CLI flags:

| Flag | Default | Description |
|---|---|---|
| `--config <path>` | `$ONZOKU_CONFIG`, else `config.json` if present | Path to JSON config file. |
| `--host <addr>` | `$ONZOKU_HOST`, else `0.0.0.0` | HTTP listen address. |
| `--port <n>` | `$ONZOKU_PORT`, else `4100` | HTTP listen port (`1`–`65535`). |
| `--data <dir>` | `$ONZOKU_DATA`, else `./data` | Persistent data directory for DB, caches, keys, and logs. |
| `--log-level <lvl>` | `$ONZOKU_LOG_LEVEL`, else `info` | Log verbosity: `debug`, `info`, `warn`, or `error`. |

---

## Environment Variables (`ONZOKU_*`)

Boolean environment variables accept `true`/`false`, `on`/`off`, `1`/`0`, or `yes`/`no` (case-insensitive).

### Core & Storage

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_CONFIG` | `config.json` | Path to JSON configuration file. |
| `ONZOKU_HOST` | `0.0.0.0` | HTTP bind address. |
| `ONZOKU_PORT` | `4100` | HTTP listen port. |
| `ONZOKU_TRUSTED_PROXIES` | — | Comma-separated trusted proxy IPs or CIDRs (e.g. `127.0.0.1,10.0.0.0/8`) allowed to supply `X-Forwarded-For` / `X-Real-IP` for rate-limiting and client IP extraction. |
| `ONZOKU_DATA` | `./data` | Persistent data directory. |
| `ONZOKU_LIBRARIES` | — | Comma-separated music library root paths (e.g. `/music,/podcasts`). |
| `ONZOKU_DB` | `postgres` | Database engine: `postgres` or `sqlite`. |
| `ONZOKU_DB_DSN` | `postgres://onzoku:onzoku@localhost:5432/onzoku` | PostgreSQL connection string (required when `ONZOKU_DB=postgres`). |
| `ONZOKU_PUBLIC_URL` | — | External base URL (`http://` or `https://`) for shares, federation, invites, and Discord buttons. |
| `ONZOKU_MASTER_KEY` | Auto-generated | AES key for encrypting stored passwords and tokens (16, 24, or 32 raw bytes, or 64 hex chars). If unset, Onzoku generates and persists a 32-byte hex key at `<data>/master.key` (`0600`). |
| `ONZOKU_WEB_DIR` | — | Serve a custom static web frontend directory instead of the embedded Kikite Web SPA. |

### Scanning, Watcher & Audio

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_SCAN_WORKERS` | `NumCPU` | Concurrent library scanner workers (`>= 0`). |
| `ONZOKU_SCAN_BATCH` | `0` | Scanner DB batch size (`0` = automatic). |
| `ONZOKU_SCAN_INTERVAL` | `0` | Periodic scan interval in seconds (`0` = disabled). |
| `ONZOKU_INOTIFY` | `false` | Legacy Linux `inotify` watcher flag. |
| `ONZOKU_WATCH` | `false` | Enable cross-platform `fsnotify` real-time library watcher. |
| `ONZOKU_WATCH_DEBOUNCE` | `5s` | Go duration debounce window before triggering an incremental scan (must be `> 0`). |
| `ONZOKU_COMPUTE_REPLAYGAIN` | `true` | Compute EBU R128 ReplayGain tags via FFmpeg when missing. |
| `ONZOKU_FFMPEG_PATH` | `ffmpeg` | Path to the `ffmpeg` binary. |
| `ONZOKU_TRANSCODE_WORKERS` | `NumCPU` | Concurrent FFmpeg transcode workers (minimum `1`). |
| `ONZOKU_TRANS_CACHE_DIR` | `<data>/transcode` | Directory for cached transcoded streams. |
| `ONZOKU_TAGGER_PYTHON` | — | Path to a pre-built Python interpreter containing `beets`, `pyacoustid`, and `requests` (set to `/opt/tagger-venv/bin/python` in the official Docker image). |

### Uploads, Podcasts & Caches

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_UPLOAD_FOLDER` | `Uploads` | Upload landing directory (relative to library root or absolute path). |
| `ONZOKU_UPLOAD_MAX_MB` | `500` | Maximum single upload file size in MB (minimum `1`). |
| `ONZOKU_UPLOAD_MAX_UNPACKED_MB` | `4096` | Maximum total unpacked archive size in MB (minimum `1`; ZIP-slip and bomb protected). |
| `ONZOKU_PODCAST_MAX_MB` | `500` | Maximum podcast episode download size in MB (minimum `1`). |
| `ONZOKU_AUTH_CACHE_SIZE` | `1000` | Auth lookup LRU cache entry cap. |
| `ONZOKU_METADATA_CACHE_SIZE` | `5000` | Metadata lookup LRU cache entry cap. |
| `ONZOKU_COVER_CACHE_SIZE` | `512` | Cover art disk cache cap in MB (minimum `1`). |
| `ONZOKU_TRANS_CACHE_SIZE` | `1024` | Transcode disk cache cap in MB (minimum `1`). |

### Federation & Logging

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_FEDERATION` | `false` | Enable cross-server Federated Listen-Along sessions. |
| `ONZOKU_FEDERATION_ALLOW_PRIVATE` | `false` | Allow federation peer URLs resolving to private/LAN IP ranges (disables private-IP SSRF rejection for trusted LANs). |
| `ONZOKU_FEDERATION_CACHE_MB` | `500` | Federated media and cover art disk cache cap in MB (minimum `1`). |
| `ONZOKU_LOG_LEVEL` | `info` | Log level: `debug`, `info`, `warn`, or `error`. |
| `ONZOKU_LOG_RING` | `5000` | In-memory log ring buffer capacity for **Server Admin → Logs** (minimum `100`). |

### Integrations & Lyrics Providers

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_MUSICBRAINZ_BASE` | — | Custom MusicBrainz API base URL. |
| `ONZOKU_MUSICBRAINZ_ARTISTINFO_AFTER_SCAN` | `false` | Automatically enrich artist bios/images after scans. |
| `ONZOKU_MUSICBRAINZ_ALBUMINFO_AFTER_SCAN` | `false` | Automatically enrich album metadata after scans. |
| `ONZOKU_MUSICBRAINZ_RATE` | `1` | MusicBrainz API request rate limit (requests/sec, `>= 0`). |
| `ONZOKU_LISTENBRAINZ_BASE` | — | Custom ListenBrainz API base URL. |
| `ONZOKU_LISTENBRAINZ_SYNC_MIRROR` | `false` | Mirror ListenBrainz play history. |
| `ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN` | `false` | Sync ListenBrainz after library scans. |
| `ONZOKU_LRCLIB_BASE` | — | Custom LRCLib API base URL. |
| `ONZOKU_LRARED_BASE` | — | Custom lrc.red API base URL. |
| `ONZOKU_NETEASE_BASE` | — | Custom NetEase Cloud Music lyrics API base URL. |
| `ONZOKU_CAA_BASE` | — | Custom Cover Art Archive base URL. |

---

## JSON Config File (`config.json`)

You can configure all bootstrap options in a JSON file (see [`config.example.json`](../config.example.json) in the repository root). Pass it via `--config /path/to/config.json` or `ONZOKU_CONFIG`, or place `config.json` in the working directory.

---

## Live Runtime Settings (`server_settings.json`)

Administrators (`PermAdmin`) can view and update the following settings live via **Kikite → Settings → Server admin → Settings** (`GET/POST /rest/onzoku/settings`), persisted to `<data>/server_settings.json`:

- `federationEnabled`, `federationAllowPrivate`, `federationCacheMB`
- `watchEnabled`, `watchDebounceSeconds`
- `scanInterval` (Go duration string such as `30m`, `6h`, or empty/`0` to disable)
- `computeReplayGain`
- `uploadFolder` (must be a relative path within the library root)
- `logLevel` (`debug`, `info`, `warn`, `error`)
- `publicUrl` (`http://` or `https://` base URL; clearing it restores `X-Forwarded-Host` / `X-Forwarded-Proto` fallback)

---

## Data & Cache Directory Layout

Everything Onzoku persists (outside your music libraries and external PostgreSQL DB) lives under `ONZOKU_DATA` (default `./data`, `/data` in Docker):

```text
<data>/
├── onzoku.db              # SQLite database (when ONZOKU_DB=sqlite)
├── master.key             # Auto-generated 32-byte hex AES key (0600) if ONZOKU_MASTER_KEY is unset
├── server_settings.json   # Live runtime settings overlay
├── logs/
│   └── onzoku.log         # Rotating server log file
├── transcode/             # Budgeted transcode disk cache (or ONZOKU_TRANS_CACHE_DIR)
├── lyrics/                # Disk cache for external lyrics lookups (<sha256>.txt)
├── covers/                # Cover art disk cache
└── ...                    # Optional Python venvs (sonic / tagger) & federation cache
```

> **Master Key Warning:** If you back up your database, also back up `<data>/master.key` (or set `ONZOKU_MASTER_KEY` explicitly). Losing the master key invalidates encrypted user passwords and integration tokens (Discord, ListenBrainz).

---

## Database Engines: PostgreSQL vs. SQLite + FTS5

Onzoku maintains strict **dual-DB parity** between PostgreSQL and SQLite:

- **PostgreSQL (`ONZOKU_DB=postgres`, default):** Recommended for large libraries, concurrent multi-user streaming, and production Docker stacks. Uses PostgreSQL full-text search (`tsvector` + `ts_rank` with `ILIKE` fallback) and the schema in `internal/db/postgres/ddl.sql`.
- **SQLite (`ONZOKU_DB=sqlite`):** Zero-dependency single-file database at `<data>/onzoku.db`, configured with **WAL mode**, separate **read and write connection pools** (`ReadDB()` / `DB()`), **FTS5** full-text search, and **256 MiB mmap**. Requires building with `-tags sqlite_fts5` and `CGO_ENABLED=1`.

---

## FFmpeg Transcoding & Linear MP4/AAC Streaming

Onzoku uses FFmpeg for on-demand audio transcoding and exposes admin-managed **Transcode Profiles** (`/rest/onzoku/transcodeProfile`) directly to clients like Kikite.

### Supported Output Formats & Encoders

| Format | FFmpeg Codec | Container / Streaming Flags |
|---|---|---|
| `opus` | `libopus` | Ogg (`-page_duration 100000`) |
| `aac` | `aac` | Fragmented MP4 (`-movflags frag_keyframe+empty_moov+default_base_moof -frag_duration 1000000`) |
| `mp3` | `libmp3lame` | MP3 |
| `ogg` | `libvorbis` | Ogg (`-page_duration 100000`) |
| `flac` | `copy` (if source is FLAC) or `flac` | FLAC |

### Why `-frag_duration 1000000` Matters for MP4/AAC

Because audio-only transcodes strip video (`-vn`), FFmpeg's `frag_keyframe` flag alone cannot split on video keyframes and would buffer an entire track into a single oversized `moof` box, causing backward seeks or stalls on linear HTTP streams. Onzoku passes `-frag_duration 1000000` (1 second in microseconds) alongside `-movflags frag_keyframe+empty_moov+default_base_moof` and `-flush_packets 1`, ensuring smooth, low-latency linear MP4/AAC streaming across browsers, mobile players, and `libmpv`/`ffmpeg` clients.

### Transcode Cache & Concurrency

- Concurrent transcodes are bounded by `ONZOKU_TRANSCODE_WORKERS` (default `NumCPU`).
- Completed transcodes are atomically written to `ONZOKU_TRANS_CACHE_DIR` and LRU-evicted once total disk usage exceeds `ONZOKU_TRANS_CACHE_SIZE` (default `1024` MB).
- Admins can inspect cache usage via `/rest/onzoku/transcodeStats` and clear cached files via `/rest/onzoku/transcodeClear`.
