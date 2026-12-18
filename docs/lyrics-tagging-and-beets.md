# Lyrics, Tagging, Beets & Sonic Analysis

Onzoku combines multi-provider synced lyrics, direct library tag editing, visual MusicBrainz tagging powered by **Beets + Chromaprint**, and a multi-worker **Sonic Analyzer** for acoustic similarity.

---

## Multi-Provider Synced Lyrics

Onzoku implements OpenSubsonic `songLyrics` (`v1` and `v2`) alongside its own trace and editing endpoints (`/rest/onzoku/lyricsTrace`, `/rest/onzoku/lyrics/{raw,save,refetch}`).

### Supported Sources

1. **Local sidecars** next to the audio file (`.lrc`, `.lyricsfile.yaml`, `.ttml`).
2. **Embedded audio tags** (synced and unsynced lyrics).
3. **LRCLib** (`ONZOKU_LRCLIB_BASE` for custom mirrors).
4. **lrc.red** (`ONZOKU_LRARED_BASE`, ISRC-first lookup with `±2s` duration verification and per-user `lrared_allow_by_model` AI-lyrics opt-in/out).
5. **NetEase Cloud Music** (`ONZOKU_NETEASE_BASE`, supports word-synced `yrc` and line-synced `lrc`, stripping metadata/credit boilerplate).

### Per-User Priority Rankings

Provider rankings are stored **per authenticated user** via `/rest/getLyricProviders` and `/rest/setLyricProviders`. The default tiered walk prioritizes word-synced lyrics before line-synced and plain fallbacks:

```text
lrclib:word → lrc.red:word → netease:word → embedded:line → lrclib:line → lrc.red:line → netease:line → embedded:plain → lrclib:plain
```

### `.lrc` Sidecar Persistence & Provenance

- Local sidecars are served immediately without external network requests unless bypassed (`skipStored` or trace).
- When `enhanced=true` is requested and a local sidecar only contains line/plain lyrics, Onzoku checks word-sync providers while keeping the local sidecar as a guaranteed fallback.
- When an external provider returns lyrics, Onzoku saves them next to the track as a sidecar while **preserving external provider provenance** in the cached `.lrc` sidecar.
- Onzoku also maintains a disk cache in `<data>/lyrics/<sha256>.txt` (`30d` hit TTL, `6h` miss TTL) with provisional cache upgrade when a higher-priority word-sync hit is found.
- TTML multi-vocalist `<ttm:agent>` and `<span ttm:role="x-bg">` cues are mapped to `StructuredLyrics.Agents` and `CueLine` (`agentId`, `role: "bg"`).

For full invariants, see [Domain Contracts — Lyrics Resolution](contracts.md#1-lyrics-resolution--provider-rules).

---

## Uploads & Visual Beets Tagger

### Unified Uploads (`/rest/upload.view`)

Users with `PermUpload` can upload single files, multi-file batches, folder trees (preserving relative paths and `.jpg`/`.png`/`.webp`/`.lrc`/`.txt` sidecars), and archives (`.zip`, `.tar`, `.tar.gz`/`.tgz`, `.tar.bz2`/`.tbz2`).

- Re-uploading an existing track deduplicates by exact path → ISRC → MusicBrainz Recording/Track ID → `(directory, disc, trackNumber)` so track IDs, stats, and playlists stay intact.
- When Beets auto-tagging is enabled, uploaded audio files are staged and queued per batch (`30m` TTL) for visual identification before moving into the library.

### Visual Beets + Chromaprint Tagger

The official Docker image ships with `python3`, `chromaprint` (`fpcalc`), and a pre-built **Beets venv with the `musicbrainz` plugin** at `/opt/tagger-venv` (configured via `ONZOKU_TAGGER_PYTHON=/opt/tagger-venv/bin/python`). On bare-metal installs, an admin can install or manage the venv from **Kikite → Settings → Server admin → Tagger** (`/rest/onzoku/tagger/install`).

- **Admin-only setup:** `/rest/onzoku/tagger/{install,uninstall,config,previewPath}`.
- **Per-library user workflow:** Any authenticated user can inspect status, review their tagging queue, identify candidates via MusicBrainz/AcoustID, and apply/skip/delete items for libraries they can access (`/rest/onzoku/tagger/{status,queue,identify,apply,skip,delete}`).
- **Safe Existing-Library Re-Tagging (`/rest/onzoku/tagger/enqueue-library`):** Enqueue existing tracks or albums from an accessible library into the Beets tagger workflow without losing library associations. Multi-artist values in Beets helpers and path templates use `"; "` separation.

---

## Direct Existing-Library Tag Editing

For quick metadata fixes without running a full Beets import, any authenticated user with access to the target library can edit embedded tags directly in place:

| Endpoint | Scope | Editable Fields |
|---|---|---|
| `/rest/onzoku/tags/song` | Single track | `title`, `artist`, `artists`, `album`, `albumArtist`, `albumArtists`, `genre`, `year`, `track`, `trackTotal`, `disc`, `discTotal`, `comment`, `label` |
| `/rest/onzoku/tags/album` | All tracks in an album | `album`, `albumArtist`, `artist`, `genre`, `year`, `label`, `discTotal` |
| `/rest/onzoku/tags/artist` | Artist-level batch updates | Artist metadata across accessible library tracks |

Edits are written to the underlying audio files via `taglib` and re-indexed in the database automatically. Remember to mount `/music` read-write in Docker to enable in-place tag writes.

---

## Multi-Worker Sonic Analyzer

Onzoku's built-in **Sonic Analyzer** (`internal/sonic`) extracts **96-dimensional block-normalized MIR acoustic embeddings** (across 5 perceptual families: **Timbre**, **Spectral Texture & Contrast**, **Key-Invariant Harmony & Tonality**, **Rhythm/Tempo/Groove**, and **Dynamics & Energy Envelope**) along with mood, energy, brightness, and BPM estimates, storing them directly in SQLite or PostgreSQL keyed by `media_file_id` (surviving file moves).

Similarity and path queries operate over an **in-memory `CorpusCache`** (invalidated automatically when analysis completes) and apply:
- **Corpus-level Z-score standardization** across the user's accessible library corpus (activating for libraries with `>= 8` analyzed tracks).
- **CSLS (Cross-Domain Similarity Local Scaling)** hubness reduction so prolific "hub" tracks don't dominate recommendations.
- **MMR (Maximal Marginal Relevance)** diversity re-ranking to balance relevance with track/artist variety.

### Setup & Permissions

- **Admin installation & tuning (`PermAdmin`):** Install/uninstall the Python venv (`numpy` + `scipy`, using `ffmpeg` for decoding), configure worker concurrency, or stop an active run via `/rest/onzoku/sonic/{install,uninstall,config,stop}`.
- **Per-library analysis (any authenticated user):** View analysis progress and trigger analysis for accessible libraries via `/rest/onzoku/sonic/{status,analyze}`.

### Powered Endpoints

Once tracks are analyzed, Onzoku advertises sonic capabilities and powers:

- `/rest/getSonicSimilarTracks.view` — Acoustically similar tracks around an anchor song.
- `/rest/findSonicPath.view` — Smooth acoustic transition playlist between two tracks.
- `/rest/getSimilarSongs.view` / `getSimilarSongs2.view` — Enhanced with sonic similarity.
- `/rest/onzoku/getQuickPicks` — Sonic-informed Quick Picks on the home screen.
