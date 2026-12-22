# Listen-Along & Federation

Onzoku includes real-time **Shared Listen-Along Sessions** for synchronized playback across multiple devices, users on the same server, **temporary unauthenticated guests**, and **opt-in cross-server federated peers**.

---

## Shared Sessions (Same-Server)

Authenticated users can create and join synchronized listening rooms via `/rest/onzoku/sessions/*`:

- `GET /rest/onzoku/sessions` — List active sessions visible to the user.
- `POST /rest/onzoku/sessions/create` — Start a new session with a join code and host permissions.
- `POST /rest/onzoku/sessions/join` / `leave` — Join or leave an active session.
- `POST /rest/onzoku/sessions/command` — Send playback, queue, or session control commands (`play`, `pause`, `seek`, `queue`, etc.).
- `GET /rest/onzoku/sessions/events` — Real-time **Server-Sent Events (SSE)** stream delivering session state updates.

### Synchronized Playback, Monotonic `SeekRevision` & SSE Hardening

- **Adaptive RTT-measured scheduled playback (`startAtMs`):** Sessions coordinate start timestamps so listeners begin playback together with minimal drift.
- **Monotonic `SeekRevision` (explicit seeks, same-track restarts & loop sync):** `SharedSession` maintains a monotonically increasing `SeekRevision` counter (propagated across federated mirrors). It increments on explicit `seek` commands **and** whenever a `jump`, `next`, or `previous` command restarts the currently playing track at `0:00` — including jumping to the current index, `previous` at index `0`, and `next`/`previous` wrapping on a single-track queue with `repeatMode=all`. Clients reposition mid-song only when `SeekRevision` advances, eliminating jittery drift resyncs while ensuring same-track restarts and loop transitions stay synchronized across all peers. Metadata-only commands stay completely off the playback clock.
- **Accurate command attribution on in-place session updates:** Updating an existing session via `Create` sets `LastCommandDeviceID` to the initiating device so other connected devices never skip the update as an echo.
- **Proxy-hardened SSE streams:** Both `/rest/onzoku/sessions/events` and `/rest/onzoku/sessions/guest/events` send `Cache-Control: no-cache, no-transform`, `Content-Encoding: identity`, and `X-Accel-Buffering: no` so reverse proxies and CDNs do not buffer or gzip-transform real-time events.
- **Same-server cross-library fallback:** If two members of the same session have disjoint library permissions, Onzoku automatically allows active session members to resolve track metadata, audio streams, cover art, and lyrics for tracks queued by other members in that session.

---

## Temporary Guest Listen-Along

Hosts can allow listeners who do **not** have an account on the Onzoku server to join a session temporarily via a join link or code.

Unauthenticated guest endpoints live under `/rest/onzoku/sessions/guest/*`:

| Endpoint | Purpose |
|---|---|
| `/rest/onzoku/sessions/guest/join` | Join a shareable session with a join code and receive a scoped guest session token. |
| `/rest/onzoku/sessions/guest/events` | Real-time SSE event stream for the guest session. |
| `/rest/onzoku/sessions/guest/state` | Fetch current session snapshot. |
| `/rest/onzoku/sessions/guest/command` | Submit allowed commands (governed by host-configurable guest permissions). |
| `/rest/onzoku/sessions/guest/leave` | Leave the session and invalidate the guest token. |
| `/rest/onzoku/sessions/guest/stream` | Stream the currently queued/active session tracks. |
| `/rest/onzoku/sessions/guest/track` | Fetch track metadata for tracks in the session. |
| `/rest/onzoku/sessions/guest/coverArt` | Fetch cover art for session tracks. |
| `/rest/onzoku/sessions/guest/lyrics` | Fetch synced or plain lyrics for session tracks. |

Guests can only access tracks that belong to the active session they joined; they cannot browse the host's library or call general OpenSubsonic endpoints.

---

## Privacy-Preserving `GET /session/<CODE>` URI Handoff

When you share a Listen-Along link (or when Discord Rich Presence attaches a **"Join Listen-Along"** button), the URL points to:

```text
https://music.example.com/session/<CODE>
```

This handoff page (`internal/server/session_page_handlers.go`) is strictly **privacy-preserving**:

- **Zero DB or session probing:** It never queries `sharedSessions` or the database. Unauthenticated visitors cannot enumerate whether a join code is active, who is hosting, or what track is playing.
- **Immediate deep-link handoff:** Uses `<meta http-equiv="refresh" content="0;url=kikite://session/<CODE>?server=<url>">` to launch the native Kikite app automatically.
- **Action buttons & fallback:**
  - **Open in Kikite** (`kikite://session/<CODE>?server=<url>`)
  - **Open in Web App** (`/session/<CODE>?web=1`, shown when the embedded Kikite Web UI or `ONZOKU_WEB_DIR` is available)
  - **Manual details card** showing the Join Code and Server URL
  - **Download Kikite** callout linking to [Kikite Releases](https://github.com/Pulsar-DT/kikite/releases/latest)
- **Strict security & privacy headers:**
  - `Referrer-Policy: no-referrer`
  - `Cache-Control: no-store`
  - `X-Robots-Tag: noindex, nofollow`
  - `X-Frame-Options: SAMEORIGIN`
  - Strict `Content-Security-Policy`

---

## Cross-Server Federated Listen-Along

Federation is **opt-in**. Enable it via:
- Environment variable: `ONZOKU_FEDERATION=true`
- Or live in **Kikite → Settings → Server admin → Settings** (`federationEnabled`)

Optional federation tuning:
- `ONZOKU_FEDERATION_CACHE_MB` (default `500` MB): Disk cache cap for federated audio and cover art.
- `ONZOKU_FEDERATION_ALLOW_PRIVATE` (default `false`): Set `true` only on trusted private/LAN networks where federation peers resolve to RFC 1918 / loopback addresses.
- `ONZOKU_PUBLIC_URL` (or live `publicUrl`): Ensures peer servers and clients receive the correct reachable HTTPS URL (propagated live when updated).

### Federated Peer-Track Routing (`/rest/onzoku/sessions/peer/*`)

When users on different Onzoku servers listen together, guests can queue tracks from **their own** Onzoku server without those tracks resolving as `"Unknown Track"`. Onzoku handles this through dedicated peer-track endpoints:

- `/rest/onzoku/sessions/peer/track`
- `/rest/onzoku/sessions/peer/stream`
- `/rest/onzoku/sessions/peer/coverArt`
- `/rest/onzoku/sessions/peer/lyrics`

### Security & Routing Guarantees

1. **Session Token Authentication (`X-Onzoku-Session-Token`):** All peer-track requests must present a valid `X-Onzoku-Session-Token` header scoped to the active federated session.
2. **Per-Session Allowlists:** Each session maintains a strict allowlist of permitted peer servers and track IDs queued into that session. Requests for unqueued tracks or unauthorized peers are rejected.
3. **SSRF Protection:** Outbound peer URLs are validated against private, loopback, link-local, and metadata IP ranges (unless `ONZOKU_FEDERATION_ALLOW_PRIVATE=true` is explicitly enabled by an admin).
4. **Zero-Hop Local Short-Circuiting:** If a queued track resolves to the local server, Onzoku serves it directly from local storage without making a redundant HTTP round-trip to itself.
5. **Transitive Host Proxying:** When a federated guest queues a track hosted on their home server, the host server can transitively proxy track metadata, streams, cover art, and lyrics to other listeners (including temporary guests) while caching federated cover art locally.
6. **Local Prefetching & Federated Lyrics:** Clients prefetch upcoming federated tracks and resolve synced lyrics across peers seamlessly.
