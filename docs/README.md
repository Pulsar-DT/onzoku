# Onzoku Documentation

Welcome to the **Onzoku** documentation. Onzoku is a fast, self-hosted **OpenSubsonic 1.16.1** music server written in Go, built as the companion backend for **[Kikite](https://github.com/Pulsar-DT/kikite)** (with the Kikite Web SPA bundled out of the box) while staying compatible with standard Subsonic and OpenSubsonic clients.

---

## Guides

| Guide | Description |
|---|---|
| **[Getting Started](getting-started.md)** | Docker Compose (PostgreSQL & SQLite), building from source, first-run admin setup, embedded Kikite Web App, and reverse proxy configuration (`X-Forwarded-Proto` / `X-Forwarded-Host`). |
| **[Configuration & Environment](configuration-and-environment.md)** | Complete reference for CLI flags, `ONZOKU_*` environment variables (including `ONZOKU_TRUSTED_PROXIES`), `config.json`, live runtime settings, data/cache layout, SQLite WAL read/write pool split & PostgreSQL, and FFmpeg transcoding. |
| **[Libraries, Permissions & Users](libraries-permissions-and-users.md)** | Multi-library architecture, per-user & per-library vs. `PermAdmin` permission boundaries, personal API keys, library scanning, `"; "` multi-artist formatting, and absolute `artistImageUrl` resolution. |
| **[Listen-Along & Federation](listen-along-and-federation.md)** | Shared Sessions, cross-server Federated Listen-Along, Temporary Guest Access, peer-track routing (`X-Onzoku-Session-Token`, allowlists, SSRF protection), cross-library fallback, `GET /session/<CODE>` URI handoff, and `SeekRevision`. |
| **[Discord RPC & Integrations](discord-rpc-and-integrations.md)** | Server-side Discord Gateway Presence & QR login, multi-artist RPC, Join Listen-Along buttons, federated `publicCover.view` thumbnails, ListenBrainz scrobbling & sync, and MusicBrainz enrichment. |
| **[Lyrics, Tagging & Beets](lyrics-tagging-and-beets.md)** | Multi-provider synced lyrics (4-slot concurrency & anti-poisoning), Beets upload & library re-tagging, direct existing-library tag editing, and the 96-dim MIR Sonic Analyzer with Z-score, CSLS, MMR & `CorpusCache`. |
| **[API & OpenSubsonic](api-and-opensubsonic.md)** | OpenSubsonic 1.16.1 compliance, `/healthz`, `/readyz`, `/metrics`, Smart Playlist preview, `.m3u8` import/export, and `/rest/onzoku/*` extension overview. |
| **[Domain Contracts](contracts.md)** | Authoritative subsystem invariants for lyrics, upload deduplication, dual-DB SQLite/Postgres parity, permission scoping, sessions/federation, streaming, and ops/playlists. |
| **[Troubleshooting & FAQ](troubleshooting-and-faq.md)** | Reverse proxy / `ONZOKU_TRUSTED_PROXIES`, SSE, `/healthz`/`/readyz`/`/metrics`, FFmpeg transcoding & **Server admin → Transcoding** cache clearing, permissions, federation, and backups. |

---

## Additional Resources

- **GitHub Wiki:** [Pulsar-DT/onzoku Wiki](https://github.com/Pulsar-DT/onzoku/wiki)
- **Companion Client:** [Kikite (Desktop, Mobile, Car & Web)](https://github.com/Pulsar-DT/kikite)
- **Conformance Suite:** [`docs/conformance/`](conformance/)
- **Releases & Changelog:** [GitHub Releases](https://github.com/Pulsar-DT/onzoku/releases) · [`CHANGELOG.md`](../CHANGELOG.md)
