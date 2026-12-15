# Discord RPC & Integrations

Onzoku includes built-in, server-side integrations for **Discord Gateway Rich Presence**, **ListenBrainz**, and **MusicBrainz / Cover Art Archive**.

---

## Server-Side Discord Gateway Presence

Unlike desktop-only local IPC Rich Presence, Onzoku maintains a **per-user server-side Discord Gateway connection**. Once linked, your **"Listening to Kikite"** status updates automatically regardless of which device you play from (Android, iOS, CarPlay, Android Auto, Web, Desktop, or third-party Subsonic clients).

### Connecting Your Discord Account

Each authenticated user configures their own Discord presence independently (no `PermAdmin` required) via **Kikite → Settings → Discord Presence** or the API:

- **Discord QR Remote-Auth Login (Recommended):**
  - `POST /rest/onzoku/discordPresence/qr/start` — Starts a Discord remote-auth QR session.
  - `GET /rest/onzoku/discordPresence/qr/status` — Polls scan/approval state until linked.
  - `POST /rest/onzoku/discordPresence/qr/cancel` — Cancels a pending QR flow.
- **Direct Token / Settings Management:**
  - `GET/POST/DELETE /rest/onzoku/user/discord-presence` (alias: `/rest/onzoku/discordPresence`).

Credentials are encrypted at rest with **AES-GCM** using `ONZOKU_MASTER_KEY` (or the auto-persisted `<data>/master.key`) and stored per-user in `user_props`.

### Rich Presence Features

- **Multi-artist RPC formatting:** Collaborating artists are formatted cleanly across track presence updates.
- **"Join Listen-Along" Gateway Buttons:** When you host a shareable Listen-Along session on a server with a publicly reachable `https://` URL, Onzoku emits Discord Gateway `buttons` and `metadata.button_urls` pointing to `https://<your-server>/session/<CODE>`.
  - Works for **solo hosts** as soon as `showInDiscordRpc` and `allowOthers` are enabled (before a second listener joins), as well as active multi-listener rooms with party counts.
- **Federated `publicCover.view` Thumbnails & Fallbacks:**
  - Onzoku mints and serves cover thumbnails via `/rest/publicCover.view` so Discord can render album artwork for both local and federated Listen-Along tracks without exposing private credentials.
  - If album cover art is missing, `buildDiscordTrackState` falls back to **disc art**.
  - If `ONZOKU_PUBLIC_URL` is not explicitly set, background presence sync automatically falls back to the **reverse-proxy observed public base URL** captured from `X-Forwarded-Proto` + `X-Forwarded-Host`.
  - Transient MusicBrainz or Cover Art Archive errors are **never cached as empty**, so artwork recovers automatically on subsequent attempts.

---

## ListenBrainz Scrobbling & History Sync

ListenBrainz integration is **per-user** — every authenticated user can link their own ListenBrainz token without admin privileges:

- `GET /rest/onzoku/integrations` — View integration status for the current user and server.
- `POST /rest/onzoku/integrations/listenBrainz/link` — Link your personal ListenBrainz user token (encrypted at rest with AES-GCM).
- `POST /rest/onzoku/integrations/listenBrainz/unlink` — Remove your linked token.
- `POST /rest/onzoku/integrations/listenBrainz/sync` — Manually trigger play history synchronization.

### Server-Wide ListenBrainz Environment Variables

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_LISTENBRAINZ_BASE` | *(official API)* | Custom ListenBrainz-compatible API base URL (e.g. Maloja or self-hosted instance). |
| `ONZOKU_LISTENBRAINZ_SYNC_MIRROR` | `false` | Mirror ListenBrainz play history. |
| `ONZOKU_LISTENBRAINZ_SYNC_AFTER_SCAN` | `false` | Trigger ListenBrainz sync after library scans complete. |

---

## MusicBrainz Enrichment & Cover Art Archive

Onzoku enriches artist biographies, artist images, and album metadata using **MusicBrainz** and the **Cover Art Archive (CAA)**.

### Per-Library Enrichment with Live Progress

Any authenticated user can trigger MusicBrainz enrichment scoped to their accessible libraries:

- `/rest/onzoku/integrations/musicBrainz/artistInfo` — Enrich artist metadata and images with live progress reporting.
- `/rest/onzoku/integrations/musicBrainz/albumInfo` — Enrich album metadata and artwork with live progress reporting.

### Configuration

| Variable | Default | Description |
|---|---|---|
| `ONZOKU_MUSICBRAINZ_BASE` | *(official API)* | Custom MusicBrainz mirror base URL. |
| `ONZOKU_MUSICBRAINZ_RATE` | `1` | Rate limit in requests per second (default `1` req/s to respect MusicBrainz public API guidelines). |
| `ONZOKU_MUSICBRAINZ_ARTISTINFO_AFTER_SCAN` | `false` | Automatically enrich artist info after library scans. |
| `ONZOKU_MUSICBRAINZ_ALBUMINFO_AFTER_SCAN` | `false` | Automatically enrich album info after library scans. |
| `ONZOKU_CAA_BASE` | *(official API)* | Custom Cover Art Archive base URL. |
