<div align="center">
  <img src="icon/onzoku-icon.png" alt="Onzoku" width="84" height="84" />
  <h1>Onzoku</h1>
  <p><strong>A fast, self-hosted OpenSubsonic music server written in Go — with a bundled web player, real-time watcher, smart playlists, and visual MusicBrainz tagging.</strong></p>

  <p>
    <a href="https://github.com/RapidFuge/onzoku/releases"><img src="https://img.shields.io/github/v/release/RapidFuge/onzoku?include_prereleases&style=flat-square&color=2dd4bf" alt="Release" /></a>
    <a href="https://github.com/RapidFuge/onzoku/actions"><img src="https://img.shields.io/github/actions/workflow/status/RapidFuge/onzoku/release.yml?style=flat-square&label=CI" alt="CI" /></a>
    <img src="https://img.shields.io/badge/docker-amd64%20%7C%20arm64-2496ed?style=flat-square&logo=docker&logoColor=white" alt="Docker Multi-Arch" />
    <img src="https://img.shields.io/badge/OpenSubsonic-1.16.1-2dd4bf?style=flat-square" alt="OpenSubsonic" />
    <a href="LICENSE"><img src="https://img.shields.io/github/license/RapidFuge/onzoku?style=flat-square" alt="License" /></a>
  </p>

  <p>
    <a href="#features">Features</a> •
    <a href="#quick-start">Quick Start</a> •
    <a href="#configuration">Configuration</a> •
    <a href="#development">Development</a> •
    <a href="https://github.com/RapidFuge/kikite">Kikite Client</a>
  </p>
</div>

<p align="center">
  <img src="docs/images/onzoku-overview.jpg" alt="Onzoku Server Managed via Bundled Kikite Web Player" width="100%" />
</p>

---

## Features

- **Full OpenSubsonic API (`1.16.1`)** — Compatible with [Kikite](https://github.com/RapidFuge/kikite), Symfonium, Feishin, Tempo, Amperfy, and standard Subsonic clients, plus Onzoku extensions (`getQuickPicks`, `smartPlaylist`, `stats`, `tagger`, `upload.view`, lyrics preferences).
- **Bundled Kikite Web Player & Built-In Server Admin** — Official GHCR Docker images ship with the [Kikite](https://github.com/RapidFuge/kikite) web SPA embedded at `/`, giving you both a full music player and a native **Server Admin** panel (Overview, Libraries/Scan, Users, API Keys, Integrations, Lyrics, Beets Tagger, Transcode, Logs) out of the box.
- **Built for Large Libraries** — PostgreSQL and SQLite (WAL + FTS5 + 256 MiB mmap) backends with scoped FTS triggers, hot query indexes, chunked batch lookups, `singleflight` cover caching, and batched multi-worker scanning.
- **Real-Time Watcher & EBU R128 ReplayGain** — Cross-platform `fsnotify` watcher (`ONZOKU_WATCH=true` with debounced incremental scans) and throttled automatic **EBU R128 ReplayGain** computation (`ONZOKU_COMPUTE_REPLAYGAIN=true`).
- **Unified Uploads & Visual Beets MusicBrainz Tagger** — Streamed single-file, multi-file, folder, and archive uploads land directly in your Uploads folder (preserving relative paths + `cover.jpg`/`.lrc` sidecars). When the optional Python `beets` + Chromaprint (`fpcalc`) tagger is enabled, entire album batches are identified together and sorted cleanly into your music library.
- **Smart / Dynamic Playlists** — Rule-based playlists (genre, rating, play count, year, artist, starred, added date, duration, etc.) exposed seamlessly through standard `getPlaylists` / `getPlaylist` endpoints.
- **Listening Stats API** — Per-user listening hours, total plays, top artists/albums/tracks, and daily activity breakdowns (`7d`, `30d`, `90d`, `365d`, `all`).
- **On-Demand Transcoding & Jukebox** — FFmpeg-powered transcoding with atomic-budgeted disk cache, range-seek support, Chromecast-ready CORS & audio MIME headers, and `mpv`-backed server jukebox mode pre-installed in the Alpine Docker image.
- **Multi-Source Synced Lyrics** — Embedded tags, standard `<track>.lrc` sidecars, LRCLib, **lrc.red** (with per-user `byModel` AI-lyrics opt-in/out), and NetEase Cloud Music, normalized to OpenSubsonic `getLyricsBySongId` including word-level timing.
- **Rich Ecosystem Integrations** — MusicBrainz artist/album enrichment, ListenBrainz scrobbling & play-history sync mirror, AudioMuse-AI sonic similarity (`getSimilarSongs`), Podcasts, Internet Radio, and Public Shares.

### Unified Uploads & Visual Beets Tagger

<p align="center">
  <img src="docs/images/tagger-uploads.jpg" alt="Unified Folder Uploads & Visual Beets MusicBrainz Tagger" width="100%" />
</p>

---

## Quick Start

### Option 1: Docker Compose — PostgreSQL (Recommended)

Multi-arch images (`linux/amd64` and `linux/arm64`) are published to GHCR with `ffmpeg`, `mpv`, `python3`, `chromaprint`, and the Kikite Web SPA pre-bundled:

```bash
curl -O https://raw.githubusercontent.com/RapidFuge/onzoku/main/docker-compose.postgres.example.yml
cp docker-compose.postgres.example.yml docker-compose.yml
# Edit POSTGRES_PASSWORD, ONZOKU_DB_DSN, and your /music volume path
docker compose up -d
```

Once running:
- **Bundled Kikite Web Player & Server Admin:** `http://localhost:4100/` (sign in as `admin` / `password` on first run and change your password in Server Admin → Users)
- **OpenSubsonic API:** `http://localhost:4100/rest/`

> **Note:** Both Docker Compose examples mount `/music` read-write so uploads and Beets library sorting work out of the box. You can append `:ro` if you only use read-only scanning.

### Option 2: Docker Compose — SQLite (Single Container)

```bash
curl -O https://raw.githubusercontent.com/RapidFuge/onzoku/main/docker-compose.sqlite.example.yml
cp docker-compose.sqlite.example.yml docker-compose.yml
# Edit your /music volume path
docker compose up -d
```

### Option 3: Build from Source

Requires **Go 1.24+** (with CGO enabled for SQLite FTS5) and **FFmpeg** on `PATH` for transcoding and ReplayGain computation.

```bash
git clone https://github.com/RapidFuge/onzoku.git
cd onzoku
make build
./onzoku --data ./data
```

To embed a pre-built [Kikite](https://github.com/RapidFuge/kikite) web bundle into the Go binary:

```bash
cp -r /path/to/kikite/build/web/* internal/webclient/dist/
CGO_ENABLED=1 go build -tags "sqlite_fts5 webclient_embed" -o onzoku ./cmd/main
```

---

## Configuration

Configuration is resolved in order: **CLI flags → environment variables (`ONZOKU_*`) → JSON config file → defaults**.
See [`config.example.json`](config.example.json) for a full JSON template.

| CLI Flag | Description |
|---|---|
| `--config <path>` | Path to JSON config file (default: `config.json` if present) |
| `--host <addr>` | Bind address (default: `0.0.0.0`) |
| `--port <n>` | HTTP port (default: `4100`) |
| `--data <dir>` | Persistent data directory (default: `./data`) |
| `--log-level <lvl>` | `debug`, `info`, `warn`, `error` (default: `info`) |

<details>
<summary><strong>All Environment Variables (<code>ONZOKU_*</code>)</strong></summary>

#### Core & Storage
| Variable | Default | Description |
|---|---|---|
| `ONZOKU_CONFIG` | `config.json` | JSON config file path |
| `ONZOKU_HOST` | `0.0.0.0` | HTTP bind address |
| `ONZOKU_PORT` | `4100` | HTTP listen port |
| `ONZOKU_DATA` | `./data` | Data directory (SQLite DB, caches, tagger venv, logs) |
| `ONZOKU_LIBRARIES` | — | Comma-separated music library root paths |
| `ONZOKU_DB` | `postgres` | Database engine (`postgres` or `sqlite`) |
| `ONZOKU_DB_DSN` | `postgres://...` | PostgreSQL connection string |
| `ONZOKU_PUBLIC_URL` | — | External base URL for share links & redirects |
| `ONZOKU_MASTER_KEY` | — | Encryption key for stored integration tokens (auto-persisted if unset) |
| `ONZOKU_WEB_DIR` | — | Serve a custom web frontend directory instead of the embedded SPA |

#### Scanning, Watcher & Audio
| Variable | Default | Description |
|---|---|---|
| `ONZOKU_SCAN_WORKERS` | NumCPU | Concurrent scanner worker count |
| `ONZOKU_SCAN_INTERVAL` | `0` | Periodic scan interval in minutes (`0` = disabled) |
| `ONZOKU_WATCH` | `false` | Enable cross-platform `fsnotify` real-time library watcher |
| `ONZOKU_WATCH_DEBOUNCE` | `5s` | Debounce window before triggering an incremental scan |
| `ONZOKU_COMPUTE_REPLAYGAIN` | `true` | Compute EBU R128 ReplayGain tags via FFmpeg when missing |
| `ONZOKU_FFMPEG_PATH` | `ffmpeg` | Path to FFmpeg binary |
| `ONZOKU_TRANSCODE_DIR` | `<data>/transcode` | Transcode cache directory |
| `ONZOKU_TRANSCODE_WORKERS` | NumCPU | Concurrent FFmpeg transcode workers |

#### Uploads, Caches & Logging
| Variable | Default | Description |
|---|---|---|
| `ONZOKU_UPLOAD_FOLDER` | `Uploads` | Upload destination (relative to library root or absolute path) |
| `ONZOKU_UPLOAD_MAX_MB` | `500` | Max single upload size (MB) |
| `ONZOKU_UPLOAD_MAX_UNPACKED_MB` | `4096` | Max unpacked archive size (MB, ZIP-slip & bomb protected) |
| `ONZOKU_PODCAST_MAX_MB` | `500` | Max podcast episode download size (MB) |
| `ONZOKU_CACHE_COVER_MB` | `512` | Cover art disk cache cap (MB) |
| `ONZOKU_CACHE_TRANSCODE_MB` | `1024` | Transcode disk cache cap (MB) |
| `ONZOKU_LOG_LEVEL` | `info` | Log verbosity (`debug`, `info`, `warn`, `error`) |
| `ONZOKU_LOG_RING` | `5000` | In-memory log ring buffer lines for `/admin/#/logs` |

#### Integrations & Lyrics
| Variable | Default | Description |
|---|---|---|
| `ONZOKU_MUSICBRAINZ_ARTIST_INFO_AFTER_SCAN` | `false` | Enrich artist bios/images after scan |
| `ONZOKU_MUSICBRAINZ_ALBUM_INFO_AFTER_SCAN` | `false` | Enrich album metadata after scan |
| `ONZOKU_LISTENBRAINZ_SYNC_MIRROR` | `false` | Mirror ListenBrainz play history |
| `ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN` | `false` | Sync ListenBrainz after library scans |
| `ONZOKU_AUDIOMUSE_URL` | — | AudioMuse-AI base URL for sonic similarity |
| `ONZOKU_AUDIOMUSE_TOKEN` | — | AudioMuse-AI API token |
| `ONZOKU_LRCLIB_BASE` | — | Custom LRCLib API base URL |
| `ONZOKU_LRARED_BASE` | — | Custom lrc.red API base URL |
| `ONZOKU_NETEASE_BASE` | — | Custom NetEase lyrics API base URL |

</details>

---

## Development

```bash
# Run unit tests (SQLite FTS5)
make test

# Run full race-detected test suite (set ONZOKU_TEST_PG_DSN to include Postgres parity tests)
make test-full

# Run golangci-lint with sqlite_fts5 build tags
make lint
```

### Architecture & Documentation
- Technical specification: [`docs/tech-spec.md`](docs/tech-spec.md)
- Changelog: [`CHANGELOG.md`](CHANGELOG.md)
- Conformance scripts: [`docs/conformance/`](docs/conformance/)

---

## Companion Client

Looking for a native client across **Android, iOS, macOS, Windows, Linux, Android Auto, Apple CarPlay, and Web**? Check out **[Kikite](https://github.com/RapidFuge/kikite)**.

## License

Licensed under the terms in [`LICENSE`](LICENSE).
