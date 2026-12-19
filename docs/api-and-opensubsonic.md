# API & OpenSubsonic

Onzoku implements the **OpenSubsonic 1.16.1** specification under `/rest/*` (every endpoint is registered both with and without the `.view` suffix) plus Onzoku-specific extensions under `/rest/onzoku/*`.

For detailed behavioral invariants across subsystems, see **[Domain Contracts](contracts.md)**.

---

## OpenSubsonic 1.16.1 Compliance

### Declared Extensions (`getOpenSubsonicExtensions.view`)

Onzoku reports the following extensions via `/rest/getOpenSubsonicExtensions.view`:

| Extension | Versions | Description |
|---|---|---|
| `apiKeyAuthentication` | `1` | Authenticate with personal API keys (`apiKey=<key>`). |
| `formPost` | `1` | `application/x-www-form-urlencoded` POST bodies for all `/rest/*` calls. |
| `getQuickPicks` | `1` | Personalized home screen quick picks. |
| `indexBasedQueue` | `1` | `getPlayQueueByIndex` / `savePlayQueueByIndex`. |
| `lyricsTrace` | `1` | Diagnostic trace of lyrics resolution steps. |
| `playbackReport` | `1` | Playback progress reporting (`reportPlayback.view`). |
| `sharedSessions` | `1` | Real-time Listen-Along sessions. |
| `federatedSessions` | `1` | Advertised when `ONZOKU_FEDERATION=true` (or live `federationEnabled`). |
| `songLyrics` | `1, 2` | Structured plain, line-synced, and word-synced lyrics (`getLyricsBySongId.view`). |
| `transcodeOffset` | `1` | Seek-offset transcoding support. |
| `transcoding` | `1` | `getTranscodeDecision.view` and `getTranscodeStream.view`. |
| `uploadLibrary` | `1` | Per-user upload library management. |
| `onzoku` | `1` | Server version + capability list (`apiKey`, `integrations`, `library`, `logs`, `scan`, `server`, `settings`, `sharedSessions`, `transcodeProfile`, `transcodeStats`, plus `federatedSessions` when enabled). |

### Notable OpenSubsonic Enhancements

- **`getTopSongs.view` up to 5,000 tracks:** Supports full artist discographies up to **5,000 tracks**, ordering played tracks first and backfilling unplayed tracks in album order.
- **Absolute `artistImageUrl`:** Always resolves to a full `http(s)://...` URL across `getArtists`, `getArtist`, `getArtistInfo`, `getArtistInfo2` (including `similarArtist`), `search`/`search2`/`search3`, and `getStarred`/`getStarred2`.
- **Smart Playlists, Live Preview & M3U8:** Dynamic rule-based playlists (including nested AND/OR rule groups) created via `/rest/onzoku/smartPlaylist` (and previewed via `/rest/onzoku/smartPlaylist/preview`) are seamlessly exposed through standard `getPlaylists.view` and `getPlaylist.view`, and playlists can be exported/imported via `.m3u8`.
- **Public Share & Cover endpoints:** `/share/<id>`, `/rest/getShare.view`, `/rest/shareStream.view`, `/rest/shareLyrics.view`, and `/rest/publicCover.view`.

---

## Custom `/rest/onzoku/*` Extension Overview

### Account, Preferences, Pairing & API Keys (Per-User)

- `/rest/onzoku/apiKey` — `action=create|list|revoke|delete` personal API keys (admins can view/manage all users).
- **TV / Device QR Pairing:**
  - `POST /rest/onzoku/devicePair/start` (unauthenticated, rate-limited `20/min`) — Starts a `10m` pairing session for `deviceName` (default `"Kikite TV"`) and returns `code` (`XXX-XXX`), `pollToken`, `expiresAt` (Unix ms), and `approveUrl` (`/pair/<CODE>`).
  - `GET /rest/onzoku/devicePair/poll` (unauthenticated, rate-limited `120/min`) — Polls `?pollToken=...`, returning `status: "pending" | "expired" | "approved"` (delivering `username`, `apiKey`, `label`, and `serverName` once before deleting the session).
  - `POST /rest/onzoku/devicePair/approve` (authenticated `PermNone`) — Approves a `code` (with optional `deviceName` label override) and mints a personal API key for the signed-in user.
  - `GET / HEAD /pair/{code}` — Privacy-preserving HTML landing page rendering `kikite://pair/<CODE>?server=...` and manual **Settings → Server & Account → Pair a TV / Device** instructions.
- `/rest/onzoku/user/account` — Self-service username rename (`newUsername`), password, and email updates.
- `/rest/onzoku/user/preferences` — Synced per-user client preferences.
- `/rest/onzoku/uploadLibrary` — `status|share|unshare` owned upload library visibility.
- `/rest/onzoku/stats` — Personal listening statistics (`7d`, `30d`, `90d`, `365d`, `all`).
- `/rest/onzoku/getQuickPicks` — Personalized quick picks.
- `/rest/onzoku/smartPlaylist` — Create, edit, and evaluate dynamic rule-based playlists (`PermPlaylist`).
- `/rest/onzoku/smartPlaylist/preview` — Evaluate draft smart playlist rules (including nested groups) and return `totalCount` + `sampleTracks` (`PermPlaylist`).
- `/rest/onzoku/playlist/export.m3u8` & `/rest/onzoku/playlist/import.m3u8` — Export standard or `smart:<id>` playlists as `.m3u8` and import M3U/M3U8 playlists in `replace` or `append` mode (`PermPlaylist`).

### Listen-Along, Guest & Federation Sessions

- **Authenticated sessions:** `/rest/onzoku/sessions`, `/rest/onzoku/sessions/{create,join,leave,command,events}`.
- **Temporary guests (unauthenticated, scoped by guest token):** `/rest/onzoku/sessions/guest/{join,leave,state,command,events,stream,track,coverArt,lyrics}`.
- **Federated peer-track routing (`X-Onzoku-Session-Token`):** `/rest/onzoku/sessions/peer/{track,stream,coverArt,lyrics}`.
- **URI handoff page:** `GET /session/<CODE>` (supports `?web=1` for Web App fallback).

### Discord Presence & Integrations

- **Discord Gateway Presence:** `/rest/onzoku/user/discord-presence` (alias `/rest/onzoku/discordPresence`), `/rest/onzoku/discordPresence/qr/{start,status,cancel}`.
- **Integrations & ListenBrainz:** `/rest/onzoku/integrations`, `/rest/onzoku/integrations/listenBrainz/{link,unlink,sync}`.
- **MusicBrainz enrichment (per-library):** `/rest/onzoku/integrations/musicBrainz/{artistInfo,albumInfo}`.

### Lyrics, Tagging, Beets & Sonic

- **Lyrics tools:** `/rest/getLyricProviders`, `/rest/setLyricProviders`, `/rest/onzoku/lyricsTrace`, `/rest/onzoku/lyrics/{raw,save,refetch}`.
- **Direct tag editor (per-library):** `/rest/onzoku/tags/{song,album,artist}`.
- **Beets tagger (per-library):** `/rest/onzoku/tagger/{status,queue,identify,apply,skip,delete,enqueue-library}`.
- **Beets admin (`PermAdmin`):** `/rest/onzoku/tagger/{install,uninstall,config,previewPath}`.
- **Sonic Analyzer (per-library):** `/rest/onzoku/sonic/{status,analyze}`.
- **Sonic admin (`PermAdmin`):** `/rest/onzoku/sonic/{install,uninstall,config,stop}`.

### Operational & Server Administration Endpoints

- `GET /healthz`, `GET /readyz`, `GET /metrics` — Unauthenticated liveness, DB read/write readiness, and Prometheus metrics endpoints.
- `/rest/onzoku/server` (`PermAdmin`) — Server health, version, and runtime info.
- `/rest/onzoku/settings` — Read/update live runtime settings (`server_settings.json`).
- `/rest/onzoku/library` — Manage music library roots.
- `/rest/onzoku/scan` — Trigger library scans (scoped to accessible libraries for non-admins).
- `/rest/onzoku/transcodeProfile` — Read profiles (any user) or create/update/delete profiles (`PermAdmin`).
- `/rest/onzoku/transcodeStats` & `/rest/onzoku/transcodeClear` — Inspect or purge transcode cache.
- `/rest/onzoku/logs` & `/rest/onzoku/logs/download` — View ring-buffer logs or download log file.
- `/rest/onzoku/admin/users/invite` & `/rest/onzoku/admin/users/reset-link` — One-time invite and password-reset tokens (consumed via `/invite/<token>` and `/rest/onzoku/invite/{info,accept}`).

---

## Conformance Suite

You can verify a running Onzoku instance against the OpenSubsonic conformance scripts in [`docs/conformance/`](conformance/):

```bash
ONZOKU_URL=http://localhost:4100 make conformance
```
