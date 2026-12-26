# Getting Started

This guide covers deploying **Onzoku** with Docker Compose (PostgreSQL or SQLite), building a native binary from source, completing first-run admin setup, using the embedded Kikite Web App, and placing Onzoku behind a reverse proxy.

---

## Option 1: Docker Compose — PostgreSQL (Recommended)

Multi-arch images (`linux/amd64` and `linux/arm64`) are published to `ghcr.io/pulsar-dt/onzoku:latest`. The runtime image includes:

- Static Onzoku Go binary with SQLite FTS5 (`trigram`) and **embedded Kikite Web SPA** (`v0.0.93`, served with smart caching and pre-compressed `.br`/`.gz` sidecars, automatically synced and rebuilt via CI `kikite-web-updated` dispatch whenever Kikite Web releases)
- Native pre-built Linux release binaries are also published for both **`linux-amd64`** (`onzoku-linux-amd64`) and **`linux-arm64`** (`onzoku-linux-arm64`), verified by push/PR CI
- Built-in Docker **`HEALTHCHECK`** probing `/healthz` for automatic container health status
- `ffmpeg` and `ffprobe` (transcoding, HLS adaptive streaming, EBU R128 ReplayGain, `.m4b` audiobook chapters, Sonic Analyzer)
- `mpv` (server jukebox mode)
- `python3`, `chromaprint` (`fpcalc`), and a pre-built **Beets + AcoustID venv** (`/opt/tagger-venv`, wired via `ONZOKU_TAGGER_PYTHON=/opt/tagger-venv/bin/python`)

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.postgres.example.yml
cp docker-compose.postgres.example.yml docker-compose.yml
```

Edit `docker-compose.yml` to set a strong `POSTGRES_PASSWORD`, matching `ONZOKU_DB_DSN`, and your host music directory:

```yaml
services:
  postgres:
    image: postgres:16-alpine
    restart: unless-stopped
    environment:
      POSTGRES_USER: onzoku
      POSTGRES_PASSWORD: change-me-in-production
      POSTGRES_DB: onzoku
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U onzoku -d onzoku"]
      interval: 5s
      timeout: 3s
      retries: 12

  onzoku:
    image: ghcr.io/pulsar-dt/onzoku:latest
    restart: unless-stopped
    depends_on:
      postgres:
        condition: service_healthy
    ports:
      - "4100:4100"
    environment:
      ONZOKU_DB_DSN: "postgres://onzoku:change-me-in-production@postgres:5432/onzoku?sslmode=disable"
      ONZOKU_LIBRARIES: /music
    volumes:
      - /path/to/your/music:/music
      - onzoku_data:/data

volumes:
  pgdata:
  onzoku_data:
```

Start the stack:

```bash
docker compose up -d
```

---

## Option 2: Docker Compose — SQLite (Single Container)

For smaller setups or single-container deployments, Onzoku supports **SQLite with WAL mode, FTS5, and 256 MiB mmap**:

```bash
curl -O https://raw.githubusercontent.com/Pulsar-DT/onzoku/main/docker-compose.sqlite.example.yml
cp docker-compose.sqlite.example.yml docker-compose.yml
```

```yaml
services:
  onzoku:
    image: ghcr.io/pulsar-dt/onzoku:latest
    restart: unless-stopped
    ports:
      - "4100:4100"
    environment:
      ONZOKU_DB: sqlite
      ONZOKU_LIBRARIES: /music
    volumes:
      - /path/to/your/music:/music
      - onzoku_data:/data

volumes:
  onzoku_data:
```

### Container Permissions & Mount Notes

- **Non-root user:** The container runs as `onzoku` (`UID 1000`, `GID 1000`). If you bind-mount a host directory to `/data` instead of a named volume, ensure ownership matches:
  ```bash
  mkdir -p ./onzoku_data && sudo chown -R 1000:1000 ./onzoku_data
  ```
  Alternatively, set `user: "${UID}:${GID}"` on the `onzoku` service.
- **Read-write vs. read-only `/music`:** Mount `/music` read-write if you want to use uploads, `.lrc` sidecar persistence, direct tag editing, or Beets library re-tagging. Append `:ro` if you only want read-only library scanning.

---

## Option 3: Build and Run from Source

### Prerequisites

- **Go 1.26+** with **CGO enabled** (`CGO_ENABLED=1`) and a C compiler (`gcc`) for SQLite FTS5
- **FFmpeg & `ffprobe`** on `PATH` (for transcoding, HLS streaming, ReplayGain, `.m4b` chapters, and Sonic Analyzer)
- Optional: `mpv` (jukebox), `python3` + `chromaprint` (`fpcalc`) for the Picard-style AcoustID + MusicBrainz tagger or Sonic Analyzer

### Build Headless Binary

```bash
git clone https://github.com/Pulsar-DT/onzoku.git
cd onzoku
make build
./dist/onzoku --data ./data
```

> **Important:** Always build with `-tags sqlite_fts5` (included automatically by `make build`).

### Build with Embedded Kikite Web App

If you have a local [Kikite](https://github.com/Pulsar-DT/kikite) checkout (default `KIKITE_DIR=../kikite`):

```bash
make build-full
./dist/onzoku --data ./data
```

Or embed a pre-built Kikite Web bundle manually:

```bash
cp -r /path/to/kikite/build/web/* internal/webclient/dist/
CGO_ENABLED=1 go build -tags "sqlite_fts5 embed_web" -o dist/onzoku ./cmd/main
```

Alternatively, point any headless Onzoku binary at a static web directory at runtime using `ONZOKU_WEB_DIR=/path/to/kikite/build/web`.

---

## First-Run Admin Setup & Embedded Kikite Web App

Onzoku does **not** ship with hardcoded default credentials. When starting against an empty database, Onzoku bootstraps the initial administrator account securely:

- **Explicit credentials (recommended for automation):** Set `ONZOKU_ADMIN_USER` (default `admin`) and `ONZOKU_ADMIN_PASSWORD` in your environment before first boot. Configured passwords are never printed to logs.
- **Automatic one-time random password:** If `ONZOKU_ADMIN_PASSWORD` is unset on first boot, Onzoku generates a **cryptographically random one-time password** and prints it once in the startup logs (e.g. `docker compose logs onzoku`).

Once Onzoku is running:

1. Open **`http://localhost:4100/`** in your browser to load the bundled **Kikite Web App** (which includes the built-in **Server Admin** panel — Onzoku has no separate `/admin/` HTML UI).
2. Sign in with your configured `ONZOKU_ADMIN_USER` / `ONZOKU_ADMIN_PASSWORD`, or with the one-time bootstrap password logged on first boot.
3. Change or rotate the password (and optionally rename the account) in **Settings → Server admin → Users** or self-service account settings.
4. Review **Settings → Server admin → Libraries** to verify your music folders and start an initial scan.
5. Configure live server settings (real-time watcher, scan interval, ReplayGain, uploads, federation, and public URL) in **Settings → Server admin → Settings**.

The OpenSubsonic API is available at `http://localhost:4100/rest/` for Kikite (Desktop, Mobile, TV, Car, Web) and third-party clients (Symfonium, Feishin, Tempo, Amperfy, etc.), supporting standard Subsonic auth, `Authorization: Bearer <apiKey>`, scoped personal API keys, and signed `HttpOnly` browser session cookies. For Android TV / Google TV / Fire TV clients, sign in effortlessly via **TV QR Device Pairing** (scan the QR code or enter the 6-character code in **Settings → Server & Account → Pair a TV / Device**).

---

## Reverse Proxy Setup

Running Onzoku behind a TLS-terminating reverse proxy (Caddy, Nginx, Traefik, etc.) is strongly recommended — especially for **Public Shares**, **Federated Listen-Along**, **TV QR pairing links**, **Discord "Join Listen-Along" buttons**, and **absolute `artistImageUrl` / `publicCover.view` URLs**.

### How Onzoku Resolves Its Public Base URL

Onzoku resolves its external URL in the following precedence order:

1. **Explicit `PublicURL`** (`ONZOKU_PUBLIC_URL`, `publicUrl` in `config.json`, or live `publicUrl` in **Server Admin → Settings**).
2. **Reverse-proxy headers** (`X-Forwarded-Proto` and `X-Forwarded-Host`) — **trusted only when the direct peer IP matches `ONZOKU_TRUSTED_PROXIES`** (validated against host injection). Requests from untrusted peers ignore spoofed `X-Forwarded-*` headers.
3. **Request `Host` header** (with scheme derived from TLS).

When `ONZOKU_TRUSTED_PROXIES` is configured (e.g. `127.0.0.1,172.16.0.0/12`), Onzoku also caches the **observed public base URL** from incoming proxied requests whenever the URL is publicly reachable, so background tasks such as server-side Discord Rich Presence sync can generate valid public `https://` links automatically. Setting `ONZOKU_PUBLIC_URL` (or live `publicUrl`) is still recommended for deterministic links.

> **Proxy SSO / Forward Auth:** If your reverse proxy authenticates users via Authelia, Authentik, or Pomerium, you can enable trusted header authentication via `ONZOKU_PROXY_AUTH_ENABLED=true` (requires `ONZOKU_TRUSTED_PROXIES`; see [Configuration & Environment](configuration-and-environment.md)).

### Caddy Example

Caddy automatically sets `X-Forwarded-Proto` and `X-Forwarded-Host` and streams SSE/audio responses without buffering:

```caddy
music.example.com {
    reverse_proxy 127.0.0.1:4100
}
```

### Nginx Example

Disable proxy buffering for Server-Sent Events (`/rest/onzoku/events`, `/rest/onzoku/sessions/events`, `/rest/onzoku/sessions/guest/events`) and allow large uploads:

```nginx
server {
    listen 443 ssl http2;
    server_name music.example.com;

    # Match or exceed ONZOKU_UPLOAD_MAX_MB (default 500M)
    client_max_body_size 512m;

    location / {
        proxy_pass http://127.0.0.1:4100;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;

        # Required for Listen-Along SSE streams and chunked transcoding
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
    }
}
```

---

## Next Steps

- [Configuration & Environment](configuration-and-environment.md) — Tune databases, caches, transcoding, and environment variables.
- [Libraries, Permissions & Users](libraries-permissions-and-users.md) — Add libraries, invite users, and manage permissions.
- [Listen-Along & Federation](listen-along-and-federation.md) — Enable shared and cross-server listening sessions.
