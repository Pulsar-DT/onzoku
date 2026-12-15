<div align="center">
  <img src="icon/onzoku-icon.svg" alt="Onzoku" width="84" height="84" />
  <h1>Onzoku</h1>
  <p><strong>A fast, self-hosted OpenSubsonic music server written in Go — built as the backend for <a href="https://github.com/Pulsar-DT/kikite">Kikite</a> (with Kikite Web bundled out of the box), featuring federated listen-along sessions, server-side Discord presence, a multi-worker sonic analyzer, real-time watching, smart playlists, synced lyrics persistence, and visual MusicBrainz tagging.</strong></p>

  <p>
    <a href="https://github.com/Pulsar-DT/kikite"><img src="https://img.shields.io/badge/Companion%20Client-Kikite-2dd4bf?style=flat-square&logo=flutter&logoColor=white" alt="Companion Client: Kikite" /></a>
    <a href="https://github.com/Pulsar-DT/onzoku/releases"><img src="https://img.shields.io/github/v/release/Pulsar-DT/onzoku?include_prereleases&style=flat-square&color=2dd4bf" alt="Release" /></a>
    <a href="https://github.com/Pulsar-DT/onzoku/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/Pulsar-DT/onzoku/ci.yml?style=flat-square&label=CI" alt="CI" /></a>
    <img src="https://img.shields.io/badge/Go-1.26-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.26" />
    <img src="https://img.shields.io/badge/docker-amd64%20%7C%20arm64-2496ed?style=flat-square&logo=docker&logoColor=white" alt="Docker Multi-Arch" />
    <img src="https://img.shields.io/badge/OpenSubsonic-1.16.1-2dd4bf?style=flat-square" alt="OpenSubsonic" />
    <a href="LICENSE"><img src="https://img.shields.io/github/license/Pulsar-DT/onzoku?style=flat-square" alt="License" /></a>
  </p>

  <p>
    <a href="https://github.com/Pulsar-DT/kikite"><strong>Kikite Client (Frontend)</strong></a> •
    <a href="#features">Features</a> •
    <a href="#quick-start">Quick Start</a> •
    <a href="#configuration">Configuration</a> •
    <a href="#documentation--wiki">Documentation</a> •
    <a href="#development">Development</a>
  </p>
</div>

> **Companion Frontend:** Onzoku is a headless OpenSubsonic server and ships with the **[Kikite](https://github.com/Pulsar-DT/kikite)** web player and native Server Admin UI bundled in its Docker images. See the **[Kikite repository](https://github.com/Pulsar-DT/kikite)** for UI screenshots, desktop/mobile installers, and client features.

---

## Features

- **Full OpenSubsonic API (`1.16.1`)** — Compatible with [Kikite](https://github.com/Pulsar-DT/kikite), Symfonium, Feishin, Tempo, Amperfy, and standard Subsonic clients, plus Onzoku extensions (`getQuickPicks`, `smartPlaylist`, `stats`, `sonicSimilarity`, `tagger`, existing-library tag editing, `transcodeProfile`, `upload.view`, synced lyrics editor, shared sessions, per-user preferences, and server Discord presence). `getTopSongs` supports full artist discographies up to **5,000 tracks** (ordering played tracks first and backfilling unplayed tracks in album order), and `artistImageUrl` always resolves to a full absolute `http(s)://` URL across all artist, search, and starred endpoints.
- **Shared, Federated & Guest Listen-Along Sessions** — Real-time SSE multi-device and opt-in cross-server federated listening sessions with host-configurable guest permissions, **Temporary Guest Listen-Along** (`/rest/onzoku/sessions/guest/*`), a privacy-preserving `GET /session/<CODE>` URI handoff page (`kikite://session/<CODE>?server=<url>`, `?web=1` Web App fallback, Kikite download link, zero DB/session probing, strict security headers), **federated peer-track routing (`/rest/onzoku/sessions/peer/*`)** with per-session allowlists, `X-Onzoku-Session-Token`, SSRF protection, zero-hop local short-circuiting, and transitive host proxying so guests can queue tracks from their own servers seamlessly, same-server cross-library track fallback, monotonic `SeekRevision` explicit seek tracking, adaptive RTT-measured scheduled playback (`startAtMs`), local track prefetching, federated cover art caching, federated synced lyrics, and live `PublicURL` propagation.
- **Server-Side Per-User Discord Gateway Presence & QR Login** — Connect a Discord account once in Kikite Settings via token or **Discord QR remote-auth login** (encrypted with AES-GCM in `user_props`) so Onzoku updates your Discord "Listening to Kikite" status asynchronously across every device and client, including **multi-artist track formatting**, **"Join Listen-Along"** Gateway buttons (`buttons` + `metadata.button_urls`) for both solo hosts and active shareable sessions, federated `publicCover.view` Listen-Along thumbnails (with disc-art and reverse-proxy observed public base URL fallbacks), and active listen-along party counts.
- **Per-User & Per-Library Scoping vs. Server Admin** — Standard authenticated users manage their own **personal API keys**, synced preferences (`GET/PUT /rest/onzoku/user/preferences`), self-service account settings (rename via `newUsername`, password & email updates), **ListenBrainz** linking/sync, **lyrics provider rankings**, **MusicBrainz enrichment** (scoped per accessible library with live progress), **sonic analysis** on their libraries, and **tagging / existing-library tag editing** on their libraries. Server-wide settings, runtime `PublicURL`, transcode profiles, user invites/resets, and backend Python venv installation remain admin-scoped.
- **In-App Configuration & Auto-Persisted Master Key** — Configure scanning, watcher, ReplayGain, uploads, caching, lyrics, federation, live `PublicURL`, and integrations directly from Kikite's **Server Admin → Settings** tab. If `ONZOKU_MASTER_KEY` is unset, Onzoku automatically generates and persists one in `<data>` so encrypted credentials survive restarts.
- **Multi-Worker Sonic Analyzer** — Optional Python venv (`numpy` + `scipy` + `ffmpeg`) installed by an admin with configurable worker concurrency, while any authenticated user can run analysis and view stats for their accessible libraries. Extracts L2-normalized 64-dim acoustic embeddings and 8 mood scores directly into SQLite/PostgreSQL keyed by `media_file_id` (surviving file moves), powering `getSonicSimilarTracks`, `findSonicPath`, `getSimilarSongs`, and sonic Quick Picks.
- **Multi-Source Synced Lyrics & Sidecar Persistence** — Fetches from embedded tags, `<track>.lrc` / `.ttml` sidecars, LRCLib, **lrc.red** (with per-user `byModel` AI-lyrics opt-in/out), and NetEase Cloud Music with per-user provider priority rankings. Automatically saves fetched lyrics next to tracks while **preserving external provider provenance** in cached `.lrc` sidecars, and provides a full server API for editing plain, line-synced, and word-synced lyrics plus static timing offsets.
- **Built for Large Libraries & Multilingual Fuzzy Search** — PostgreSQL and SQLite (WAL + FTS5 + 256 MiB mmap) backends with scoped FTS triggers, **multilingual fuzzy search**, hot query indexes, chunked batch lookups, `singleflight` cover caching, and batched multi-worker scanning.
- **Real-Time Watcher & EBU R128 ReplayGain** — Cross-platform `fsnotify` watcher with debounced incremental scans and throttled automatic **EBU R128 ReplayGain** computation.
- **Unified Uploads, Existing-Library Tag Editor & Visual Beets Tagger** — Streamed single-file, multi-file, folder, and archive uploads land directly in your Uploads folder (preserving relative paths + `cover.jpg`/`.lrc` sidecars). Users can directly **edit tags on existing library songs, albums, and artists** (`/rest/onzoku/tags/{song,album,artist}`) or safely re-tag existing library items (`/rest/onzoku/tagger/enqueue-library`) through the visual **Beets + Chromaprint (`fpcalc`) + `musicbrainz` plugin** tagger (pre-built in Docker), with `"; "` multi-artist tag separation.
- **Server-Managed Transcode Profiles & Jukebox** — FFmpeg-powered on-demand transcoding with custom admin-defined profiles (exposed to clients like Kikite in their Streaming Quality picker), **smooth linear AAC/MP4 fragmented streaming (`-frag_duration 1000000`)**, atomic-budgeted disk cache, range-seek support, Chromecast-ready CORS/MIME headers, and `mpv`-backed server jukebox mode pre-installed in the Docker image.
- **Smart / Dynamic Playlists, Listening Stats & Shares** — Rule-based playlists exposed through standard `getPlaylists` / `getPlaylist`, per-user listening stats (`7d`, `30d`, `90d`, `365d`, `all`), per-library MusicBrainz enrichment with live progress, per-user ListenBrainz scrobbling & history sync, Podcasts, Internet Radio, and Public Shares (with one-click share-to-server import).

---

## Quick Start

### Option 1: Docker Compose — PostgreSQL (Recommended)

Native multi-arch images (`linux/amd64` and `linux/arm64`) are published to GHCR with `ffmpeg`, `mpv`, `python3`, `chromaprint`, a pre-built **Beets venv with the `musicbrainz` plugin**, and the [Kikite](https://github.com/Pulsar-DT/kikite) Web SPA pre-bundled:

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.postgres.example.yml
cp docker-compose.postgres.example.yml docker-compose.yml
# Edit POSTGRES_PASSWORD, ONZOKU_DB_DSN, and your /music volume path
docker compose up -d
```

Once running:
- **Bundled Kikite Web Player & Server Admin:** `http://localhost:4100/` (sign in as `admin` / `password` on first run, then rename or change your password in **Settings → Server admin → Users**)
- **OpenSubsonic API:** `http://localhost:4100/rest/`

> **Notes:**
> - Both Compose examples mount `/music` read-write so uploads, `.lrc` sidecar saves, and Beets library sorting work out of the box (append `:ro` if you only want read-only scanning).
> - The container runs as non-root `onzoku` (`1000:1000`). If you bind-mount a local host directory for `/data` (e.g., `./onzoku_data:/data`), create and `chown` it first: `mkdir -p ./onzoku_data && sudo chown -R 1000:1000 ./onzoku_data` (or set `user: "${UID}:${GID}"` in Compose).

### Option 2: Docker Compose — SQLite (Single Container)

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.sqlite.example.yml
cp docker-compose.sqlite.example.yml docker-compose.yml
# Edit your /music volume path
docker compose up -d
```

### Option 3: Build from Source

Requires **Go 1.26+** (with CGO enabled for SQLite FTS5) and **FFmpeg** on `PATH` for transcoding, ReplayGain, and the optional Sonic Analyzer.

```bash
git clone https://github.com/Pulsar-DT/onzoku.git
cd onzoku
make build
./dist/onzoku --data ./data
```

To embed a pre-built [Kikite](https://github.com/Pulsar-DT/kikite) web bundle into the Go binary:

```bash
cp -r /path/to/kikite/build/web/* internal/webclient/dist/
CGO_ENABLED=1 go build -tags "sqlite_fts5 embed_web" -o onzoku ./cmd/main
```

---

## Configuration

Most runtime settings can be configured directly inside Kikite's **Server Admin → Settings** tab. Bootstrap and override options are resolved in order: **CLI flags → environment variables (`ONZOKU_*`) → JSON config file → runtime settings / defaults**.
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
| `ONZOKU_DATA` | `./data` | Data directory (SQLite DB, caches, master key, tagger & sonic venvs, logs) |
| `ONZOKU_LIBRARIES` | — | Comma-separated music library root paths |
| `ONZOKU_DB` | `postgres` | Database engine (`postgres` or `sqlite`) |
| `ONZOKU_DB_DSN` | `postgres://...` | PostgreSQL connection string |
| `ONZOKU_PUBLIC_URL` | — | External base URL for share links, federation & redirects |
| `ONZOKU_MASTER_KEY` | — | Encryption key for stored tokens (auto-generated and persisted in `<data>` if unset) |
| `ONZOKU_WEB_DIR` | — | Serve a custom web frontend directory instead of the embedded SPA |

#### Scanning, Watcher & Audio
| Variable | Default | Description |
|---|---|---|
| `ONZOKU_SCAN_WORKERS` | NumCPU | Concurrent scanner worker count |
| `ONZOKU_SCAN_BATCH` | `0` | Scanner DB batch size (`0` = automatic) |
| `ONZOKU_SCAN_INTERVAL` | `0` | Periodic scan interval in seconds (`0` = disabled) |
| `ONZOKU_INOTIFY` | `false` | Enable Linux `inotify` watcher (legacy flag) |
| `ONZOKU_WATCH` | `false` | Enable cross-platform `fsnotify` real-time library watcher |
| `ONZOKU_WATCH_DEBOUNCE` | `5s` | Debounce window before triggering an incremental scan |
| `ONZOKU_COMPUTE_REPLAYGAIN` | `true` | Compute EBU R128 ReplayGain tags via FFmpeg when missing |
| `ONZOKU_FFMPEG_PATH` | `ffmpeg` | Path to FFmpeg binary |
| `ONZOKU_TRANS_CACHE_DIR` | `<data>/transcode` | Transcode cache directory |
| `ONZOKU_TRANSCODE_WORKERS` | NumCPU | Concurrent FFmpeg transcode workers |

#### Uploads, Caches, Federation & Logging
| Variable | Default | Description |
|---|---|---|
| `ONZOKU_UPLOAD_FOLDER` | `Uploads` | Upload destination (relative to library root or absolute path) |
| `ONZOKU_UPLOAD_MAX_MB` | `500` | Max single upload size (MB) |
| `ONZOKU_UPLOAD_MAX_UNPACKED_MB` | `4096` | Max unpacked archive size (MB, ZIP-slip & bomb protected) |
| `ONZOKU_PODCAST_MAX_MB` | `500` | Max podcast episode download size (MB) |
| `ONZOKU_AUTH_CACHE_SIZE` | `1000` | Auth lookup LRU cache entries |
| `ONZOKU_METADATA_CACHE_SIZE` | `5000` | Metadata lookup LRU cache entries |
| `ONZOKU_COVER_CACHE_SIZE` | `512` | Cover art disk cache cap (MB) |
| `ONZOKU_TRANS_CACHE_SIZE` | `1024` | Transcode disk cache cap (MB) |
| `ONZOKU_FEDERATION` | `false` | Enable cross-server federated listen-along sessions |
| `ONZOKU_FEDERATION_ALLOW_PRIVATE` | `false` | Allow federation peers on private/LAN IP ranges |
| `ONZOKU_FEDERATION_CACHE_MB` | `500` | Federated media/cover art cache cap (MB) |
| `ONZOKU_LOG_LEVEL` | `info` | Log verbosity (`debug`, `info`, `warn`, `error`) |
| `ONZOKU_LOG_RING` | `5000` | In-memory log ring buffer lines for Server Admin → Logs |

#### Integrations & Lyrics
| Variable | Default | Description |
|---|---|---|
| `ONZOKU_MUSICBRAINZ_ARTISTINFO_AFTER_SCAN` | `false` | Enrich artist bios/images after scan |
| `ONZOKU_MUSICBRAINZ_ALBUMINFO_AFTER_SCAN` | `false` | Enrich album metadata after scan |
| `ONZOKU_LISTENBRAINZ_SYNC_MIRROR` | `false` | Mirror ListenBrainz play history |
| `ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN` | `false` | Sync ListenBrainz after library scans |
| `ONZOKU_LRCLIB_BASE` | — | Custom LRCLib API base URL |
| `ONZOKU_LRARED_BASE` | — | Custom lrc.red API base URL |
| `ONZOKU_NETEASE_BASE` | — | Custom NetEase lyrics API base URL |

</details>

---

## Documentation & Wiki

Full guides are available on the **[GitHub Wiki](https://github.com/Pulsar-DT/onzoku/wiki)** and in the in-repo **[`docs/`](docs/README.md)** directory:

- **[Getting Started](docs/getting-started.md)** — Docker Compose (PostgreSQL & SQLite), building from source, first-run admin setup, embedded Kikite Web App, and reverse proxies
- **[Configuration & Environment](docs/configuration-and-environment.md)** — CLI flags, `ONZOKU_*` environment variables, `config.json`, live settings, SQLite FTS5 / PostgreSQL, and FFmpeg transcoding
- **[Libraries, Permissions & Users](docs/libraries-permissions-and-users.md)** — Multi-library architecture, per-user & per-library vs. `PermAdmin` boundaries, personal API keys, and scanning
- **[Listen-Along & Federation](docs/listen-along-and-federation.md)** — Shared sessions, temporary guests, cross-server peer-track routing, `GET /session/<CODE>` handoff, and `SeekRevision`
- **[Discord RPC & Integrations](docs/discord-rpc-and-integrations.md)** — Server-side Discord Gateway Presence & QR login, Join Listen-Along buttons, ListenBrainz, and MusicBrainz
- **[Lyrics, Tagging & Beets](docs/lyrics-tagging-and-beets.md)** — Multi-provider synced lyrics, Beets + Chromaprint tagger, direct existing-library tag editing, and Sonic Analyzer
- **[API & OpenSubsonic](docs/api-and-opensubsonic.md)** — OpenSubsonic 1.16.1 compliance, `/rest/onzoku/*` extensions, and [Domain Contracts](docs/contracts.md)
- **[Troubleshooting & FAQ](docs/troubleshooting-and-faq.md)** — Reverse proxy / SSE tips, FFmpeg diagnostics, permissions, federation, and backups

---

## Development

```bash
# Run unit tests (SQLite FTS5)
make test

# Run full race-detected test suite (set ONZOKU_PARITY_PG_DSN to include Postgres parity tests)
make test-full

# Run golangci-lint with sqlite_fts5 build tags
make lint
```

### Architecture & Documentation
- Agent & contributor guide: [`AGENTS.md`](AGENTS.md)
- Domain contracts: [`docs/contracts.md`](docs/contracts.md)
- Changelog: [`CHANGELOG.md`](CHANGELOG.md)
- Conformance scripts: [`docs/conformance/`](docs/conformance/)

---

## Companion Client

Looking for a native client across **Android, iOS, macOS, Windows, Linux, Android Auto, Apple CarPlay, and Web**? Check out **[Kikite](https://github.com/Pulsar-DT/kikite)**.

## License

Licensed under the terms in [`LICENSE`](LICENSE).
