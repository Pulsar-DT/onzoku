<p align="center">
  <strong>English</strong> | <a href="README.zh-CN.md">简体中文</a>
</p>

<div align="center">
  <img src="icon/onzoku-icon.svg" alt="Onzoku" width="84" height="84" />
  <h1>Onzoku</h1>
  <p><strong>A fast, self-hosted OpenSubsonic 1.16.1 music server written in Go — the official backend for <a href="https://github.com/Pulsar-DT/kikite">Kikite</a> (with Kikite Web bundled out of the box).</strong></p>

  <p>
    <a href="https://github.com/Pulsar-DT/kikite"><img src="https://img.shields.io/badge/Companion%20Client-Kikite-0f766e?style=flat-square&logo=flutter&logoColor=white" alt="Companion Client: Kikite" /></a>
    <a href="https://github.com/Pulsar-DT/kikite-integrations"><img src="https://img.shields.io/badge/Ecosystem-Kikite%20Integrations-0f766e?style=flat-square" alt="Kikite Integrations" /></a>
    <a href="https://github.com/Pulsar-DT/onzoku/releases"><img src="https://img.shields.io/github/v/release/Pulsar-DT/onzoku?include_prereleases&style=flat-square&color=0f766e" alt="Release" /></a>
    <a href="https://github.com/Pulsar-DT/onzoku/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/Pulsar-DT/onzoku/ci.yml?style=flat-square&label=CI" alt="CI" /></a>
    <img src="https://img.shields.io/badge/Go-1.26-007d9c?style=flat-square&logo=go&logoColor=white" alt="Go 1.26" />
    <img src="https://img.shields.io/badge/docker-amd64%20%7C%20arm64-1d63ed?style=flat-square&logo=docker&logoColor=white" alt="Docker Multi-Arch" />
    <img src="https://img.shields.io/badge/OpenSubsonic-1.16.1-0f766e?style=flat-square" alt="OpenSubsonic" />
    <a href="LICENSE"><img src="https://img.shields.io/github/license/Pulsar-DT/onzoku?style=flat-square&color=334155" alt="License" /></a>
  </p>

  <p>
    <a href="#quick-start"><strong>Quick Start</strong></a> •
    <a href="#highlights">Highlights</a> •
    <a href="https://github.com/Pulsar-DT/onzoku/wiki"><strong>Wiki</strong></a> •
    <a href="docs/README.md">Docs</a> •
    <a href="#development">Development</a> •
    <a href="https://github.com/Pulsar-DT/kikite">Kikite Client</a> •
    <a href="https://github.com/Pulsar-DT/kikite-integrations">Integrations</a>
  </p>
</div>

> **Bundled Web UI:** Multi-arch Docker images (`linux/amd64`, `linux/arm64`) and release binaries ship with the **[Kikite](https://github.com/Pulsar-DT/kikite)** Web SPA (`v0.0.93`, auto-synced on Kikite releases via `kikite-web-updated`), Server Admin UI, `ffmpeg`/`ffprobe`, `mpv`, `python3`, `chromaprint`, and a pre-built **Beets** venv ready out of the box.

---

## Quick Start

### Docker Compose — PostgreSQL (Recommended)

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.postgres.example.yml
cp docker-compose.postgres.example.yml docker-compose.yml
# Edit POSTGRES_PASSWORD, ONZOKU_DB_DSN, and your /music volume path
docker compose up -d
```

### Docker Compose — SQLite (Single Container)

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.sqlite.example.yml
cp docker-compose.sqlite.example.yml docker-compose.yml
# Edit your /music volume path
docker compose up -d
```

Once running:
- **Kikite Web Player & Server Admin:** `http://localhost:4100/` (default login: `admin` / `password` — change it in **Settings → Server admin → Users**)
- **OpenSubsonic API:** `http://localhost:4100/rest/`
- **Pre-built static Linux binary:** [`onzoku-linux-amd64` (Direct Download)](https://github.com/Pulsar-DT/onzoku/releases/latest/download/onzoku-linux-amd64) · [All Releases](https://github.com/Pulsar-DT/onzoku/releases)

> **Volume note:** The container runs as non-root `onzoku` (`1000:1000`). If bind-mounting `/data`, run `mkdir -p ./onzoku_data && sudo chown -R 1000:1000 ./onzoku_data` (or set `user: "${UID}:${GID}"`). See **[Getting Started](docs/getting-started.md)** for reverse proxy & TLS setup.

<details>
  <summary><strong>Build from Source (Go 1.26+ &amp; FFmpeg)</strong></summary>

```bash
git clone https://github.com/Pulsar-DT/onzoku.git
cd onzoku
make build
./dist/onzoku --data ./data

# Optional: embed a pre-built Kikite web bundle
cp -r /path/to/kikite/build/web/* internal/webclient/dist/
CGO_ENABLED=1 go build -tags "sqlite_fts5 embed_web" -o onzoku ./cmd/main
```

</details>

---

## Highlights

- **OpenSubsonic 1.16.1 + Adaptive Streaming & Chapters** — Works with [Kikite](https://github.com/Pulsar-DT/kikite), Symfonium, Feishin, Tempo, and Amperfy, adding **HLS adaptive streaming** (`/rest/hls.m3u8`), **server-side ReplayGain transcoding** with clipping protection, **M3U/M3U8 auto-sync**, **`.cue` sheet & `.m4b` audiobook chapters**, smart playlists with nested groups & live preview, per-user shared playlists, **ListenBrainz/MusicBrainz artist top songs** (with local play-count & album-order fallback up to 5,000 tracks), and 96-dim MIR **Sonic Similarity** (`sonicSimilarity` extension + artist-level centroids). ([API Guide →](docs/api-and-opensubsonic.md))
- **Shared, Federated & Guest Listen-Along** — Real-time SSE multi-device and cross-server listening sessions with proxy-hardened SSE streams (`no-transform` / `identity`), Temporary Guest access (`/rest/onzoku/sessions/guest/*`), privacy-preserving `GET /session/<CODE>` URI handoff, federated peer-track routing (`/rest/onzoku/sessions/peer/*`), and monotonic `SeekRevision` sync across explicit seeks, same-track restarts (`jump`/`next`/`previous`), and loop restarts. ([Guide →](docs/listen-along-and-federation.md))
- **Discord Gateway Presence, Webhooks & Integrations** — Per-user server-side Discord Rich Presence (token or QR login, AES-GCM encrypted) with multi-artist formatting, **Join Listen-Along** buttons, and federated `publicCover.view` thumbnails; **HMAC-SHA256 signed outbound webhooks**; **ListenBrainz** scrobbling, history sync, top recordings, Labs similarity, and scrobble export/import; plus desktop/OBS/CLI tools in **[Kikite Integrations](https://github.com/Pulsar-DT/kikite-integrations)**. ([Guide →](docs/discord-rpc-and-integrations.md))
- **Per-User, Per-Library & TV Pairing** — Multi-library isolation with **TV / Device QR pairing** (`/pair/<CODE>`), personal API keys, reverse-proxy header auth (`Remote-User`), per-user shared playlists, custom cover art & avatars, synced preferences, and library-scoped curation cleanly separated from `PermAdmin`. ([Guide →](docs/libraries-permissions-and-users.md))
- **Multi-Source Lyrics, Picard-Style Tagger & Sonic Analyzer** — Embedded tags, `.lrc`/`.ttml` sidecars, LRCLib, lrc.red, and NetEase with `.lrc` auto-save and **background lyrics prefetch**; a **Picard-style AcoustID + MusicBrainz tagger** with album clustering, interactive candidates, per-track diffs, MusicBrainz search/reidentify, manual MBID/URL attach, manual tag overrides, and library enqueue; direct tag editing; and a multi-worker **Sonic Analyzer** with `autoAnalyze`. ([Guide →](docs/lyrics-tagging-and-beets.md))
- **Built for Large Libraries & Observability** — PostgreSQL or SQLite (WAL read/write pool split + FTS5 + 256 MiB mmap + hot `VACUUM INTO` backup), **Library Health Audit**, `/healthz` + `/readyz` + expanded Prometheus `/metrics`, `ONZOKU_TRUSTED_PROXIES` & CORS allow-list, `fsnotify` watcher, EBU R128 ReplayGain, custom FFmpeg transcode profiles (`-frag_duration 1000000`), and `mpv` Jukebox. ([Config Guide →](docs/configuration-and-environment.md))

---

## Documentation & Wiki

Full guides live on the **[Onzoku GitHub Wiki](https://github.com/Pulsar-DT/onzoku/wiki)** and in-repo under [`docs/`](docs/README.md):

| Guide | Topics |
|---|---|
| **[Getting Started](docs/getting-started.md)** | Docker Compose (PostgreSQL & SQLite), source builds, embedded Kikite Web (`v0.0.93`), TV QR pairing & reverse proxies |
| **[Configuration & Environment](docs/configuration-and-environment.md)** | CLI flags, all `ONZOKU_*` env vars, proxy auth, CORS, HLS adaptive streaming, ReplayGain transcoding & `mpv` Jukebox |
| **[Libraries, Permissions & Users](docs/libraries-permissions-and-users.md)** | Multi-library architecture, M3U/CUE/M4B scanning, TV pairing, shared playlists, custom art & `PermAdmin` matrix |
| **[Listen-Along & Federation](docs/listen-along-and-federation.md)** | Shared sessions, temporary guests, peer-track routing, `/session/<CODE>`, SSE hardening & `SeekRevision` sync |
| **[Discord RPC & Integrations](docs/discord-rpc-and-integrations.md)** | Discord Gateway Presence & QR login, signed outbound webhooks, ListenBrainz top songs/export & MusicBrainz |
| **[Lyrics, Tagging & Beets](docs/lyrics-tagging-and-beets.md)** | Synced lyrics & prefetch, Picard-style AcoustID + MusicBrainz tagger, direct tag editing & Sonic Analyzer |
| **[API & OpenSubsonic](docs/api-and-opensubsonic.md)** | OpenSubsonic 1.16.1 compliance, HLS, webhooks, chapters, `/rest/onzoku/*` extensions & [Domain Contracts](docs/contracts.md) |
| **[Troubleshooting & FAQ](docs/troubleshooting-and-faq.md)** | Reverse proxy / SSE, FFmpeg/HLS diagnostics, webhooks, Library Health Audit, hot SQLite backups & permissions |

---

## Development

```bash
make test       # Unit tests (SQLite FTS5)
make test-full  # Race-detected suite (set ONZOKU_PARITY_PG_DSN for Postgres parity)
make lint       # golangci-lint with sqlite_fts5 tags
```

- Ecosystem: **[Kikite Client](https://github.com/Pulsar-DT/kikite)** · **[Kikite Integrations](https://github.com/Pulsar-DT/kikite-integrations)** · Contributor guide: [`AGENTS.md`](AGENTS.md) · Contracts: [`docs/contracts.md`](docs/contracts.md) · Conformance: [`docs/conformance/`](docs/conformance/) · Changelog: [`CHANGELOG.md`](CHANGELOG.md) · License: [`LICENSE`](LICENSE)
