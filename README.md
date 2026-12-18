<div align="center">
  <img src="icon/onzoku-icon.svg" alt="Onzoku" width="84" height="84" />
  <h1>Onzoku</h1>
  <p><strong>A fast, self-hosted OpenSubsonic 1.16.1 music server written in Go — the official backend for <a href="https://github.com/Pulsar-DT/kikite">Kikite</a> (with Kikite Web bundled out of the box).</strong></p>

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
    <a href="#quick-start"><strong>Quick Start</strong></a> •
    <a href="#highlights">Highlights</a> •
    <a href="https://github.com/Pulsar-DT/onzoku/wiki"><strong>Wiki</strong></a> •
    <a href="docs/README.md">Docs</a> •
    <a href="#development">Development</a> •
    <a href="https://github.com/Pulsar-DT/kikite">Kikite Client</a>
  </p>
</div>

> **Bundled Web UI:** Multi-arch Docker images (`linux/amd64`, `linux/arm64`) ship with the **[Kikite](https://github.com/Pulsar-DT/kikite)** web player, Server Admin UI, `ffmpeg`, `mpv`, `python3`, `chromaprint`, and a pre-built **Beets** venv ready out of the box.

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

- **OpenSubsonic 1.16.1 + Onzoku Extensions** — Works with [Kikite](https://github.com/Pulsar-DT/kikite), Symfonium, Feishin, Tempo, and Amperfy, plus smart playlists with nested groups & live preview, `.m3u8` import/export, listening stats, 96-dim MIR sonic similarity (Z-score, CSLS, MMR, `CorpusCache`), full discography `getTopSongs` (up to 5,000 tracks), and absolute `artistImageUrl` URLs. ([API Guide →](docs/api-and-opensubsonic.md))
- **Shared, Federated & Guest Listen-Along** — Real-time SSE multi-device and cross-server listening sessions with Temporary Guest access (`/rest/onzoku/sessions/guest/*`), privacy-preserving `GET /session/<CODE>` URI handoff, federated peer-track routing (`/rest/onzoku/sessions/peer/*`), and monotonic `SeekRevision` sync. ([Guide →](docs/listen-along-and-federation.md))
- **Server-Side Discord Gateway Presence** — Per-user Discord Rich Presence (token or QR login, AES-GCM encrypted) with multi-artist formatting, **Join Listen-Along** Gateway buttons, and federated `publicCover.view` thumbnails. ([Guide →](docs/discord-rpc-and-integrations.md))
- **Per-User & Per-Library Scoping** — Multi-library isolation with per-user API keys, synced preferences, ListenBrainz, per-library MusicBrainz enrichment, lyrics provider rankings, sonic analysis, and tag editing cleanly separated from `PermAdmin`. ([Guide →](docs/libraries-permissions-and-users.md))
- **Multi-Source Lyrics, Tagging & Beets** — Embedded tags, `.lrc`/`.ttml` sidecars, LRCLib, lrc.red, and NetEase with provenance-preserving `.lrc` auto-save, direct library tag editing (`/rest/onzoku/tags/*`), Visual Beets + Chromaprint tagger, and multi-worker Sonic Analyzer. ([Guide →](docs/lyrics-tagging-and-beets.md))
- **Built for Large Libraries & Observability** — PostgreSQL or SQLite (WAL read/write pool split + FTS5 + 256 MiB mmap), `/healthz` + `/readyz` + `/metrics`, `ONZOKU_TRUSTED_PROXIES` rate-limit support, `fsnotify` watcher, EBU R128 ReplayGain, custom FFmpeg transcode profiles (`-frag_duration 1000000`), and `mpv` Jukebox. ([Config Guide →](docs/configuration-and-environment.md))

---

## Documentation & Wiki

Full guides live on the **[Onzoku GitHub Wiki](https://github.com/Pulsar-DT/onzoku/wiki)** and in-repo under [`docs/`](docs/README.md):

| Guide | Topics |
|---|---|
| **[Getting Started](docs/getting-started.md)** | Docker Compose (PostgreSQL & SQLite), source builds, first-run setup, reverse proxies |
| **[Configuration & Environment](docs/configuration-and-environment.md)** | CLI flags, all `ONZOKU_*` env vars, `config.json`, live settings, DB & FFmpeg transcoding |
| **[Libraries, Permissions & Users](docs/libraries-permissions-and-users.md)** | Multi-library architecture, per-user vs. `PermAdmin` matrix, API keys & scanning |
| **[Listen-Along & Federation](docs/listen-along-and-federation.md)** | Shared sessions, temporary guests, peer-track routing, `/session/<CODE>` & `SeekRevision` |
| **[Discord RPC & Integrations](docs/discord-rpc-and-integrations.md)** | Server-side Discord Gateway Presence & QR login, Join buttons, ListenBrainz & MusicBrainz |
| **[Lyrics, Tagging & Beets](docs/lyrics-tagging-and-beets.md)** | Synced lyrics providers, Beets + Chromaprint tagger, direct tag editing & Sonic Analyzer |
| **[API & OpenSubsonic](docs/api-and-opensubsonic.md)** | OpenSubsonic 1.16.1 compliance, `/rest/onzoku/*` extensions & [Domain Contracts](docs/contracts.md) |
| **[Troubleshooting & FAQ](docs/troubleshooting-and-faq.md)** | Reverse proxy / SSE, FFmpeg diagnostics, permissions, federation & backups |

---

## Development

```bash
make test       # Unit tests (SQLite FTS5)
make test-full  # Race-detected suite (set ONZOKU_PARITY_PG_DSN for Postgres parity)
make lint       # golangci-lint with sqlite_fts5 tags
```

- Companion client: **[Kikite](https://github.com/Pulsar-DT/kikite)** · Contributor guide: [`AGENTS.md`](AGENTS.md) · Contracts: [`docs/contracts.md`](docs/contracts.md) · Conformance: [`docs/conformance/`](docs/conformance/) · Changelog: [`CHANGELOG.md`](CHANGELOG.md) · License: [`LICENSE`](LICENSE)
