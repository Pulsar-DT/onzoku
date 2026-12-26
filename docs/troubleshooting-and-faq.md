# Troubleshooting & FAQ

---

## Reverse Proxy, SSE & Networking

### Listen-Along or real-time event updates stall behind Nginx / reverse proxies
Onzoku uses long-lived **Server-Sent Events (SSE)** on `/rest/onzoku/events` (unified per-user events with `Last-Event-ID` replay), `/rest/onzoku/sessions/events`, and `/rest/onzoku/sessions/guest/events`. Onzoku automatically sends `Cache-Control: no-cache, no-transform`, `Content-Encoding: identity`, and `X-Accel-Buffering: no`, but if your reverse proxy buffers responses or uses a short read timeout, events can still stall:
- In **Nginx**, set `proxy_buffering off;`, `proxy_cache off;`, `proxy_http_version 1.1;`, and `proxy_read_timeout 3600s;`.
- In **Caddy**, streaming works out of the box with `reverse_proxy`.
- If you use **Cloudflare** or another CDN proxy in front of Onzoku, ensure long-lived HTTP streams and large upload bodies aren't terminated at 100s / 100 MB limits.

### Share links, `artistImageUrl`, proxy SSO, or rate-limit IPs behind a reverse proxy
Set `ONZOKU_PUBLIC_URL=https://music.example.com` (or configure **Public URL** live in **Kikite → Settings → Server & Account → Server admin → Settings**).

Starting in `v0.0.49`, Onzoku trusts `X-Forwarded-Proto`, `X-Forwarded-Host`, `X-Forwarded-For`, `X-Real-IP`, and reverse-proxy auth headers (`ONZOKU_PROXY_AUTH_HEADER`) **only** when the direct peer IP matches **`ONZOKU_TRUSTED_PROXIES`** (comma-separated IPs or CIDRs, e.g. `127.0.0.1,10.0.0.0/8,172.16.0.0/12`). Always configure `ONZOKU_TRUSTED_PROXIES` when running behind a reverse proxy so client IPs, observed public URLs, and optional proxy SSO work securely.

### Health checks and Prometheus monitoring
Onzoku exposes unauthenticated operational endpoints for orchestrators and monitoring stacks:
- `GET /healthz` — Liveness probe (`200 OK`)
- `GET /readyz` — Readiness probe (pings both write and read DB pools; returns `503` during shutdown or DB errors)
- `GET /metrics` — Prometheus text metrics (`text/plain; version=0.0.4`) covering active streams, transcode cache, library counts, scanner, Sonic analyzer, `CorpusCache`, Otter in-memory caches (`auth`/`metadata`/`images`), HTTP request counters & latency histograms, DB write/read connection pools, and `onzoku_scrobble_outbox_pending`

### Large file or archive uploads fail with HTTP 413
Check both:
1. Your reverse proxy body limit (e.g. Nginx `client_max_body_size 512m;`).
2. Onzoku's `ONZOKU_UPLOAD_MAX_MB` (default `500`) and `ONZOKU_UPLOAD_MAX_UNPACKED_MB` (default `4096`).

---

## FFmpeg & Transcoding Diagnostics

### Transcoding, `.m4b` chapters, or ReplayGain fails with "executable file not found"
Onzoku requires `ffmpeg` (and `ffprobe` for `.m4b` embedded audiobook chapters) on `PATH` (or configured via `ONZOKU_FFMPEG_PATH`). The official Docker image includes both `ffmpeg` and `ffprobe`; for native binaries, install FFmpeg via your OS package manager and verify `ffmpeg -version && ffprobe -version`.

### MP4 / AAC transcodes stutter or fail on certain players
Ensure you are running a current Onzoku release (`v0.0.38`+). Onzoku passes `-movflags frag_keyframe+empty_moov+default_base_moof -frag_duration 1000000` for audio-only MP4/AAC streams so FFmpeg emits ~1-second fragments for smooth linear playback. If you upgraded from an older version, open **Kikite → Settings → Server & Account → Server admin → Transcoding** and click **Clear Cache** (backed by `/rest/onzoku/transcodeClear`).

### Disk usage grows in `<data>/transcode`
Transcode cache size (including HLS adaptive segment directories under `<data>/transcode/hls/`) is capped by `ONZOKU_TRANS_CACHE_SIZE` (default `1024` MB) and automatically evicted via LRU. Lower the value if you are disk-constrained, or inspect file count/size and clear the cache on demand directly in **Kikite → Server admin → Transcoding** (`/rest/onzoku/transcodeStats` & `/rest/onzoku/transcodeClear`).

---

## Permissions & Library Access

### Docker container exits with "permission denied" on `/data`
The official container runs as non-root `onzoku` (`1000:1000`). If you bind-mount a host directory to `/data`:
```bash
mkdir -p ./onzoku_data && sudo chown -R 1000:1000 ./onzoku_data
```
Or set `user: "${UID}:${GID}"` in `docker-compose.yml`.

### Uploads, `.lrc` sidecar saves, or tag editing fail with read-only filesystem errors
Check your Docker volume mount for `/music`. Remove `:ro` if you want Onzoku to write uploads, `.lrc` sidecars, direct tag edits (`/rest/onzoku/tags/*`), or Beets library re-tagging.

### A non-admin user gets "Forbidden" on a feature
- Verify the user has access to the target library in **Server Admin → Users**.
- Verify required Subsonic role flags (`UploadRole` for uploads, `PlaylistRole` for playlists/smart playlists, `ShareRole` for public shares, `StreamRole` for streaming, `DownloadRole` for raw downloads).
- Remember that server-wide settings, user creation, transcode profile mutations, and Python venv installation remain `PermAdmin`-only, whereas API keys, preferences, Discord presence, ListenBrainz, lyrics rankings, and per-library tagging/sonic/MusicBrainz tools are available to standard users.

---

## Federation & Guest Sessions

### Cross-server Federated Listen-Along says federation is disabled
Federation is opt-in. Enable `ONZOKU_FEDERATION=true` or toggle **Federation** live in **Kikite → Settings → Server admin → Settings**. Both servers must be reachable over HTTPS (or have `ONZOKU_FEDERATION_ALLOW_PRIVATE=true` on a trusted private LAN).

### Federated tracks fail to load on a LAN / private network
By default, Onzoku blocks outbound peer requests to private/RFC 1918 and loopback IP addresses for SSRF protection. If all federated servers are on a trusted private network (e.g. Tailscale or home LAN), set `ONZOKU_FEDERATION_ALLOW_PRIVATE=true` (or enable it in **Server Admin → Settings**).

### `GET /session/<CODE>` always renders even for an expired or typo'd code
This is intentional. The URI handoff page never queries the database or active sessions so unauthenticated visitors cannot probe whether a session code exists, who is hosting, or what track is playing. Validation happens only when Kikite connects to the session endpoint.

### Outbound webhooks fail when targeting a local / LAN service
For SSRF protection, Onzoku blocks outbound webhook deliveries to private/RFC 1918, loopback, and link-local IP addresses by default. If your webhook receiver runs on a trusted private network (e.g. Home Assistant, n8n, or a LAN container), set `ONZOKU_WEBHOOKS_ALLOW_PRIVATE=true` (or `webhooks.allowPrivate: true` in `config.json`) and verify delivery with `POST /rest/onzokuWebhookTest`.

---

## Backups, Health Audits & Recovery

### What should I back up?
1. **Verified Backup Bundle (SQLite — recommended):** Call `POST /rest/onzoku/admin/backup/bundle` (or `POST /api/admin/backup/bundle`) as an admin (`PermAdmin`) to download a master-key-aware `.tar.gz` archive containing the `VACUUM INTO` SQLite snapshot, runtime settings, and `manifest.json` SHA-256 checksums. Verify or restore it offline with:
   ```bash
   onzoku restore onzoku-backup.tar.gz --verify-only
   onzoku restore onzoku-backup.tar.gz --data-dir ./data
   ```
2. **Raw Database Snapshot:**
   - **PostgreSQL:** `pg_dump -U onzoku onzoku > onzoku.sql`
   - **SQLite (Hot Backup):** Call `POST /rest/onzokuAdminBackup` (or `POST /api/admin/backup`) as an admin (`PermAdmin`) to stream a consistent `VACUUM INTO` `.db` snapshot without stopping the server. Note that SQLite deployments also automatically create pre-migration `VACUUM INTO` safety snapshots and run self-healing WAL/integrity maintenance.
3. **Master Key:** Back up `<data>/master.key` (or record your `ONZOKU_MASTER_KEY`). Without it, AES-GCM encrypted user passwords and Discord/ListenBrainz tokens cannot be decrypted after restoring to a new host.
4. **Runtime Settings:** Back up `<data>/server_settings.json` (and `config.json` if used).
5. **Music Files & Sidecars:** Your `/music` directory (including `.lrc` sidecars and `Uploads/`).

*(Caches in `<data>/transcode`, `<data>/covers`, and `<data>/lyrics` do not need to be backed up and will rebuild automatically.)*

### Auditing Library Health
Admins can inspect library quality at any time via `GET /rest/onzokuLibraryHealth` (or `GET /api/admin/libraryHealth`, `?limit=100`), which reports missing files on disk, duplicate track groups, tracks missing cover art, missing ReplayGain tags, missing Sonic embeddings, and incomplete essential metadata.

### Checking Server Logs & Request Tracing
- View live logs in **Kikite → Settings → Server admin → Logs** (`/rest/onzoku/logs`).
- Download full logs via `/rest/onzoku/logs/download` or inspect `<data>/logs/onzoku.log` (automatically rotated via `ONZOKU_LOG_MAX_SIZE_MB` / `ONZOKU_LOG_MAX_BACKUPS`; set `ONZOKU_LOG_FORMAT=json` for structured JSON logs).
- Correlate individual HTTP requests across proxies and server logs using the `X-Request-Id` or W3C `traceparent` header.
- Temporarily raise verbosity to `debug` live in **Server Admin → Settings** (no restart required).
