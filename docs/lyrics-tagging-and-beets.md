# Lyrics, Tagging, Beets & Sonic Analysis

Onzoku combines multi-provider synced lyrics (with background prefetch), direct library tag editing, a **Picard-style AcoustID + MusicBrainz tagger** backed by **Beets + Chromaprint**, and a multi-worker **Sonic Analyzer** with track and artist-centroid acoustic similarity.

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

### Background Lyrics Prefetch (`PermAdmin`)

Administrators can run a rate-limited background worker to fetch and cache lyrics for library tracks that currently lack lyrics:

- `POST /rest/onzokuLyricsPrefetch` (or `/api/admin/lyricsPrefetch`) — Start a background prefetch job (`delayMs` default `500` ms, max `10000` ms; `concurrency` default `1`, max `4`; optional `limit`).
- `GET /rest/onzokuLyricsPrefetchStatus` (or `GET /rest/onzokuLyricsPrefetch` / `GET /api/admin/lyricsPrefetch`) — Inspect job state and progress counters.
- `DELETE /rest/onzokuLyricsPrefetch` (or `POST` with `action=cancel` / `DELETE /api/admin/lyricsPrefetch`) — Cancel an active prefetch run.

---

## Uploads & Picard-Style AcoustID + MusicBrainz Tagger

### Unified Uploads (`/rest/upload.view`)

Users with `PermUpload` can upload single files, multi-file batches, folder trees (preserving relative paths and `.jpg`/`.png`/`.webp`/`.lrc`/`.txt` sidecars), and archives (`.zip`, `.tar`, `.tar.gz`/`.tgz`, `.tar.bz2`/`.tbz2`).

- Re-uploading an existing track deduplicates by exact path → ISRC → MusicBrainz Recording/Track ID → `(directory, disc, trackNumber)` so track IDs, stats, and playlists stay intact.
- When auto-tagging is enabled, uploaded audio files are staged and clustered into album/release groups and loose singletons per batch (`30m` TTL) for visual review before moving into the library.

### Picard-Grade 3-Tier AcoustID + MusicBrainz Tagger

The official Docker image ships with `python3`, `chromaprint` (`fpcalc`), and a pre-built **Beets + AcoustID venv** at `/opt/tagger-venv` (configured via `ONZOKU_TAGGER_PYTHON=/opt/tagger-venv/bin/python`). On bare-metal installs, an admin can install or manage the venv from **Kikite → Settings → Server admin → Tagger** (`/rest/onzoku/tagger/install`).

#### Key Capabilities

- **Picard-style album clustering (`internal/tagger/cluster.go`):** Automatically groups uploaded or library-enqueued tracks into release clusters and loose singletons using embedded tags (`MBReleaseID`, album/albumArtist/compilation) alongside directory and filename heuristics (track number prefixes, CJK slashes, dash splits, and noise suffix stripping).
- **Picard-grade 3-tier matching engine:**
  - **Tier-1 exact identifiers:** Prioritizes embedded ISRC, barcode, and MusicBrainz IDs (Recording/Release/Release-Group MBIDs) before falling back to fuzzy scoring.
  - **Tier-2 & Tier-3 multi-token & acoustic discriminators:** Combines multi-token title/artist/album similarity with **`(Live)` / `(Remix)` / `(Instrumental)` qualifier separation**, **gross length contradiction** and **artist/album contradiction** discriminators, **`Album > EP > Single`** release-type preference, and **Various Artists / compilation / bootleg penalties**.
  - **40-recording AcoustID expansion & album-targeted MusicBrainz fallback:** Fingerprints tracks via `chromaprint` (`fpcalc`) and queries AcoustID (`useAcoustID`, expanding up to 40 recordings per lookup) combined with rate-limited MusicBrainz WS/2 (`1.05s` pacing), album-targeted MusicBrainz fallback queries, and Beets autotagger matching, filtering out low-confidence matches.
- **Interactive candidates & per-track diffs:** Every returned candidate includes `dataSource`, `album`, `artist`, `year`, `country`, `media`, `label`, `trackCount`, `confidence`, `distance`, `coverUrl`, and **per-track before/after diffs** (`sourcePath`, `before`, `after`, `destPath`, `distance`).
- **Interactive search, re-identify & split singles:**
  - `POST /rest/onzoku/tagger/reidentify` (also `/api/tagger/reidentify`) — Re-runs identification on a queue item, or passes `splitSingles: true` to split an album cluster into individual singleton queue items.
  - `POST /rest/onzoku/tagger/search` (also `/api/tagger/search`) — Searches MusicBrainz by `artist`, `album`, `title`, or `query`, or directly resolves a `releaseId` / `recordingId` (including full MusicBrainz release/recording URLs).
  - `POST /rest/onzoku/tagger/attach` (also `/api/tagger/attach`) — Attaches a chosen search candidate or direct MusicBrainz release/recording ID or URL to a queue item and selects it for review/apply.
- **Manual tag overrides on apply:** `POST /rest/onzoku/tagger/apply` accepts per-track `overrides[]` (`title`, `artist`/`artists`, `album`, `albumArtist`/`albumArtists`, `genre`, `year`, `track`/`trackTotal`, `disc`/`discTotal`, `mbRecordingId`, `mbReleaseId`) merged on top of the selected candidate, along with optional `organizeFiles`, `fetchArt`, and `pathTemplate`.
- **Safe existing-library enqueue (`/rest/onzoku/tagger/enqueue-library`):** Enqueue existing tracks (`songIds`), albums (`albumId`), or artists (`artistId`) from any accessible library into the interactive tagger queue without losing library associations. Multi-artist values in helpers and path templates use `"; "` separation.

#### Permissions

- **Admin-only setup (`PermAdmin`):** `/rest/onzoku/tagger/{install,uninstall,config,previewPath}`.
- **Per-library user workflow (`PermNone`):** `/rest/onzoku/tagger/{status,queue,identify,reidentify,search,attach,apply,skip,delete,enqueue-library}` scoped to libraries the caller can access.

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
- **Artist-level acoustic centroids:** `CorpusCache` aggregates per-artist embedding centroids so artist-similarity and artist-seeded song radio work directly from acoustic space even without external tags.

### Setup & Permissions

- **Admin installation & tuning (`PermAdmin`):** Install/uninstall the Python venv (`numpy` + `scipy`, using `ffmpeg` for decoding), toggle `enabled` / **`autoAnalyze`** (automatic post-scan sonic analysis), configure `workers`, or stop an active run via `/rest/onzoku/sonic/{install,uninstall,config,stop}`.
- **Per-library analysis (any authenticated user):** View analysis progress and trigger analysis (`libraryId`, optional `force`) for accessible libraries via `/rest/onzoku/sonic/{status,analyze}`.

### Powered Endpoints

When Sonic is enabled or at least one track has been analyzed (`analyzed > 0`), Onzoku advertises the **`sonicSimilarity` (v1)** OpenSubsonic extension in `getOpenSubsonicExtensions.view` and powers:

- `/rest/getSonicSimilarTracks.view` — Acoustically similar tracks around an anchor song (`id`, `count` default `10`, max `500`).
- `/rest/findSonicPath.view` — Smooth acoustic transition playlist between two tracks (`startSongId`, `endSongId`, `count` default `25`, max `100`).
- `GET/POST /rest/onzoku/sonic/radio` — **Acoustic Descriptor Radio** generating stations from named vibe presets (`chill`, `energetic`, `focus`, `workout`, `late-night`, `upbeat`, `melancholy`) and/or explicit acoustic descriptor ranges (energy, mood, brightness, BPM, etc.).
- `GET/POST /rest/onzoku/sonic/mix` — **Multi-Seed Centroid Sonic Mixes** blending multiple seed tracks/artists into a unified acoustic centroid with **Rocchio negative repulsion** (steering away from negative seeds) plus **recency** and **low-rating** negative feedback.
- `/rest/getSimilarSongs.view` / `getSimilarSongs2.view` — Track queries prioritize `CorpusCache` sonic neighbors corroborated by ListenBrainz Labs `similar-recordings` (with metadata/genre fallback); artist-ID queries blend the artist's own tracks with MMR-diversified artist-centroid sonic neighbors.
- `/rest/getArtistInfo.view` / `getArtistInfo2.view` — Populates `similarArtist` using artist acoustic centroids before stored MusicBrainz/metadata similar artists.
- `/rest/onzoku/getQuickPicks` — Sonic-informed Quick Picks on the home screen.
