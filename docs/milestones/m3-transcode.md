# M3 — Streaming & transcoding (spec slice)

Status: **locked** (2026-11-12). Normative design is §6 of
`docs/tech-spec.md` (locked 2026-11-01); this file records the M3 build
decisions where the spec leaves room, plus the conformance list.

## 1. Scope (from tech-spec §9/M3)

- Raw streaming: existing `serveFile` (Range kept).
- Transcode: FFmpeg external exec, `pipe:1`, correct Content-Type,
  Accept-Ranges, Range support, client-disconnect → process kill.
- Request resolution: `maxBitRate` (kbps) / `format`; effective
  (format, bitrate) never silently under/over-delivered vs params.
- Profiles: built-in set + admin custom profiles (§8.2, M7) +
  per-user / per-client overrides.
- `transcodeOffset` extension: `-ss <offset>` before `-i`.
- Transcode cache: disk LRU keyed (track id, mtime, profile), eviction
  by age, invalidated on re-parse.
- Concurrent transcodes bounded (default: workers); queue behind a busy
  profile.
- `getTranscodeDecision` endpoint (OpenSubsonic extension, POST +
  optional JSON ClientInfo).

## 2. Build decisions (spec gaps, decided 2026-11-12)

### 2.1 Profile storage + built-ins

`transcode_profile` table (SQLite migration 011; PG ddl.sql), seeded
idempotently with the built-ins:

| id        | format | bit_rate | note                    |
|-----------|--------|----------|-------------------------|
| opus-96   | opus   | 96       |                         |
| opus-128  | opus   | 128      |                         |
| opus-160  | opus   | 160      |                         |
| aac-96    | aac    | 96       |                         |
| aac-128   | aac    | 128      |                         |
| aac-160   | aac    | 160      |                         |
| mp3-128   | mp3    | 128      |                         |
| mp3-192   | mp3    | 192      |                         |
| mp3-320   | mp3    | 320      |                         |
| flac-copy | flac   | 0        | 0 = copy (lossless)     |
| ogg-128   | ogg    | 128      | vorbis; single built-in tier (spec's `format` list includes ogg) |

Admin custom profiles (§8.2, M7) insert `builtin=0` rows; `enabled=0`
disables without deleting.

### 2.2 Exact target, best-quality fallback

The client's (format, maxBitRate) is an **exact target, not a cap**:
`maxBitRate > 0` → re-encode at exactly that bitrate (the stored
profile row is used when format+bitrate matches, else a synthetic
profile with deterministic id `{format}-{kbps}` — stable sha256 cache
key). `maxBitRate == 0` or unset (Unlimited) → best quality: the
highest enabled tier of that format. There is no per-format "default
tier" snapping a selection down; what is picked is what is delivered.

### 2.3 Resolution (pure function, unit-tested)

Input: client `format` / `maxBitRate`, optional per-user/client pref,
source (native codec + effective kbps), enabled profiles.

1. `format=raw` (OpenSubsonic: disables transcoding) → raw.
2. Effective params: `format = client.format || pref.format`;
   `maxBitRate = client.maxBitRate || pref.bitRate` (explicit client
   params win over the pref; a pref applies when the client sent
   neither).
3. Both empty → raw.
4. `format` set:
   - native match (format == source codec): raw, unless
     `maxBitRate > 0` and source bitrate is above it → re-encode to
     exactly that bitrate (no pointless re-encode otherwise).
   - else `maxBitRate > 0` → transcode at exactly that bitrate in
     that format (stored profile row, else synthetic);
     `maxBitRate == 0`/unset → highest enabled tier of that format
     (best quality).
5. `maxBitRate` only:
   - native codec playable (opus/ogg/mp3/flac/aac) and source bitrate
     ≤ maxBitRate (unknown = playable) → raw;
   - else transcode: highest bit_rate ≤ maxBitRate across enabled
     lossy profiles, ties by opus > aac > mp3 > ogg; none under budget
     → the smallest tier (logged, still reported honestly).
6. `format` name not a known profile format → error 0 (generic),
   never guess.

The effective (format, bitrate) is what the response carries
(Content-Type / transcodeDecision) and what the decision log line
emits — requested vs effective, never silent.

### 2.4 Per-user / per-client overrides

`transcode_pref (user_id, client, format, bit_rate)` — `client` = the
`c` param value, `''` = any client. Match order: (user, exact client)
→ (user, ''). No global default. Written directly in 1.0 (admin API
lands in M7); the resolver treats them as implicit params per §2.3.2.

### 2.5 FFmpeg command

```
ffmpeg -hide_banner -nostdin -loglevel error -vn [-ss <off>] -i <src> <profile args> -f <container> pipe:1
```

| profile | args                          | container | content-type | suffix |
|---------|-------------------------------|-----------|--------------|--------|
| opus-N  | -c:a libopus -b:a Nk          | ogg       | audio/ogg    | .ogg   |
| aac-N   | -c:a aac -b:a Nk              | m4a       | audio/mp4    | .m4a   |
| mp3-N   | -c:a libmp3lame -b:a Nk       | mp3       | audio/mpeg   | .mp3   |
| ogg-N   | -c:a libvorbis -b:a Nk        | ogg       | audio/ogg    | .ogg   |
| flac    | -c:a copy (src flac) / -c:a flac | flac    | audio/flac   | .flac  |

`-ss` before `-i` (fast seek) whenever a seek applies (§2.7). No
channel/rate forcing — the source's is kept.

### 2.6 Source codec mapping (suffix → native codec)

flac→flac, ogg→ogg, opus→opus, m4a/aac→aac, mp3→mp3, wav/aiff→pcm,
ape→ape, wv→wv, dsf→dsf, alac→alac. Native-playable set per §6:
opus/ogg/mp3/flac/aac.

### 2.7 Range + timeOffset on transcoded streams

- `timeOffset` (seconds, `transcodeOffset` extension) → base seek.
- Range on a transcode: byte offset converted to a seek via the
  effective bitrate — `seekSec = timeOffset + rangeStart * 8 / (bitRate * 1000)`
  (flac copy / unknown bitrate → source effective bitrate). 206 with
  Content-Range computed from duration × effective bitrate.
- Raw: Range as-is (existing `serveFile`); `timeOffset` ignored.
- A seeked stream (Range or timeOffset > 0) is streamed live and not
  written to the cache — cache entries are always full encodes.

### 2.8 Transcode cache (disk LRU)

- Dir: `paths.transcode` (default `<data>/transcode`); budget
  `cache.transcode_mb` (default 1024).
- Entry name `t-<trackID>-<sha256(trackID\0mtime\0profileID)[:16]>.<suffix>`:
  the full key is (track id, mtime, profile) per §6; the trackID prefix
  makes re-parse invalidation a glob delete.
- Write path: non-seeked requests only — ffmpeg stdout is teed to the
  client and a `.tmp` entry; rename on clean exit, unlink on
  disconnect/error (partial encodes never served).
- Read path: plain file serve (native Range); access touches the entry
  (LRU by age).
- Eviction: after each finalize, drop oldest-accessed entries until the
  dir is under budget.
- Invalidation: the scanner calls `OnTrackParsed(trackID)` after every
  committed add/reparse batch → all `t-<trackID>-*` entries deleted
  (covers re-parses that changed size but not mtime).

### 2.9 Concurrency

- Global encode semaphore, default CPU count (`ONZOKU_TRANSCODE_WORKERS`);
  file-serving never holds it.
- Per-key singleflight for non-seeked encodes: a second request for the
  same (track, profile) waits behind the in-flight encode ("queue
  behind a busy profile"), then serves the cache. Waiting follows the
  request context — a disconnect abandons the wait, not the encode.

### 2.10 Disconnect

Request context done → SIGKILL the ffmpeg process (2 s `WaitDelay`
backstop), unlink the tmp entry, abort the tee.

### 2.11 getTranscodeDecision

Route registered (`/rest/getTranscodeDecision.view`), POST per the
OpenSubsonic doc; optional JSON ClientInfo body (`name`,
`maxAudioBitrate` bps, `maxTranscodingAudioBitrate` bps,
`directPlayProfiles[]`, `transcodingProfiles[]`, `codecProfiles[]`):

- `canDirectPlay`: source container/codec in `directPlayProfiles`
  (protocol http) and within `maxAudioBitrate` + `codecProfiles`
  audioBitrate limits.
- `canTranscode`: `transcodingProfiles` non-empty and ffmpeg available;
  target tier from `maxTranscodingAudioBitrate` → §2.3 tier pick.
- No body / unknown client → classic params (`maxBitRate`/`format`)
  through the same resolver.
- `sourceStream` / `transcodeStream` populated from the parsed source
  / selected profile (bitrates in bps per the OpenSubsonic example).

### 2.12 Wiring + advertisement

- `stream.view` and `download.view` both run the resolver (Subsonic
  clients send `maxBitRate`/`format` on both); download's
  Content-Disposition uses the delivered suffix.
- `getOpenSubsonicExtensions` advertises `transcodeOffset` v1.
- ffmpeg path: `server.ffmpeg_path` / `ONZOKU_FFMPEG_PATH` (default
  "ffmpeg"); missing binary → transcode requests error 0 with a logged
  reason (raw still works).

### 2.13 Estimated Content-Length (`estimateContentLength`, delta v1.46)

A full transcode on a cache miss is a live encode — the real byte size
is only known when ffmpeg exits. Default: chunked, no Content-Length,
which makes browser media pipelines buffer conservatively (the
`buffered` region hugs the playhead). When the client sends
`estimateContentLength=true` (OpenSubsonic 1.8.0+), the server declares
an **estimated Content-Length** on the full stream instead, so the
pipeline treats the resource as a known-length, range-able stream and
prefetches. The encode runs far faster than realtime, so the whole track
is buffered within seconds and the client's buffer indicator reaches the
end of the track — dinoSonic parity without pre-encoding. dino-desktop
sends the param on transcode stream requests.

The estimate is an **upper bound**: it must never be *shorter* than the
real body — a declared length below the real size makes the client
consider the stream complete and stop reading (truncated tail,
in-flight cache write lost). Declared-longer is harmless: the server
closes at EOF and the media pipeline accepts the mismatch. VBR encoders
overshoot their nominal target, so the estimate is scaled per format
with measured overshoots from synthetic sine
(`estimateSizeScale`, `transcode_stream.go`):

| format       | scale | basis                                   |
|--------------|-------|-----------------------------------------|
| mp3          | 1.02  | libmp3lame CBR hits the target          |
| aac          | 1.10  | measured overshoot                      |
| ogg          | 1.15  | measured overshoot                      |
| opus         | 1.25  | worst case: 96 k target → 117 k (+22%)  |
| flac / other | 1.15  | conservative default                    |

`estimate = duration × effectiveKbps × 125 × scale`. Range semantics
(§2.7): `bytes=0-…` is a no-op range by design (start == 0 → 200 full
stream); a real seek `bytes=N-…` → 206 re-encode. The byte→time
conversion must invert the client's time→byte map, so when the estimate
is active it uses the same scaled rate: `t = N × 8 / (kbps × 1000 ×
scale)`. 206 variants: closed range → Content-Range + exact
Content-Length (the LimitReader caps the body at the declared slice);
open-ended → Content-Range only, chunked body, read to EOF; range
at/past the declared total → 416 with `Content-Range: bytes */total`
(RFC 7233 §4.1).

Fixed 2026-11-29 (live repro, 138.2 s flac → opus 320): mapping at the
nominal rate landed scale× too late (25% for opus) and past the end for
end-of-track seeks — ffmpeg clamps `-ss` past EOF to the final ~80 ms
frame and emits ~3 KB even when the declared remainder is one byte, so
net/http aborted the connection (`wrote more than the declared
Content-Length`) and the client retried the same seek every ~330 ms in
an infinite loop. Chunked open-ended 206 + scaled mapping + the 416
guard remove all three failure modes.

Verified live (334.4 s flac → opus 128, PG dev server): declared
6,687,260 vs real body 5,890,068 (real ≈ 141 kbps, +10.6% — bound
held), clean EOF, `bytes=20000-21999` → 206 with the exact 2000-byte
slice, default path (no param) stays chunked with no Content-Length.
Seek semantics verified on the 138.239 s bustamove (opus 320, declared
6,911,950): `bytes=3000000-` lands at exactly 60.0 s (body 3,353,388 B
vs 3,350,236 expected, ±0.1%), last-byte seek `bytes=6911949-` → 206
chunked 3,123 B clean EOF (pre-fix: abort + 330 ms retry loop),
`bytes=6911950-` → 416, closed ranges exact to the byte.

## 3. Conformance list (m3-pass.sh / m3-pass-pg.sh)

1. Raw: no params → source bytes verbatim (sha256 match), Range → 206
   with the exact byte slice; `format=raw` → raw.
2. `format=mp3&maxBitRate=192` → audio/mpeg, ffprobe codec mp3 @
   192 k exact target; repeat served from cache (fake-ffmpeg
   invocation count stays 1).
3. `format=opus&maxBitRate=96` → opus @ 96 k (ffprobe).
4. `maxBitRate=128` on wav → transcode, tie-break opus-128.
5. `maxBitRate=5000` on flac → raw (playable native).
6. `maxBitRate=64` on mp3 source → raw (≤ budget); on flac → transcode
   to the smallest tier (opus-96), effective ≤ reported.
7. `timeOffset=1` → output duration ≈ source − 1 s (fast seek).
8. Range on a transcode → 206, decodable from the seek point.
9. Disconnect mid-encode → ffmpeg killed (wrapper trap), tmp entry
   gone, no cache entry.
10. Re-parse (tag edit) → rescan → cache entries for the track deleted.
11. Budget eviction: `ONZOKU_TRANS_CACHE_SIZE=1` MB, several encodes →
    oldest entry evicted, dir under budget.
12. Per-client pref row → bare `stream` from that client transcodes to
    the pref (opus 96); a different client stays raw.
13. `getTranscodeDecision`: direct-play case (flac, capable client)
    `canDirectPlay=true`; transcode case (wav, `maxBitRate=320`)
    `canTranscode=true` with `transcodeStream` populated; POST +
    ClientInfo body case.
14. `getOpenSubsonicExtensions` lists `transcodeOffset`.
15–22. `getTranscodeStream` (delta v1.35): the decision mints
     transcodeParams (classic params + ClientInfo body), the
     transcoding extension is advertised, the token exchanges for the
     encoded stream (200 + codec/bitrate), Range → 206 exact slice,
     tampered token → 400, expired → 410, missing → 400.
23. `estimateContentLength` (delta v1.46): estimated Content-Length
     declared, scaled above nominal, real body within the declared
     size, encode completes and writes its cache entry; default stays
     chunked (no Content-Length).
24. Seek semantics with the estimate (§2.13, delta v1.46): open-ended
     `bytes=N-` → 206 + `Content-Range` (total = declared estimate),
     chunked (no `Content-Length`), decodable tail, clean EOF; seek to
     the last declared byte → 206 decodable (repro of the pre-fix
     declared-1-byte vs emitted-tail abort + retry loop); range at the
     declared end → 416 `bytes */total`; closed `bytes=N-M` → exact
     `Content-Length` + exact body; seek mapped in estimate space
     (body ≈ D/2 at N = total/2, the pre-fix nominal-rate mapping
     lands scale× late).

### Result (2026-11-12, updated 2026-11-29)

Both legs green: `m3-pass.sh` (SQLite) and `m3-pass-pg.sh`
(Postgres) — 77/77 checks each, all 24 items covered (15–22 added by
delta v1.35, 23–24 by delta v1.46).
