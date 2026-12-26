# Configuration & Environment

Onzoku resolves bootstrap configuration in strict precedence order:

```text
CLI flags  >  ONZOKU_* environment variables  >  JSON config file  >  defaults
```

Live runtime settings edited in **Kikite → Settings → Server admin → Settings** (via `/rest/onzoku/settings`) are persisted to `<data>/server_settings.json` and overlaid at startup and runtime without restarting the server.

---

## CLI Flags & Subcommands

The `onzoku` binary accepts five server flags plus a `restore` subcommand for verified backup bundles:

| Flag | Default | Description |
|---|---|---|
| `--config <path>` | `$ONZOKU_CONFIG`, else `config.json` if present | Path to JSON config file. |
| `--host <addr>` | `$ONZOKU_HOST`, else `0.0.0.0` | HTTP listen address. |
| `--port <n>` | `$ONZOKU_PORT`, else `4100` | HTTP listen port (`1`–`65535`). |
| `--data <dir>` | `$ONZOKU_DATA`, else `./data` | Persistent data directory for DB, caches, keys, and logs. |
| `--log-level <lvl>` | `$ONZOKU_LOG_LEVEL`, else `info` | Log verbosity: `debug`, `info`, `warn`, or `error`. |

### Backup Restore CLI (`onzoku restore`)

Restore or verify a `.tar.gz` backup bundle exported via `POST /rest/onzoku/admin/backup/bundle`:

```bash
onzoku restore <bundle.tar.gz> [--verify-only] [--data-dir <dir>] [--master-key <key>] [--allow-key-mismatch]
```

- `--verify-only` — Verifies `manifest.json` SHA-256 checksums, SQLite integrity, and master-key fingerprint compatibility without modifying any files on disk.
- `--data-dir <dir>` (alias `--data`) — Target data directory containing `onzoku.db` (defaults to `$ONZOKU_DATA` or `./data`).
- `--master-key <key>` — Explicit AES master key for fingerprint verification (defaults to `$ONZOKU_MASTER_KEY`, config, or `<data-dir>/master.key`).
- `--allow-key-mismatch` — Proceed even if the bundle's master-key fingerprint does not match (stored encrypted secrets will be unreadable).

---

## Environment Variables (`ONZOKU_*`)

Boolean environment variables accept `true`/`false`, `on`/`off`, `1`/`0`, or `yes`/`no` (case-insensitive).

### Core & Storage

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_CONFIG` | `config.json` | Path to JSON configuration file. |
| `ONZOKU_HOST` | `0.0.0.0` | HTTP bind address. |
| `ONZOKU_PORT` | `4100` | HTTP listen port. |
| `ONZOKU_TRUSTED_PROXIES` | — | Comma-separated trusted proxy IPs or CIDRs (e.g. `127.0.0.1,10.0.0.0/8`) allowed to supply `X-Forwarded-For` / `X-Real-IP`, `X-Forwarded-Host` / `X-Forwarded-Proto`, and reverse-proxy auth headers. |
| `ONZOKU_CORS_ALLOWED_ORIGINS` | `*` *(empty)* | Comma-separated allowed CORS origins (e.g. `https://music.example.com,https://app.example.com`). When empty, sends `Access-Control-Allow-Origin: *`; when set, echoes matching `Origin` with `Vary: Origin`. |
| `ONZOKU_PROXY_AUTH_ENABLED` | `false` | Enable reverse-proxy SSO header authentication (e.g. Authelia, Authentik, Pomerium). Only honored when the direct peer IP matches `ONZOKU_TRUSTED_PROXIES` and no `Authorization` header is present. |
| `ONZOKU_PROXY_AUTH_HEADER` | `Remote-User` | Request header carrying the authenticated username when `ONZOKU_PROXY_AUTH_ENABLED=true`. |
| `ONZOKU_PROXY_AUTH_AUTO_CREATE` | `false` | Automatically provision a standard (non-admin) Onzoku user on first proxy-authenticated request if the username does not exist yet. |
| `ONZOKU_DATA` | `./data` | Persistent data directory. |
| `ONZOKU_LIBRARIES` | — | Comma-separated music library root paths (e.g. `/music,/podcasts`). |
| `ONZOKU_DB` | `postgres` | Database engine: `postgres` or `sqlite`. |
| `ONZOKU_DB_DSN` | `postgres://onzoku:onzoku@localhost:5432/onzoku` | PostgreSQL connection string (required when `ONZOKU_DB=postgres`). |
| `ONZOKU_PUBLIC_URL` | — | External base URL (`http://` or `https://`) for shares, federation, invites, and Discord buttons. |
| `ONZOKU_ADMIN_USER` | `admin` | Initial administrator username created on first boot against an empty database. |
| `ONZOKU_ADMIN_PASSWORD` | *(one-time random)* | Initial administrator password created on first boot (never logged). If unset, Onzoku generates a cryptographically random one-time bootstrap password and logs it once on first boot. |
| `ONZOKU_MASTER_KEY` | Auto-generated | AES key for encrypting stored passwords and tokens (16, 24, or 32 raw bytes, or 64 hex chars). If unset, Onzoku generates and persists a 32-byte hex key at `<data>/master.key` (`0600`). |
| `ONZOKU_WEB_DIR` | — | Serve a custom static web frontend directory instead of the embedded Kikite Web SPA (served with smart cache headers and pre-compressed `.br`/`.gz` sidecars). |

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
| `ONZOKU_TRANS_CACHE_DIR` | `<data>/transcode` | Directory for cached transcoded streams and HLS segments (`<transcode>/hls/`). |
| `ONZOKU_TRANSCODE_REPLAYGAIN` | `off` *(empty)* | Default server-side ReplayGain mode applied during FFmpeg transcoding: `off`/`none`, `track`, or `album` (can be overridden per request via `?replayGain=`). |
| `ONZOKU_TRANSCODE_REPLAYGAIN_PREAMP` | `0` | Preamp offset in dB added to ReplayGain transcoding gain (still clamped by peak clipping protection). |
| `ONZOKU_JUKEBOX_ENABLED` | `false` | Enable the server-side OpenSubsonic Jukebox controller (`jukeboxControl.view`). |
| `ONZOKU_JUKEBOX_BACKEND` | — | Jukebox audio backend: `mpv` (controls `mpv` over Unix domain socket JSON IPC) or `noop` (in-memory mock backend). |
| `ONZOKU_MPV_PATH` | `mpv` | Path to the `mpv` binary when `ONZOKU_JUKEBOX_BACKEND=mpv`. |
| `ONZOKU_TAGGER_PYTHON` | — | Path to a pre-built Python interpreter containing `beets`, `pyacoustid`, and `requests` (set to `/opt/tagger-venv/bin/python` in the official Docker image). |

### Uploads, Podcasts & Caches

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_UPLOAD_FOLDER` | `Uploads` | Upload landing directory (relative to library root or absolute path). |
| `ONZOKU_UPLOAD_MAX_MB` | `500` | Maximum single upload file size in MB (minimum `1`). |
| `ONZOKU_UPLOAD_MAX_UNPACKED_MB` | `4096` | Maximum total unpacked archive size in MB (minimum `1`; ZIP-slip and bomb protected). |
| `ONZOKU_PODCAST_MAX_MB` | `500` | Maximum podcast episode download size in MB (minimum `1`). |
| `ONZOKU_PODCAST_REFRESH_INTERVAL` | `1h` | Go duration for automatic background podcast feed refresh (`0` disables periodic refresh; manual `refreshPodcasts.view` still works). |
| `ONZOKU_AUTH_CACHE_SIZE` | `1000` | Auth lookup LRU cache entry cap. |
| `ONZOKU_METADATA_CACHE_SIZE` | `5000` | Metadata lookup LRU cache entry cap. |
| `ONZOKU_COVER_CACHE_SIZE` | `512` | Cover art disk cache cap in MB (minimum `1`). |
| `ONZOKU_TRANS_CACHE_SIZE` | `1024` | Transcode (including HLS) disk cache cap in MB (minimum `1`). |

### Federation, Webhooks & Logging

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_FEDERATION` | `false` | Enable cross-server Federated Listen-Along sessions. |
| `ONZOKU_FEDERATION_ALLOW_PRIVATE` | `false` | Allow federation peer URLs resolving to private/LAN IP ranges (disables private-IP SSRF rejection for trusted LANs). |
| `ONZOKU_FEDERATION_CACHE_MB` | `500` | Federated media and cover art disk cache cap in MB (minimum `1`). |
| `ONZOKU_WEBHOOKS_ALLOW_PRIVATE` | `false` | Allow outbound webhook targets resolving to private/RFC 1918 or loopback IP ranges on trusted LANs (disables private-IP SSRF protection for webhooks). |
| `ONZOKU_LOG_LEVEL` | `info` | Log level: `debug`, `info`, `warn`, or `error`. |
| `ONZOKU_LOG_FORMAT` | `text` | Log output format: `text` or structured `json`. |
| `ONZOKU_LOG_MAX_SIZE_MB` | `25` | Size-based log rotation threshold in MB for `<data>/logs/onzoku.log` (`0` disables rotation). |
| `ONZOKU_LOG_MAX_BACKUPS` | `5` | Maximum number of rotated log backup files to retain. |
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

- **PostgreSQL (`ONZOKU_DB=postgres`, default):** Recommended for large libraries, concurrent multi-user streaming, and production Docker stacks. Uses indexed trigram and full-text search (`pg_trgm`, `simple`, `unaccent`, `tsvector` + `ts_rank` with `ILIKE` fallback) and the schema in `internal/db/postgres/ddl.sql`.
- **SQLite (`ONZOKU_DB=sqlite`):** Zero-dependency single-file database at `<data>/onzoku.db`, configured with **WAL mode**, separate **read and write connection pools** (`ReadDB()` / `DB()`), **FTS5 `trigram`** indexed search, **256 MiB mmap**, automatic **pre-migration `VACUUM INTO` safety snapshots**, and **self-healing WAL/integrity maintenance**. Requires building with `-tags sqlite_fts5` and `CGO_ENABLED=1`.

---

## Observability, Middleware & Performance Fast-Paths

- **Request correlation & panic recovery:** Every HTTP request propagates/generates correlation IDs (`X-Request-Id` and W3C `traceparent`) into structured logs and response headers, and runs behind panic-recovery middleware so unexpected handler panics return a clean `500` instead of crashing the process.
- **Cover art fast-path & list query optimization:** Cover art requests hit a zero-DB disk cache fast-path with `ETag` / `If-None-Match` (`304 Not Modified`) support and bounded decode/resize concurrency. Heavy lyrics BLOB columns are omitted from track list queries.
- **Smart webclient caching:** Embedded and `ONZOKU_WEB_DIR` static assets are served with smart cache-control policies (immutable hashed assets, revalidated HTML/service workers) and automatic pre-compressed Brotli (`.br`) / Gzip (`.gz`) sidecar negotiation.
- **Verified backup bundles:** In addition to raw SQLite `VACUUM INTO` snapshots (`/rest/onzokuAdminBackup`), `POST /rest/onzoku/admin/backup/bundle` exports a master-key-aware `.tar.gz` archive containing the database snapshot, runtime settings, and `manifest.json` SHA-256 checksums for offline verification and restore via `onzoku restore`.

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

### Server-Side ReplayGain Transcoding

Onzoku can apply loudness normalization directly during FFmpeg transcoding (`stream.view`, `getTranscodeStream.view`, and `hls.m3u8`):

- **Server default:** Set `ONZOKU_TRANSCODE_REPLAYGAIN=track` or `album` (default `off`), plus an optional dB offset via `ONZOKU_TRANSCODE_REPLAYGAIN_PREAMP` (default `0`).
- **Per-request override:** Clients can pass `?replayGain=track|album|off|none` on stream, transcode, or HLS requests.
- **Fallback & peak clipping protection:** If the preferred tag (`track` or `album`) is missing on a file, Onzoku falls back to the alternate gain tag; whenever peak metadata is available (`> 0`), applied gain is clamped against `-20 * log10(peak)` to prevent digital clipping. Negligible gains (`|gain| < 0.01 dB`) skip the filter.
- **Cache isolation:** Resolved ReplayGain filters are embedded into the transcode cache key (`|rg=<filter>`), so ReplayGain and un-normalized streams never collide, and FLAC streams bypass `-c:a copy` (re-encoding to FLAC) whenever a volume filter is active.

### HLS Adaptive Streaming

Onzoku serves **VOD HTTP Live Streaming (HLS)** playlists and MPEG-TS segments for adaptive bitrate playback (`PermStream`):

- `GET/HEAD /rest/hls.m3u8?id=<trackId>[&bitRate=<kbps>...][&replayGain=track|album|off]`
  - **Single `bitRate` (or omitted, default `192` kbps):** Generates a cached `#EXT-X-VERSION:3` VOD media playlist using FFmpeg AAC stereo (`-c:a aac -ac 2`, `6s` `.ts` segments, clamped `32`–`512` kbps and capped by the user's `MaxBitRate`). Concurrent requests for the same variant are deduplicated via singleflight.
  - **Multiple `bitRate` params** (e.g. `bitRate=128&bitRate=256`, also supports `<kbps>@<res>` syntax): Returns an HLS **master playlist** (`#EXT-X-STREAM-INF:BANDWIDTH=...,CODECS="mp4a.40.2"`) pointing to per-bitrate `/rest/hls.m3u8` variant playlists, preserving `replayGain` and client auth credentials.
- `GET/HEAD /rest/hlsSegment.view?id=<trackId>&key=<key>&seg=seg_00000.ts` — Serves individual cached `video/mp2t` segments (`Cache-Control: private, max-age=3600`) with strict segment filename validation and directory containment.
- HLS segments are cached under `<transcode>/hls/<key>/`, share the `ONZOKU_TRANS_CACHE_SIZE` LRU eviction budget, and are automatically invalidated when a track is re-scanned.

### Transcode Cache & Concurrency

- Concurrent transcodes are bounded by `ONZOKU_TRANSCODE_WORKERS` (default `NumCPU`).
- Completed transcodes and HLS variants are atomically written to `ONZOKU_TRANS_CACHE_DIR` and LRU-evicted once total disk usage exceeds `ONZOKU_TRANS_CACHE_SIZE` (default `1024` MB).
- Admins can inspect cache usage via `/rest/onzoku/transcodeStats` and clear cached files via `/rest/onzoku/transcodeClear`.
