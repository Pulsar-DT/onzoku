# Libraries, Permissions & Users

Onzoku is designed for multi-user households and shared servers with clear isolation between **per-user** features, **per-library** features, and **server administrator (`PermAdmin`)** controls.

---

## Multi-Library Architecture

Onzoku supports multiple independent music libraries (exposed as Subsonic `musicFolders`):

- **Bootstrap libraries:** Seeded on startup from `ONZOKU_LIBRARIES` (comma-separated paths) or `libraries` in `config.json`.
- **Admin management:** Administrators can add, rename, inspect, and remove libraries live via **Settings → Server admin → Libraries** (`/rest/onzoku/library`).
- **Per-user access control:** Each user is granted access to specific library IDs (`user_library_access`). All browsing, search, stats, playlists, sonic similarity, MusicBrainz enrichment, and tagging operations are scoped to the caller's accessible libraries.
- **Per-user Upload Libraries:** Users can optionally have a dedicated owned upload library (`library.user_id != ''`). Via `/rest/onzoku/uploadLibrary` (`status`, `share`, `unshare`), a user can toggle whether their upload library is private or shared globally with other users on the server. Owned libraries are preserved on `updateUser`, removed on `deleteUser`, and automatically granted to newly created users when shared globally.

---

## Permission Boundaries

### Subsonic Role Flags

Every user account carries standard OpenSubsonic role flags checked by route middleware (`internal/subsonic/permissions.go`):

| Permission | User Role Field | Governs |
|---|---|---|
| `PermNone` | *(any authenticated user)* | Browsing, search, lyrics, cover art, starring, scrobbling, bookmarks, play queue, sessions, personal settings, and library-scoped tools. |
| `PermAdmin` | `AdminRole` | Server settings, user management, invites/resets, library CRUD, transcode profile edits, logs, Python venv installation, internet radio CRUD. |
| `PermSettings` | `SettingsRole` | Password changes via `changePassword.view`. |
| `PermStream` | `StreamRole` | Audio streaming (`stream.view`, `getTranscodeDecision.view`, `getTranscodeStream.view`, `hls.m3u8`). |
| `PermDownload` | `DownloadRole` | Raw file downloads (`download.view`). |
| `PermUpload` | `UploadRole` | Uploading audio files, folders, and archives (`upload.view`). |
| `PermPlaylist` | `PlaylistRole` | Standard playlists and Smart / Dynamic Playlists (`/rest/onzoku/smartPlaylist`). |
| `PermShare` | `ShareRole` | Creating, updating, and deleting Public Shares (`createShare.view`, etc.). |
| `PermPodcast` | `PodcastRole` | Adding/refreshing/downloading/deleting podcast channels and episodes. |
| `PermJukebox` | `JukeboxRole` | Controlling the `mpv`-backed server jukebox (`jukeboxControl.view`). |
| `PermComment` | `CommentRole` | Server chat messages (`addChatMessage.view`, `getChatMessages.view`). |
| `PermCoverArt` | `CoverArtRole` | Cover art role flag. |
| `PermVideoConversion` | `VideoConversionRole` | Video conversion role flag. |

### Per-User & Per-Library vs. `PermAdmin`

Onzoku intentionally avoids requiring `PermAdmin` for personal workflows or library-scoped curation:

- **Per-User Scoped (any authenticated user, isolated to caller's account):**
  - **Personal API keys:** Create, list, revoke, and delete your own API keys (`/rest/onzoku/apiKey`). Admins can list or manage keys across all users.
  - **Synced preferences:** `GET/PUT /rest/onzoku/user/preferences`.
  - **Self-service account updates:** Rename your username (`newUsername`), update password, or change email (`/rest/onzoku/user/account`).
  - **Discord Gateway Presence & QR login:** `/rest/onzoku/user/discord-presence`, `/rest/onzoku/discordPresence/*`.
  - **Lyrics provider rankings:** `/rest/getLyricProviders` and `/rest/setLyricProviders` (including `lrc.red` AI-lyrics opt-in/out).
  - **ListenBrainz integration:** Link/unlink token and trigger personal play history sync (`/rest/onzoku/integrations/listenBrainz/*`).
- **Per-Library Scoped (any authenticated user, authorized against caller's accessible libraries):**
  - **Library scanning:** Trigger scans on accessible libraries via `/rest/onzoku/scan` (while standard `startScan.view` remains `PermAdmin`).
  - **Tagging queue & Beets re-tagging:** `/rest/onzoku/tagger/{status,queue,identify,apply,skip,delete}` and `/rest/onzoku/tagger/enqueue-library`.
  - **Direct existing-library tag editing:** `/rest/onzoku/tags/{song,album,artist}`.
  - **Sonic analysis:** Check status and run analysis for accessible libraries (`/rest/onzoku/sonic/{status,analyze}`).
  - **MusicBrainz enrichment:** Trigger artist/album enrichment with live progress scoped to accessible libraries (`/rest/onzoku/integrations/musicBrainz/{artistInfo,albumInfo}`).
- **Server Admin Only (`PermAdmin`):**
  - Server-wide runtime configuration (`/rest/onzoku/settings`, `/rest/onzoku/server`), server logs (`/rest/onzoku/logs*`), and library root CRUD (`/rest/onzoku/library`).
  - User creation, deletion, role assignment, and one-time **invite / password-reset links** (`/rest/onzoku/admin/users/invite`, `/rest/onzoku/admin/users/reset-link`).
  - Transcode profile mutations (all users can read profiles; only admins can create/update/delete) and transcode cache stats/clearing.
  - Backend Python venv installation, uninstallation, and global config for Beets (`/rest/onzoku/tagger/{install,uninstall,config,previewPath}`) and the Sonic Analyzer (`/rest/onzoku/sonic/{install,uninstall,config,stop}`).

---

## Personal API Keys & Authentication

Onzoku supports standard OpenSubsonic authentication methods:

1. **Salted MD5 token (`u` + `t` + `s`)** — Standard Subsonic 1.13+ authentication.
2. **OpenSubsonic API Key (`apiKeyAuthentication` v1)** — Pass `apiKey=<key>` in query/form parameters without exposing your account password.
3. **Plaintext / hex-encoded password (`u` + `p`)** — Supported for legacy clients (always use HTTPS).

Users can manage their own API keys in Kikite or via `/rest/onzoku/apiKey?action=create|list|revoke|delete`. Keys can have an optional expiration timestamp and are hashed before storage.

### User Invites & Password Reset Links

Administrators can generate one-time onboarding and recovery links:
- **Invite link:** `/rest/onzoku/admin/users/invite` → serves `/invite/<token>` where the invited user chooses their username and password.
- **Reset link:** `/rest/onzoku/admin/users/reset-link` → allows an existing user to set a new password without admin-chosen plaintext passwords.

---

## Library Scanning, Multi-Artist Formatting & Metadata

### Scanning & Real-Time Watching

- **Multi-worker batched scanning:** Tunable via `ONZOKU_SCAN_WORKERS` and `ONZOKU_SCAN_BATCH`.
- **Periodic scanning:** Enable with `ONZOKU_SCAN_INTERVAL` (seconds) or live `scanInterval` (e.g. `1h`, `6h`).
- **Real-time watcher:** Enable `ONZOKU_WATCH=true` (or live `watchEnabled`) to monitor library directories via cross-platform `fsnotify` with a configurable debounce window (`ONZOKU_WATCH_DEBOUNCE`, default `5s`).
- **EBU R128 ReplayGain:** When `ONZOKU_COMPUTE_REPLAYGAIN=true` (default), Onzoku automatically computes track loudness via FFmpeg when ReplayGain tags are missing.

### Multi-Artist `"; "` Formatting

Onzoku preserves multiple artists on tracks and albums. Across the Beets tagger helper, path templates, and direct tag editing, multi-artist values are formatted consistently with **`"; "`** separation so both multi-valued tags and single-string display clients parse collaborators cleanly.

### Absolute `artistImageUrl` Resolution

Across all artist, search, and starred OpenSubsonic endpoints — `getArtists`, `getArtist`, `getArtistInfo`, `getArtistInfo2` (including `similarArtist`), `search`, `search2`, `search3`, `getStarred`, and `getStarred2` — Onzoku always resolves `artistImageUrl` to a **full absolute `http(s)://...` URL** (preserving external URLs when present, and resolving server-hosted cover art against `PublicURL` or reverse-proxy headers).
