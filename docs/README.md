# Onzoku Documentation

Welcome to the **Onzoku** documentation. Onzoku is a fast, self-hosted **OpenSubsonic 1.16.1** music server written in Go, built as the companion backend for **[Kikite](https://github.com/Pulsar-DT/kikite)** (with the Kikite Web SPA bundled out of the box, currently `v0.0.93`) while staying compatible with standard Subsonic and OpenSubsonic clients.

---

## Guides

| Guide | Description |
|---|---|
| **[Getting Started](getting-started.md)** | Docker Compose (PostgreSQL & SQLite), building from source, first-run admin setup, embedded Kikite Web App (`v0.0.93`), TV QR pairing, and reverse proxy configuration (`ONZOKU_TRUSTED_PROXIES`). |
| **[Configuration & Environment](configuration-and-environment.md)** | Complete reference for CLI flags, `ONZOKU_*` environment variables (proxy auth, CORS allow-list, ReplayGain transcoding, webhooks, podcasts, `mpv` Jukebox), `config.json`, live runtime settings, SQLite/PostgreSQL, and **HLS adaptive streaming**. |
| **[Libraries, Permissions & Users](libraries-permissions-and-users.md)** | Multi-library architecture, per-user & per-library vs. `PermAdmin` permission boundaries, TV QR device pairing, reverse-proxy header auth, personal API keys, M3U auto-sync, `.cue`/`.m4b` chapters, per-user shared playlists, and custom cover art/avatars. |
| **[Listen-Along & Federation](listen-along-and-federation.md)** | Shared Sessions, cross-server Federated Listen-Along, Temporary Guest Access, peer-track routing (`X-Onzoku-Session-Token`, allowlists, SSRF protection), cross-library fallback, `GET /session/<CODE>` URI handoff, SSE hardening, and `SeekRevision` restart/loop sync. |
| **[Discord RPC & Integrations](discord-rpc-and-integrations.md)** | Server-side Discord Gateway Presence & QR login, Join Listen-Along buttons, **HMAC-SHA256 signed outbound webhooks**, **ListenBrainz** scrobbling, global artist top songs, Labs similarity & scrobble export/import, and MusicBrainz enrichment. |
| **[Lyrics, Tagging & Beets](lyrics-tagging-and-beets.md)** | Multi-provider synced lyrics + background lyrics prefetch, **Picard-style AcoustID + MusicBrainz tagger** (clustering, interactive candidates, per-track diffs, search/reidentify, manual MBID/URL attach, manual tag overrides, library enqueue), direct tag editing, and the 96-dim MIR Sonic Analyzer (`autoAnalyze`, artist centroids, `CorpusCache`). |
| **[API & OpenSubsonic](api-and-opensubsonic.md)** | OpenSubsonic 1.16.1 compliance (`sonicSimilarity`, ListenBrainz `getTopSongs`), HLS streaming, ReplayGain, chapters, webhooks, TV QR pairing, Library Health Audit, hot SQLite backup, `/healthz`, `/readyz`, `/metrics`, and `/rest/onzoku/*` extensions. |
| **[Domain Contracts](contracts.md)** | Authoritative subsystem invariants for lyrics, upload deduplication, dual-DB SQLite/Postgres parity (`028_wave2b_ecosystem.sql`), permission scoping, sessions/federation, streaming/HLS/ReplayGain, webhooks, chapters, Picard tagger, and ops/metrics. |
| **[Troubleshooting & FAQ](troubleshooting-and-faq.md)** | Reverse proxy / `ONZOKU_TRUSTED_PROXIES`, SSE hardening, `/healthz`/`/readyz`/`/metrics`, FFmpeg/HLS cache clearing, webhook SSRF, Library Health Audit, permissions, federation, and hot SQLite backups. |

---

## Additional Resources

- **GitHub Wiki:** [Pulsar-DT/onzoku Wiki](https://github.com/Pulsar-DT/onzoku/wiki)
- **Companion Client:** [Kikite (Desktop, Mobile, TV, Car & Web)](https://github.com/Pulsar-DT/kikite)
- **Ecosystem Integrations:** [Kikite Integrations (CLI, OBS, KDE Plasma & Desktop)](https://github.com/Pulsar-DT/kikite-integrations)
- **Conformance Suite:** [`docs/conformance/`](conformance/)
- **Releases & Changelog:** [GitHub Releases](https://github.com/Pulsar-DT/onzoku/releases) · [`CHANGELOG.md`](../CHANGELOG.md)
