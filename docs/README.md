# Onzoku Documentation

Welcome to the **Onzoku** documentation. Onzoku is a fast, self-hosted **OpenSubsonic 1.16.1** music server written in Go, built as the companion backend for **[Kikite](https://github.com/Pulsar-DT/kikite)** (with the Kikite Web SPA bundled out of the box, currently `v0.0.93`) while staying compatible with standard Subsonic and OpenSubsonic clients.

---

## Guides

| Guide | Description |
|---|---|
| **[Getting Started](getting-started.md)** | Docker Compose (PostgreSQL & SQLite), `linux-amd64`/`linux-arm64` binaries, Docker `HEALTHCHECK`, secure first-boot admin setup, embedded Kikite Web App (`v0.0.93`), TV QR pairing, and reverse proxies (`ONZOKU_TRUSTED_PROXIES`). |
| **[Configuration & Environment](configuration-and-environment.md)** | Complete reference for CLI flags, `onzoku restore`, `ONZOKU_*` env vars (admin bootstrap, log rotation/JSON logs, proxy auth, CORS, ReplayGain, webhooks, podcasts, `mpv` Jukebox), SQLite/PostgreSQL trigram search & maintenance, and **HLS adaptive streaming**. |
| **[Libraries, Permissions & Users](libraries-permissions-and-users.md)** | Multi-library architecture, `Bearer`/cookie auth, scoped least-privilege API keys, collaborative playlists (`viewer`/`editor`, conflict-safe patching), directory-scoped watcher, M3U/CUE/M4B scanning, podcasts (auto-download, `keepLatest`, OPML 2.0), and custom art. |
| **[Listen-Along & Federation](listen-along-and-federation.md)** | Shared Sessions, cross-server Federated Listen-Along, Temporary Guest Access, peer-track routing (`X-Onzoku-Session-Token`, allowlists, SSRF protection), cross-library fallback, `GET /session/<CODE>` URI handoff, SSE hardening, and `SeekRevision` restart/loop sync. |
| **[Discord RPC & Integrations](discord-rpc-and-integrations.md)** | Server-side Discord Gateway Presence & QR login, Join Listen-Along buttons, **HMAC-SHA256 signed outbound webhooks**, **ListenBrainz** & **multi-target ListenBrainz-compatible scrobbling** (Maloja, Koito, etc.), global artist top songs, Labs similarity, and MusicBrainz enrichment. |
| **[Lyrics, Tagging & Beets](lyrics-tagging-and-beets.md)** | Multi-provider synced lyrics + prefetch, **Picard-grade 3-tier AcoustID + MusicBrainz tagger** (ISRC/MBID Tier-1, qualifier & contradiction discriminators, 40-recording AcoustID expansion), direct tag editing, and Sonic Analyzer (**Descriptor Radio** & **Multi-Seed Centroid Mixes**). |
| **[API & OpenSubsonic](api-and-opensubsonic.md)** | OpenSubsonic 1.16.1 compliance, unified SSE `/rest/onzoku/events`, Sonic Radio/Mix, Smart Playlist freeze, playlist patching, OPML 2.0, verified `.tar.gz` backup bundles, OpenGraph `/share/<id>` cards, `/healthz`, `/readyz`, `/metrics`, and `/rest/onzoku/*` extensions. |
| **[Domain Contracts](contracts.md)** | Authoritative subsystem invariants for lyrics, upload deduplication, dual-DB SQLite/Postgres parity, permission scoping, sessions/federation, streaming/HLS/ReplayGain, webhooks, chapters, Picard tagger, and ops/metrics. |
| **[Troubleshooting & FAQ](troubleshooting-and-faq.md)** | Reverse proxy / `ONZOKU_TRUSTED_PROXIES`, SSE hardening, request correlation IDs, `/healthz`/`/readyz`/`/metrics`, FFmpeg/HLS cache clearing, webhook SSRF, Library Health Audit, verified `.tar.gz` backup bundles & `onzoku restore`. |

---

## Additional Resources

- **GitHub Wiki:** [Pulsar-DT/onzoku Wiki](https://github.com/Pulsar-DT/onzoku/wiki)
- **Companion Client:** [Kikite (Desktop, Mobile, TV, Car & Web)](https://github.com/Pulsar-DT/kikite)
- **Ecosystem Integrations:** [Kikite Integrations (CLI, OBS, KDE Plasma & Desktop)](https://github.com/Pulsar-DT/kikite-integrations)
- **Conformance Suite:** [`docs/conformance/`](conformance/)
- **Releases & Changelog:** [GitHub Releases](https://github.com/Pulsar-DT/onzoku/releases) · [`CHANGELOG.md`](../CHANGELOG.md)
