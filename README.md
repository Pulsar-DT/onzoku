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
- **Kikite Web Player & Server Admin:** `http://localhost:4100/` — on first boot, set `ONZOKU_ADMIN_USER` / `ONZOKU_ADMIN_PASSWORD`, or check container logs (`docker compose logs onzoku`) for the **one-time cryptographically random bootstrap password** (no hardcoded default password).
- **OpenSubsonic API:** `http://localhost:4100/rest/` (supports `Authorization: Bearer <apiKey>`, signed `HttpOnly` session cookies, scoped API keys, and standard OpenSubsonic auth)
- **Pre-built static Linux binaries:** [`onzoku-linux-amd64`](https://github.com/Pulsar-DT/onzoku/releases/latest/download/onzoku-linux-amd64) · [`onzoku-linux-arm64`](https://github.com/Pulsar-DT/onzoku/releases/latest/download/onzoku-linux-arm64) · [All Releases](https://github.com/Pulsar-DT/onzoku/releases)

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

- **OpenSubsonic 1.16.1, Playlists & Podcasts** — Works with [Kikite](https://github.com/Pulsar-DT/kikite), Symfonium, Feishin, Tempo, and Amperfy, adding **HLS adaptive streaming** (`/rest/hls.m3u8`), **server-side ReplayGain transcoding** with clipping protection, **M3U/M3U8 auto-sync**, **`.cue` sheet & `.m4b` audiobook chapters**, **Smart Playlists** (nested groups, `mood` tag + sonic filters, `between`/`notBetween` ranges, `maxPerArtist`, extra sort modes, live preview, and **Freeze as Static Playlist**), **collaborative playlists** (`viewer`/`editor` roles, per-user shared smart playlists, and conflict-safe `POST /rest/onzoku/playlists/patch`), **podcast auto-download, `keepLatest` pruning & OPML 2.0 import/export**, **server-side OpenGraph & Twitter Cards** for `/share/<id>` links, and unified per-user SSE events (`/rest/onzoku/events` with `Last-Event-ID` replay). ([API Guide →](docs/api-and-opensubsonic.md))
- **Sonic Discovery, Radio & Mixes** — 96-dim MIR **Sonic Similarity** (`sonicSimilarity` extension + artist-level centroids), **Acoustic Descriptor Radio** (`/rest/onzoku/sonic/radio` with vibe presets `chill`/`energetic`/`focus`/`workout`/`late-night`/`upbeat`/`melancholy` and descriptor ranges), **Multi-Seed Centroid Sonic Mixes** (`/rest/onzoku/sonic/mix` with Rocchio negative repulsion and recency/low-rating negative feedback), and **ListenBrainz/MusicBrainz artist top songs** (with local fallback up to 5,000 tracks). ([Guide →](docs/lyrics-tagging-and-beets.md))
- **Shared, Federated & Guest Listen-Along** — Real-time SSE multi-device and cross-server listening sessions with proxy-hardened SSE streams (`no-transform` / `identity`), Temporary Guest access (`/rest/onzoku/sessions/guest/*`), privacy-preserving `GET /session/<CODE>` URI handoff, federated peer-track routing (`/rest/onzoku/sessions/peer/*`), and monotonic `SeekRevision` sync across explicit seeks, same-track restarts (`jump`/`next`/`previous`), and loop restarts. ([Guide →](docs/listen-along-and-federation.md))
- **Discord Gateway Presence, Webhooks & Multi-Target Scrobbling** — Per-user server-side Discord Rich Presence (token or QR login, AES-GCM encrypted) with multi-artist formatting, **Join Listen-Along** buttons, and federated `publicCover.view` thumbnails; **HMAC-SHA256 signed outbound webhooks**; **ListenBrainz** scrobbling, history sync, top recordings, Labs similarity, scrobble export/import, and **multi-target ListenBrainz-compatible scrobbling** (`/rest/onzoku/integrations/scrobbleTargets` for Maloja, Koito, self-hosted ListenBrainz, etc.); plus desktop/OBS/CLI tools in **[Kikite Integrations](https://github.com/Pulsar-DT/kikite-integrations)**. ([Guide →](docs/discord-rpc-and-integrations.md))
- **Security, Scoped Auth & Multi-Library Isolation** — Secure first-boot admin bootstrap (env vars or one-time random password), **`Authorization: Bearer <apiKey>`** & signed **`HttpOnly` session cookies** (`/rest/onzoku/auth/login`, `/rest/onzoku/auth/logout`), **least-privilege scoped API keys** (`*`, `browse`, `stream`, `playlists`, `scrobble`, `upload`, `tagger`, `admin`) with prefix & `lastUsedAt`/`lastUsedIp` telemetry, **TV / Device QR pairing** (`/pair/<CODE>`), reverse-proxy header auth (`Remote-User`), custom cover art & avatars, and library-scoped curation cleanly separated from `PermAdmin`. ([Guide →](docs/libraries-permissions-and-users.md))
- **Multi-Source Lyrics & Picard-Grade 3-Tier Tagger** — Embedded tags, `.lrc`/`.ttml` sidecars, LRCLib, lrc.red, and NetEase with `.lrc` auto-save and **background lyrics prefetch**; a **Picard-grade 3-tier AcoustID + MusicBrainz tagger** (Tier-1 ISRC/barcode/MBID matching, multi-token similarity, `(Live)`/`(Remix)`/`(Instrumental)` qualifier separation, length & artist/album contradiction discriminators, `Album > EP > Single` preference, VA/compilation/bootleg penalties, 40-recording AcoustID expansion & album-targeted MusicBrainz fallback, interactive diffs, manual overrides & library enqueue); and direct tag editing. ([Guide →](docs/lyrics-tagging-and-beets.md))
- **Performance, Verified Backups & Operations** — PostgreSQL (`pg_trgm`/`simple`/`unaccent`) or SQLite (WAL read/write pool split + FTS5 `trigram` + 256 MiB mmap + pre-migration `VACUUM INTO` snapshots + self-healing WAL/integrity maintenance), **master-key-aware verified `.tar.gz` backup bundles** (`/rest/onzoku/admin/backup/bundle`) & **`onzoku restore`** CLI, directory-scoped realtime watcher rescans & incremental dirty-album finalization, zero-DB cover art fast-path (`ETag`/`304`), smart webclient caching with `.br`/`.gz` sidecars, request correlation IDs (`X-Request-Id`/`traceparent`), panic-recovery middleware, built-in log rotation & JSON logs, Docker `HEALTHCHECK`, `/healthz` + `/readyz` + Prometheus `/metrics`, `ONZOKU_TRUSTED_PROXIES` & CORS allow-list, EBU R128 ReplayGain, and `mpv` Jukebox. ([Config Guide →](docs/configuration-and-environment.md))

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
