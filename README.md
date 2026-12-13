<div align="center">
  <img src="icon/onzoku-icon-badge.png" width="112" height="112" alt="Onzoku">

  <h1>Onzoku</h1>

  <p><strong>A fast OpenSubsonic music server written in Go, built for Postgres &amp; SQLite.</strong></p>

  <p>
    <a href="#features">Features</a> &bull;
    <a href="#installation">Installation</a> &bull;
    <a href="#configuration">Configuration</a> &bull;
    <a href="#api--admin-panel">API &amp; Admin</a> &bull;
    <a href="https://github.com/rapidfuge/kikite">Kikite Client</a>
  </p>
</div>

<hr>

## Overview

Onzoku is a standalone OpenSubsonic v1.16.1 music server engineered for large self-hosted libraries. It compiles to a single static binary (`~10 MB` scratch Docker image), supports PostgreSQL as its primary database alongside zero-dependency SQLite FTS5, and pairs directly with [**Kikite**](https://github.com/rapidfuge/kikite) (mobile, desktop, and embeddable Web SPA).

> Status: pre-1.0 — M1–M7 shipped, M8 hardening in progress.

---

## Features

- **OpenSubsonic v1.16.1 API** — full core Subsonic coverage plus OpenSubsonic extensions (`getLyricProviders` / `setLyricProviders`, enhanced **word-level sync** lyrics, transcode decisions, play queues, chat, bookmarks, shares, `getOpenSubsonicExtensions`).
- **Multi-source lyrics engine** — LRCLIB, **lrc.red** (including TTML multi-artist/duet roles and per-word timing), and QQ Music (QRC word sync) with per-user configurable priority order and disk caching.
- **Postgres or SQLite** — single repository layer with per-engine DDL and SQL dialect parity (`postgres` primary via `docker-compose.yml`; `sqlite` with FTS5 as zero-dependency fallback).
- **Parallel incremental scanner** — concurrent directory walk, database diffing, tuned batch commits, optional `inotify` watcher, auto-rescan intervals, and crash-safe scan resume.
- **Full-text search & artwork** — FTS5 / Postgres FTS across tracks, artists, albums, genres, and years, plus embedded art, local folder covers, and Cover Art Archive fallback.
- **Transcoding & caches** — external FFmpeg pipeline with per-user profiles and bounded transcode / cover / metadata / auth caches.
- **Podcasts, radio & uploads** — RSS podcast refresh/downloads, internet radio stations, and authenticated `upload.view` ingestion with deduplication and size caps.
- **Scrobbling & multi-user state** — Last.fm (API + web-auth session scrobbling) and ListenBrainz submissions, play counts, starred items, ratings, avatars, and playback sessions.
- **Built-in Web Admin & embedded SPA** — native `/admin/` management UI plus optional embedded or external [**Kikite Web**](https://github.com/rapidfuge/kikite) frontend served at `/`.

---

## Installation

### Docker (Recommended)

Build the minimal `FROM scratch` container (~10 MB) or run directly with PostgreSQL via `docker-compose.yml`:

```sh
make docker        # -> onzoku:local (FROM scratch)
make docker-full   # -> bundles Kikite Web SPA into the image
make docker-debug  # -> alpine + shell for inspection
```

With PostgreSQL (`docker-compose.yml`):

```sh
docker compose up -d
```

Standalone with SQLite:

```sh
docker run -d --name onzoku \
  -p 4100:4100 \
  -v /path/to/music:/music:ro \
  -v /path/to/data:/data \
  -e ONZOKU_LIBRARIES=/music \
  -e ONZOKU_DATA=/data \
  -e ONZOKU_DB=sqlite \
  -e ONZOKU_MASTER_KEY=your-16-24-or-32-byte-key \
  onzoku:local
```

### Standalone Binary

```sh
make build       # -> dist/onzoku (API + /admin/)
make build-full  # -> dist/onzoku (also embeds Kikite Web SPA at /)
./dist/onzoku
```

To serve an external Web build during development:

```sh
ONZOKU_WEB_DIR=../kikite/build/web ./dist/onzoku
```

---

## Configuration

Settings resolve in order: **CLI flags > `ONZOKU_*` env vars > JSON config file > defaults**.

<details>
<summary><strong>Environment variables</strong></summary>

| Variable | Description | Default |
| --- | --- | --- |
| `ONZOKU_HOST` | Listen host | `0.0.0.0` |
| `ONZOKU_PORT` | Listen port | `4100` |
| `ONZOKU_DATA` | Data dir (database, caches, logs) | `./data` |
| `ONZOKU_LIBRARIES` | Initial library paths, comma-separated | — |
| `ONZOKU_DB` | Database engine (`postgres` \| `sqlite`) | `postgres` |
| `ONZOKU_DB_DSN` | Postgres DSN | `postgres://onzoku:onzoku@localhost:5432/onzoku` |
| `ONZOKU_SCAN_WORKERS` | Scanner parallelism | CPU count |
| `ONZOKU_SCAN_BATCH` | Files per commit transaction | Postgres 50 / SQLite 1 000 |
| `ONZOKU_SCAN_INTERVAL` | Auto-rescan interval in seconds | `0` (off) |
| `ONZOKU_INOTIFY` | Filesystem watcher | `off` |
| `ONZOKU_LOG_LEVEL` | Log level (`debug` / `info` / `warn` / `error`) | `info` |
| `ONZOKU_LOG_RING` | In-memory log ring buffer, lines | `5000` |
| `ONZOKU_FFMPEG_PATH` | FFmpeg binary | `ffmpeg` (`PATH`) |
| `ONZOKU_TRANSCODE_WORKERS` | Concurrent encodes | CPU count |
| `ONZOKU_TRANS_CACHE_DIR` | Transcode cache dir | `$ONZOKU_DATA/transcode` |
| `ONZOKU_TRANS_CACHE_SIZE` | Transcode cache size, MB | `1024` |
| `ONZOKU_COVER_CACHE_SIZE` | Cover art cache size, MB | `512` |
| `ONZOKU_AUTH_CACHE_SIZE` | Auth token cache, entries | `1000` |
| `ONZOKU_METADATA_CACHE_SIZE` | Metadata cache, entries | `5000` |
| `ONZOKU_MASTER_KEY` | AES-GCM key (16 / 24 / 32 bytes) — **keep stable** | ephemeral per boot |
| `ONZOKU_PUBLIC_URL` | Base URL used in share links | derived from host:port |
| `ONZOKU_WEB_DIR` | External Kikite Web SPA dir served at `/` | embedded (`embed_web`) |
| `ONZOKU_UPLOAD_MAX_MB` | Music upload cap | `500` |
| `ONZOKU_UPLOAD_FOLDER` | Upload destination folder | `Uploads` |
| `ONZOKU_PODCAST_MAX_MB` | Podcast episode download cap | `500` |
| `ONZOKU_LASTFM_KEY` | Last.fm API key | off |
| `ONZOKU_LASTFM_SECRET` | Last.fm API secret | off |
| `ONZOKU_LASTFM_BASE` | Last.fm endpoint override | default |
| `ONZOKU_LISTENBRAINZ_BASE` | ListenBrainz endpoint override | default |
| `ONZOKU_LRCLIB_BASE` | LRCLIB endpoint override | `https://lrclib.net/api/get` |
| `ONZOKU_LRARED_BASE` | lrc.red endpoint override | `https://lrc.red` |
| `ONZOKU_QQ_BASE` | QQ Music endpoint override | default |
| `ONZOKU_CAA_BASE` | Cover Art Archive endpoint override | CAA release endpoint |
| `ONZOKU_CONFIG` | Config file path (env/flag only) | `config.json` if present |

</details>

<details>
<summary><strong>Master key notes</strong></summary>

`ONZOKU_MASTER_KEY` (or `masterKey` in JSON config) encrypts stored user passwords with AES-GCM. Use a fixed **16, 24, or 32 byte** key across restarts — changing it prevents existing passwords from decrypting until restored or reset. When omitted, Onzoku generates a random ephemeral key per boot.

</details>

<details>
<summary><strong>Command line flags</strong></summary>

```text
-config     path to JSON config file (default: $ONZOKU_CONFIG, else config.json)
-host       listen host (default: $ONZOKU_HOST, else 0.0.0.0)
-port       listen port (default: $ONZOKU_PORT, else 4100)
-data       data dir (default: $ONZOKU_DATA, else ./data)
-log-level  debug/info/warn/error (default: $ONZOKU_LOG_LEVEL, else info)
```

</details>

<details>
<summary><strong>Config file (JSON schema)</strong></summary>

Every field is optional; see [`config.example.json`](config.example.json).

```json
{
  "server": { "host": "0.0.0.0", "port": 4100, "ffmpegPath": "ffmpeg" },
  "paths": { "data": "./data", "transcode": "./data/transcode" },
  "libraries": ["/media/music"],
  "logging": { "level": "info", "ring": 5000 },
  "db": { "engine": "postgres", "dsn": "postgres://onzoku:onzoku@localhost:5432/onzoku" },
  "scan": { "workers": 0, "interval": 0, "inotify": false, "batch": 0 },
  "transcode": { "workers": 0 },
  "cache": { "authSize": 1000, "metadataSize": 5000, "coverMB": 512, "transcodeMB": 1024 },
  "masterKey": "0123456789abcdef",
  "publicUrl": "",
  "upload": { "maxMB": 500, "folder": "Uploads" },
  "podcast": { "maxMB": 500 },
  "lastfm": { "key": "", "secret": "", "base": "" },
  "listenbrainz": { "base": "" },
  "lyrics": { "lrclibBase": "", "lraredBase": "", "qqBase": "" },
  "coverArt": { "base": "" }
}
```

</details>

---

## API & Admin Panel

- **Subsonic / OpenSubsonic endpoint:** `http://<host>:4100/rest/...` (point [**Kikite**](https://github.com/rapidfuge/kikite) or any OpenSubsonic client here).
- **Web Admin Panel:** `http://<host>:4100/admin/` — manage users & API keys, library scans, per-user lyrics source order, Last.fm / ListenBrainz scrobbling, server logs, and statistics.
- **Lyrics inspection tool:** [`tools/lyrics-test.html`](tools/lyrics-test.html) renders exact raw server lyric payloads (word cues, TTML agents, provider trace).

---

## Development & Testing

Specs and milestone slices live in [`docs/tech-spec.md`](docs/tech-spec.md) and [`docs/milestones/`](docs/milestones/).

```sh
make test     # unit + integration tests (sqlite_fts5)
make vet      # go vet
make smoke    # container boot / ping / SIGTERM smoke test
```

---

## License

Onzoku is licensed under the [**GNU General Public License v3 (GPLv3)**](LICENSE).
