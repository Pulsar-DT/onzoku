# Discord RPC, Webhooks & Integrations

Onzoku includes built-in, server-side integrations for **Discord Gateway Rich Presence**, **HMAC-SHA256 signed Outbound Webhooks**, **ListenBrainz** (scrobbling, global artist top songs, Labs similarity, and scrobble export/import), and **MusicBrainz / Cover Art Archive**.

For desktop, streaming, and OS-level companion integrations (CLI remote, OBS overlays, KDE Plasma media controls, and desktop helpers), see **[Kikite Integrations](https://github.com/Pulsar-DT/kikite-integrations)**.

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

## Outbound Webhooks

Administrators (`PermAdmin`) can configure outbound HTTP webhooks to notify external automation pipelines, home-automation hubs, chat bots, or companion services when server events occur.

### Supported Events

| Event | Trigger |
|---|---|
| `scan.completed` | A library scan finishes. |
| `upload.completed` | An audio upload batch completes ingestion. |
| `podcast.downloaded` | A podcast episode finishes downloading. |
| `scrobble.created` | A track scrobble is recorded. |
| `session.created` | A shared Listen-Along session is created. |
| `webhook.test` | Emitted synchronously by `/rest/onzokuWebhookTest` or `POST /api/admin/webhooks/{id}/test`. |

### Endpoints (`PermAdmin`)

- **Manage webhooks:** `GET/POST/PUT/PATCH/DELETE /rest/onzokuWebhooks` (and `.view`) or RESTful `/api/admin/webhooks[/{id}]` (also supports `action=create|update|delete|test`).
- **Test delivery:** `POST /rest/onzokuWebhookTest` (and `.view`) or `POST /api/admin/webhooks/{id}/test` — sends a synchronous `webhook.test` payload to a saved webhook `id` or an ad-hoc `url`/`secret` and returns delivery diagnostics (`deliveryId`, `event`, `url`, `statusCode`, `attempts`, `success`, `durationMs`, `error`).

### Payload, HMAC-SHA256 Signing & Retries

Every webhook POSTs a JSON envelope:

```json
{
  "id": "<delivery-uuid>",
  "event": "scan.completed",
  "timestamp": "2026-01-01T00:00:00Z",
  "data": { ... }
}
```

- **Headers:** `User-Agent: Onzoku-Webhooks/1.0`, `X-Onzoku-Event: <event>`, `X-Onzoku-Delivery: <delivery-uuid>`, and — whenever a webhook `secret` is configured — `X-Onzoku-Signature: sha256=<hmac-sha256-hex>` computed over the raw request body. Secrets are write-only (the API returns `hasSecret: true/false`).
- **Async dispatcher & retries:** Deliveries run asynchronously through a bounded dispatcher (`256`-item queue, `2` workers, `10s` per-request timeout, up to `3` attempts with exponential backoff starting at `500ms`). HTTP `5xx` and `429` responses are retried; other `4xx` responses are terminal.
- **SSRF protection:** Outbound webhook targets resolving to private/RFC 1918, loopback, or link-local IP ranges are blocked by default. Set `ONZOKU_WEBHOOKS_ALLOW_PRIVATE=true` (or `webhooks.allowPrivate: true` in `config.json`) on trusted LANs where webhook receivers live on private IPs.

---

## ListenBrainz Scrobbling, Top Songs & Recommendations

ListenBrainz integration is **per-user** — every authenticated user can link their own ListenBrainz token without admin privileges:

- `GET /rest/onzoku/integrations` — View integration status for the current user and server.
- `POST /rest/onzoku/integrations/listenBrainz/link` — Link your personal ListenBrainz user token (encrypted at rest with AES-GCM).
- `POST /rest/onzoku/integrations/listenBrainz/unlink` — Remove your linked token.
- `POST /rest/onzoku/integrations/listenBrainz/sync` — Manually trigger play history synchronization.
- `GET /rest/onzokuExportScrobbles` (`/api/scrobbles/export`) — Export your personal scrobble history as `format=json` or `format=csv`.
- `POST /rest/onzokuImportScrobbles` (`/api/scrobbles/import`) — Import personal scrobbles (JSON or CSV, up to 16 MiB).

### Multi-Target ListenBrainz-Compatible Scrobbling

In addition to your primary ListenBrainz account, each user can configure **multiple ListenBrainz-compatible scrobble targets** (such as **Maloja**, **Koito**, or self-hosted **ListenBrainz** instances) so plays are fanned out to every enabled target:

- `GET/POST/PUT/PATCH/DELETE /rest/onzoku/integrations/scrobbleTargets` (and `/rest/onzoku/integrations/scrobbleTargets/{id}[/test]`) — Manage per-user ListenBrainz-compatible target URLs and tokens (encrypted at rest with AES-GCM) and test connectivity synchronously.
- Uses the same SSRF protections as other outbound integrations.

### Artist Top Songs (`getTopSongs.view`) with MusicBrainz + ListenBrainz

When a client queries `getTopSongs.view` for an artist (`id` or `artist`), Onzoku ranks tracks as follows:

1. **Global ListenBrainz popularity (when MusicBrainz Artist ID is present):** Queries ListenBrainz `/1/popularity/top-recordings-for-artist/<artistMBID>` (cached in memory for **6 hours**, max 2,048 entries, `5s` timeout) and matches returned recordings against the caller's accessible local tracks by **MusicBrainz Recording ID first**, then normalized track title fallback, preserving global ListenBrainz popularity order.
2. **Local fallback & discography backfill:** If the artist has no MusicBrainz Artist ID, ListenBrainz returns an error or empty set, or no local tracks match, Onzoku automatically falls back to **local play counts** and backfills remaining slots with unplayed tracks in **album order** — up to `count` (max **5,000 tracks**).

### ListenBrainz Labs Similar Recordings & Artists

Onzoku also queries **ListenBrainz Labs** (`https://labs.api.listenbrainz.org` `similar-recordings/json` and `similar-artists/json`, cached for 6 hours, `5s` timeout) to corroborate and boost track similarity recommendations in `getSimilarSongs.view` / `getSimilarSongs2.view` alongside Sonic embeddings and metadata scoring.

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
