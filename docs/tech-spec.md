# Onzoku (provisional name) — OpenSubsonic Media Server
## Technical Specification

> Status: **LOCKED v1.0** — locked 2026-11-02 (v0.9 draft 2026-11-01,
> §8/§1/§9 synced to the unified admin model from mockup rounds 16–17)
> + **delta v1.1** (2026-11-02, additive — 1.0 scanner moods §5.2,
> optional AcousticBrainz enrichment §5.8; P2 AudioMuse-AI integration
> model §13);
> + **delta v1.2** (2026-11-02, additive — M0 spec slice at
> `docs/milestones/m0-foundation.md` + M0 process deltas: CI-automated
> container smoke, M0 owner pass on the local binary, git paused per
> owner);
> + **delta v1.3** (2026-11-03, additive — music upload: 1.0 scope,
> §5.9 design, `upload` registration, M6 milestone);
> + **delta v1.5** (2026-11-12, **decision** — Postgres is the primary
> database, SQLite the fallback engine; `ONZOKU_DB`, per-engine batch
> defaults, dialect hub — §5.4);
> + **delta v1.6** (2026-11-12, additive — core endpoint completion:
> `getSimilarSongs` / `getSimilarSongs2` tag-based in-process +
> `search` v1 per-section FTS, spec slice at
> `docs/milestones/core-endpoints.md`);
> + **delta v1.9** (2026-11-13, additive — M7 spec slice at
> `docs/milestones/m7-admin.md`: admin API surface frozen
> (`onzoku/apiKey|scan|server|logs|transcodeProfile|library` +
> integrations `user` param), `onzoku/v1` extension advertisement,
> `/admin/` embedded panel host);
> + **delta v1.10** (2026-11-13, additive — every `/rest/` endpoint
> also answers without the `.view` suffix (and `onzoku/*` admin routes
> with it): same handler, either URL form);
> + **delta v1.11** (2026-11-13, additive — LRCLIB conformance to the
> live API: the endpoint answers a single result object on a hit and
> a 404 error object on a miss (array responses still accepted as
> legacy); lookups send the track `duration` (±2 s matching rule,
> `media_file.duration`); the `lyricsfile` YAML on word-synced
> records is parsed and its real per-word timings drive the
> songLyrics v2 `cueLine` output (LRC proportional derivation remains
> the fallback); provider cache records now carry the lyricsfile so
> enhanced requests after a restart need no refetch);
> + **delta v1.12** (2026-11-14, **decision** — lyrics provenance +
> enhanced source preference: every `getLyricsBySongId` resolution logs
> one `msg=lyrics` debug line (source / cached / synced / wordfile /
> ref, where `ref` is the LRCLIB or Musixmatch track page, or the file
> path for stored lyrics); provider cache envelopes persist that
> provenance so cache hits log the truth; for `enhanced=true` a
> provider result with real word-level timing displaces stored
> line-level LRC — stored LRC has no word timing, so its `cueLine`
> would be proportionally derived, which is strictly worse than a real
> word-synced source; stored still wins when the provider has no word
> timing (miss / plain / line-synced only), and the classic path is
> unchanged; `enhancedSource=provider` forces the provider chain
> entirely (diagnostic override, used by the enhanced-lyrics test
> page));
> + **delta v1.13** (2026-11-14, **decision** — `cueLine` only with
> real word timing: LRCLIB serves word-synced records whose
> `lyricsfile` has zero word entries (line-level only), so the mere
> presence of the file no longer counts as word timing; `cueLine` is
> emitted only when the resolved source actually carries per-word
> `words[]` entries — line-level sources (LRC, or a wordless
> lyricsfile) get lines with start times and no `cueLine` (the
> proportional LRC word derivation is retired); the provenance log
> line now reports timing quality in human terms — `timing=word`
> (real per-word onsets) / `line` (line-level only) / `plain` (no
> timing) / `-` (no lyrics) — replacing the `synced` + `wordfile`
> pair);
> + **delta v1.14** (2026-11-14, **decision** — lyrics provider
> chain: lrc.red added as the second provider, Musixmatch removed
> (`ONZOKU_MUSIXMATCH_KEY` gone). lrc.red is public (no key), timed
> tracks only: title+artist search → ISRC track record → `.lrc`
> (line-level) plus the word-synced `.lyricsfile` on `sync: word`
> records. Same cache / rate-limit / fail-through rules as LRCLIB;
> `ONZOKU_LRARED_BASE` override, identifying User-Agent per its terms);
> + **delta v1.15** (2026-11-14, **decision** — enhanced lyrics
> word-preference across the provider chain: for `enhanced=true` the
> chain picks the strictly better-timed source (word > line > plain,
> a tie stays with LRCLIB), so a word-synced lrc.red record displaces
> a line-level LRCLIB record; classic requests keep the sequential
> fall-through (no extra provider calls); a line-level disk-cache
> entry is provisional on enhanced requests — the live chain is
> re-checked once and a word-synced result upgrades the entry, which
> is then final (word-synced entries never re-fetch);
> implementation starts on owner signal at M0 (Onzoku is pre-production
> until then);
> + **delta v1.16** (2026-11-14, **decision** — lrc.red ISRC-first
> lookup: a track's stored ISRC tags are tried directly before any
> search. Each tag is normalized (trimmed, uppercased, 12–13
> alphanumeric characters, duplicates skipped) and fetched via
> `GET /s/{isrc}.json` — the tag names the exact recording, so no
> title+artist round-trip. The record must still match the requested
> title (case-insensitive, same ranking as a search hit), so an ISRC
> carried by a different recording is a miss, not a hit. A 200
> response that is not a timed record (the live API answers "Not in the
> catalog.") is a miss, not an error — the next ISRC or the search
> continues. No stored ISRC, or none matched, falls to the
> title+artist search. Same cache / rate-limit / fail-through rules as
> the other paths; the §7 lrc.red chain is updated);
> + **delta v1.17** (2026-11-14, **decision** — enhanced provider
> re-ranking: the v1.15 word-preference becomes a total order across
> providers — word(lrc.red) > word(LRCLIB) > line(lrc.red) >
> line(LRCLIB) > plain, a tie at every level goes to lrc.red. An
> enhanced request cross-checks lrc.red even when the LRCLIB record
> is word-synced (a word-synced red record wins the tie); classic
> requests keep the sequential fall-through (no extra provider
> calls), stored lyrics still win by default, and word-synced cache
> entries stay final. The provisional re-check of a line-level cache
> entry is unchanged in shape (the live chain re-runs; the same
> ranking decides, so a line-level tie now stays with lrc.red). m4
> gate: a new Track F scenario pins a line-level tie → lrc.red with
> the provisional repeat re-check (both engine legs));
> + **delta v1.18** (2026-11-14, **decision** — real multi-voice
> `agents[]` from lrc.red TTML: a word-synced lrc.red record also
> fetches its `.ttml` (lrc.red's word-timed TTML) beside the
> lyricsfile, and its agent metadata drives the new payload surface.
> The TTML is the only lrc.red source that carries agent data (the
> track record has no agent names; the lyricsfile flattens `x-bg`
> backing-vocal spans into standalone lines), so attribution comes
> from the TTML only — text and timing stay where they are.
> `agents[]` lists exactly the voices that own lines (document
> first-seen order; `role` = `main` for the first, `voice` for the
> rest; `name` only when the source carries one — lrc.red's do not,
> so ids are bare `xml:id`s); `agentId` goes on every `cueLine` the
> TTML attributes (a `ttm:agent` without an explicit value inherits
> `<div>`, then `<body>`); `x-bg` lines keep their own `line[]` entry
> and `cueLine` (own index, real per-word cues, exact `end`) and get
> `role:"bg"` with the parent line's `agentId` — the client renders
> them as a stacked sub-line, never a grid column. A solo track
> (one or no attributed voice) emits neither `agents[]` nor
> `agentId` — absence is real, never invented. The raw TTML is
> persisted in the provider cache envelope (re-parsed per enhanced
> request, like the lyricsfile); a TTML fetch failure is not an error
> — the word-sync hit stands. Word-synced lines also emit `end`
> (the source `end_ms`) on enhanced payloads. Dead-code sweep: the
> proportional LRC word derivation (`deriveCueLine`) and its tests
> are deleted. m4 gate: the mock word record now serves a `.ttml`
> (two voices) and the lrc.red hit counts are re-pinned)
> + **delta v1.19** (2026-11-14, **fix** — ISRC direct lookup without a
> title round-trip: the v1.16 rule "the record must still match the
> requested title" rejected real recordings whose catalog title
> drifted (brackets vs parens, feat styling — a stored "It Wasn't Me
> [feat. Ricardo Ducent]" vs lrc.red's "(feat. Ricardo Ducent)" for
> ISRC USMC10000393). The ISRC names the exact recording, so the
> direct path no longer round-trips the title: a timed record is a
> hit; when both sides carry a duration the record's must fit within
> ±2 s of the track's exact (unrounded) duration — the LRCLIB query
> alone sends whole seconds — and a mismatch moves to the next ISRC
> or the search. A 200
> that is not a timed record is still a miss, not an error. The
> search path is unchanged — its hits are candidates, so the title
> must still match there. m4 gate: the mock serves track-a's ISRC
> under a drifted title and the direct hit is pinned with no search
> round-trip (both engine legs))
> + **delta v1.20** (2026-11-14, **fix** — agent order follows the
> song's credit order: `agents[]` is emitted in the TTML head's
> declaration order — lrc.red declares the main artist first (`v1`),
> features after (`v2+`) — filtered to the voices that own lines, the
> first of them `main`. The v1.18 first-seen-in-lyrics order crowned
> a guest `main` whenever the guest sang the intro (live:
> USCA21001135 "California Gurls" — Snoop Dogg's intro line precedes
> Katy Perry's, so Snoop became `main` and the client's side rule
> pushed the title artist's whole chorus to the right). First-
> ownership order is kept only as the fallback for agents present on
> containers but not declared in the head. Live-verified: family
> ties (v1 sings first — payload unchanged), California Gurls
> (declared [v1, v2, v3], v2 sings first — now
> [v1 main, v2, v3]))
> + **delta v1.21** (2026-11-15, additive — OpenSubsonic parity
> sweep, "complete onzoku 100%"; seven lanes, all real-source-only —
> absence is emitted as absence, never invented):
>
> - **reportPlayback / playbackReport** (`/rest/reportPlayback.view`,
>   advertised in `extensions`): v1 in-memory session state machine
>   keyed (user, mediaId) — states starting/playing/paused/stopped,
>   `positionMs` + `playbackRate` (0 < rate ≤ 8, default 1.0),
>   `mediaType` song|podcast. The clock advances only while playing
>   (buffering absorbed), position is capped at the catalog duration,
>   sessions expire 30 min past the planned end (from the last
>   report's rate) or 30 min after the last report when not playing.
>   Stopping a song without `noScrobble` scrobbles through the same
>   dedupe + outbox path as explicit `scrobble` (double-scrobble
>   absorbed by the 30-min window); unknown media ids are a quiet
>   no-op on this path (explicit scrobble keeps 70). `getNowPlaying`
>   entries gain omitempty `state` / `positionMs` / `playbackRate`
>   for sessions the client reported; entries without a report are
>   unchanged for classic clients.
> - **getTopSongs real + topSongsByArtistId**: count default 50;
>   `id` (artist id) selects the per-artist lane, `artist` (name)
>   still works, `id` wins when both are present.
> - **QQ Music (QRC) provider, last resort**: the per-character
>   timing source for CJK where LRCLIB/lrc.red are thin. Portato's
>   unofficial web protocol (`u.y.qq.com`, no auth), consulted only
>   when no word-synced source has won — lane rank word(lrc.red) >
>   word(LRCLIB) > word(QQ) > line(lrc.red) > line(LRCLIB) >
>   line(QQ); a QQ win sets no TTML (no agents) and the ref is the
>   y.qq.com song page. QRC times whitespace as its own tokens; the
>   parser keeps them so cue byte offsets stay exact (verified on a
>   real 晴天, 63 lines). Western tracks are often plain there —
>   which is real and served as-is.
> - **lrc.red byModel skip**: timed records are checked against
>   `/s/<isrc>.song.json`; an explicit `"byModel": true` is a miss
>   (model-generated lyrics are not a real transcription), null or
>   absent keeps the record.
> - **songLyrics v2 provenance**: `structuredLyrics` gains omitempty
>   `source` ("lrclib" | "lrc.red" | "qq" | "stored:embedded" |
>   "stored:sidecar:<path>"), `timing` ("word" | "line" | "plain")
>   and `instrumental` — true only when the winning source genuinely
>   reports it (the LRCLIB record's flag, or a provider hit that
>   transcribed no lines). Enhanced (v2) payloads only; classic
>   endpoints and the v1 shape stay pure. Cache envelopes replay the
>   same values (truthful). `tools/lyrics-test.html` shows them.
> - **Optional fields from real sources (both dialects)**: Child
>   gains omitempty `works[]` (`{name, musicBrainzId?}`),
>   `movements[]` (`{name?, number?, count?}`) and `groupings[]`
>   from the taglib tags WORK / MUSICBRAINZ_WORKID, MOVEMENTNAME /
>   NUMBER / COUNT and GROUPING (array, tag order, deduped);
>   ArtistID3 gains `disambiguation` (mode over the tracks'
>   DISAMBIGUATION tags, aggregated at scan finalize); album
>   `discTitles[]` are now actually written at scan finalize — one
>   entry per disc that carries a real DISCSUBTITLE (mode) or
>   disc art (first non-front embedded picture of a disc track),
>   with `coverArt` id `al-<albumID>-d<disc>` served by
>   getCoverArt; internet radio stations gain omitempty `coverArt`
>   (id `ir-<radioID>`, set by passing a `coverArt` URL to
>   create/update — fetched and stored, never invented). DB: new
>   media_file / artist / internet_radio columns (Postgres
>   `ADD COLUMN IF NOT EXISTS`, SQLite migration 014).
> - **homePageUrl**: the `internetRadioStation` response attribute
>   matches upstream OpenSubsonic (`homePageUrl`); the create/update
>   form parameter stays `homepageUrl` per the endpoint docs.
>   `getArtistInfo` / `getArtistInfo2` are no longer stubs — they
>   answer from the real artist row (resolution: artist id, name,
>   album or song id → its album-artist / track-artist row): stored
>   biography, MBZ id, external URL, images; similarArtist resolved
>   to real rows, names no longer in the library are omitted.
 > + **delta v1.22** (2026-11-18, additive — the provider-hierarchy
 >   trace, real integration): the owner's ask — the UI must show the
 >   provider chain the server **actually walked**, not a static panel.
 >   `lyricsProvider.fetch` now records the walk as it happens: one
 >   `providerStep` per rung of the §7 chain — `stored` (recorded in
 >   `resolveLyrics`: hit carries the sidecar path / "embedded", a
 >   provider-only request is recorded as skipped, not omitted),
 >   `cache` (hit/miss + the real reason: no entry, fresh miss marker,
 >   stale TTL, provisional line-level hold), `lrclib`, `lrc.red`
 >   (per-ISRC notes: request failed, untimed record, byModel skip,
 >   duration mismatch with the real numbers, search failed, no search
 >   match — plus "displaced lrclib" / "lost rank to lrclib" when both
 >   hit), and `qq` (all four branches: consulted and hit/miss,
 >   skipped because a word-synced source already won, skipped because
 >   an earlier source hit on a classic request). Every rung the chain
 >   rules skip carries `consulted: false` + the rule's reason in
 >   `Detail` — absence is real, never invented. New admin endpoint
 >   `/rest/onzoku/lyricsTrace` (PermAdmin): `id` (required) + the same
 >   `enhanced` / `enhancedSource` flags the client sends; it looks up
 >   the track, re-runs `resolveLyrics` exactly as the lyrics call
 >   would, and returns `onzokuLyricsTrace` — id/title/artist, `winner`
 >   ("none" when nothing hit), `timing`, `cached`, `ref`, and `step[]`
 >   (`provider`, `consulted`, `outcome` hit|miss, `rank`
 >   word|line|plain, `detail`). The lyrics tester
 >   (`tools/lyrics-test.html`) renders the walked chain in a "provider
 >   trace" panel under the lyrics (one row per rung, plus the winner
 >   line), fetched with the same flags as the lyrics call; the admin
 >   panel gains a Lyrics tab with a track search over the same
 >   endpoint. Unit tests pin the walked chains (enhanced displace,
 >   classic skip, triple miss, cache hit, endpoint semantics); the m4
 >   gate pins the endpoint end-to-end on both engine legs (miss
 >   marker + stored rung, provider-only skip, final word cache entry).
 > + **delta v1.23** (2026-11-19, **supersede + additive** — the
 >   per-user source hierarchy, real configuration): the owner's ask —
 >   the provider walk is a global, per-user configurable setting (the
 >   "Better Lyrics Sources" tab): the user picks which sources exist
 >   and in what order, and the server walks that list.
 >
 > - **First hit wins (supersedes v1.15–v1.17):** the first *enabled*
 >   source with real lyrics wins, in the user's order, and the walk
 >   stops — no word-preference re-ranking, no lane rank order.
 >   Classic and enhanced walk the same list; `enhanced=true` only
 >   shapes the payload (cues, agents, timing fields). A line-level
 >   disk-cache entry held by an enhanced request stays provisional
 >   (the live chain is re-checked against the user's walk; a
 >   word-synced winner upgrades the entry, which is then final, a
 >   line-level winner leaves it as-is).
 > - **Stored lyrics are always first:** sidecar before embedded,
 >   consulted first, never a reorderable row — the user's files are
 >   ground truth.
 > - **Configurable sources:** `lrclib`, `lrc.red`, `qq`. Quality
 >   badges are server constants per source (all three "word") —
 >   echoed on every row, never invented, never user-set. The default
 >   (no stored preference) is today's chain: lrclib, lrc.red, qq,
 >   all enabled.
 > - **Storage (no schema change, both dialects):** `user_props` key
 >   `lyric_providers` holding JSON `[{provider, enabled, order}]`,
 >   via `UserRepo.SetUserProp` / `GetUserProp`. Garbage normalizes to
 >   the default; unknown and duplicate sources are dropped, missing
 >   ones appended, order renumbered 0-based.
 > - **Endpoints (PermNone, per-user):** `getLyricProviders` returns
 >   the full walk list — every configurable source exactly once, in
 >   the user's order, `order` 0-based, `quality` filled in — as
 >   `onzokuLyricProviders.provider[]` (`provider`, `enabled`, `order`,
 >   `quality`). `setLyricProviders` replaces the whole list in one
 >   `providers` parameter — comma-separated names in walk order,
 >   `off:` prefix disables a row (e.g. `lrc.red,off:lrclib,qq`);
 >   missing/empty → 10, unknown or duplicate source → 0.
 > - **`fetch()` walks the preference:** `resolveLyrics` injects the
 >   user's rows into the per-request context; disabled rows are
 >   recorded `consulted: false` ("disabled in preference"), rows
 >   after the winning hit "earlier hit in preference" — so the
 >   v1.22 trace (`onzoku/lyricsTrace`) now reports the user's chain;
 >   a miss keeps `winner` "none". The global rate limiter is
 >   unchanged.
 > - **UI (server side):** the lyrics tester gains a Sources panel
 >   (row toggles, drag reorder, quality badges, save/reset) — it
 >   renders and edits exactly what the two endpoints carry; the
 >   admin panel's Lyrics tab gains the same list for the signed-in
 >   account (↑/↓ reorder). The kikite client's Settings →
 >   Sources tab is a client-spec delta, deferred with the client.
 > - **Gate (both engine legs):** new fixture `track-k.mp3`
 >   (4.094 s) — the LRC mock serves it line-level, the lrc.red mock
 >   a word-synced record (`LRCRED0000006`, no TTML — solo track,
 >   agents omitted): the default walk serves the LRCLIB line (first
 >   hit stops the walk); `off:lrclib` serves the lrc.red word record
 >   (real cueLine, source=lrc.red timing=word, upgraded entry
 >   final). Endpoint semantics + error codes pinned. Unit tests pin
 >   normalization, the disabled-row walk, a qq-first preference, and
 >   the endpoints.
 > + **delta v1.24** (2026-11-20, **supersede + additive** — enhanced
 >   requests prioritize word sync): the owner's correction — v1.23's
 >   "first hit wins" held for classic requests, but for
 >   `enhanced=true` a line-level hit must not stop the walk: the
 >   first word-synced hit wins wherever it sits in the user's list,
 >   so a word result from a lower-ranked source beats a line result
 >   from a higher-ranked one.
 >
 > - **Classic: unchanged (v1.23 holds):** the first *enabled* source
 >   with real lyrics wins and the walk stops. `enhanced=false`
 >   walks exactly as v1.23 described.
 > - **Enhanced (`enhanced=true`) word-priority walk:** a
 >   line-level or plain hit never stops the walk — the first such
 >   hit in walk order is held as the fallback, the walk keeps
 >   looking, and the first word-synced hit wins wherever it sits.
 >   Later non-word hits are recorded but not taken. If no source
 >   serves word sync, the held fallback (first line/plain hit in
 >   walk order) is the result.
 > - **Cache:** a word-synced entry is final (served from cache, no
 >   live re-check). A line-level entry stays provisional: an
 >   enhanced request re-runs the live walk, a word-synced winner
 >   upgrades the entry (then final), a line-level outcome leaves it
 >   as-is. Guard: if the live walk finds no word hit, a
 >   provisional cache entry that outranks the live fallback is
 >   served — no downgrade.
 > - **Trace (`onzoku/lyricsTrace`):** held-fallback rungs carry the
 >   real detail — lrclib "matched record; held as fallback, walk
 >   continues for word sync"; lrc.red "title+artist search match
 >   &lt;isrc&gt; (&lt;sync&gt; sync); walk continues for word sync
 >   (fallback held: &lt;source&gt;)"; QQ "matched '&lt;title&gt;'
 >   on QQ Music; walk continues for word sync (fallback held:
 >   &lt;source&gt;)". The provisional cache rung reads "line-level
 >   entry held as provisional fallback". Unreached rows: "earlier
 >   hit in preference" only once a true winning hit exists (a held
 >   fallback is not a win), "disabled in preference" as before.
 > - **Gate (both engine legs, re-pinned):** E enhanced now serves
 >   lrc.red's word-synced record (LRCLIB line held; real cueLine +
 >   2-agent TTML, upgraded entry final); F enhanced consults all
 >   three (every source line-level — first line hit is the fallback
 >   and the result); H enhanced under the default chain serves QQ's
 >   word-synced QRC (lrc.red line held); D and I hold the line
 >   fallback, red + QQ miss, fallback stands. Trace section: the E
 >   trace is the final lrc.red word entry from cache; the new F
 >   enhanced trace pins the 5-rung held-fallback walk rung by rung.
 >   Unit tests: word-priority walk (word hit at every rung position,
 >   line fallback stand, no-word fallback), classic first-hit
 >   unchanged, trace details.
 > + **delta v1.25** (2026-11-20, **additive** — configuration surface
 >   symmetry): every setting is reachable via **env, the JSON config
 >   file, or both** (a hybrid per key, owner's choice), with the
 >   locked precedence unchanged — **CLI flags > `ONZOKU_*` env > config
 >   file > defaults**, resolved per key.
 >
 > - **Config-file keys added** (mirroring env-only settings):
 >   `masterKey` (the AES key for password storage — `InitMasterKey`
 >   now takes the config-resolved value; env still wins, both
 >   absent = ephemeral per-boot as before), `publicUrl`,
 >   `upload.maxMB` / `upload.folder`, `podcast.maxMB`,
 >   `lastfm.key` / `lastfm.secret` / `lastfm.base`,
 >   `listenbrainz.base`, and the provider endpoint overrides
 >   `lyrics.lrclibBase` / `lyrics.lraredBase` / `lyrics.qqBase` and
 >   `coverArt.base` (previously read from env inside the
 >   provider/scanner constructors; the server now passes the
 >   resolved value, and the env reads remain as the construction
 >   fallback for tests).
 > - **Env vars added** (mirroring config-file-only keys):
 >   `ONZOKU_AUTH_CACHE_SIZE` and `ONZOKU_METADATA_CACHE_SIZE` (the
 >   in-memory cache sizes, matching the existing
 >   `ONZOKU_COVER_CACHE_SIZE` / `ONZOKU_TRANS_CACHE_SIZE` naming).
 > - **No behavior change** for any existing setup: every value that
 >   was reachable before resolves identically; the file blocks are
 >   optional pointer fields (absent = keep current value).
 > - **Docs:** `config.example.json` refreshed to the full schema;
 >   README documents both surfaces. Gate: config-layer unit tests
 >   (file values apply; env over file; the new env cache sizes) —
 >   no conformance change.
 > + **delta v1.26** (2026-11-20, **fix + additive** — reference-client
 >   conformance sweep, Last.fm rework, admin tabs): a full sweep of
 >   onzoku's wire output against the dinosonic reference client found
 >   seven borked paths. All are fixed, plus the Last.fm rework and
 >   the two new admin tabs.
 >
 > - **Search accepts the OpenSubsonic `query` param.** search2 and
 >   search3 read only `q`; dinosonic sends `query`, which was
 >   silently dropped — the empty-query fallback returned the whole
 >   library for every search. Both views now read `query` first and
 >   keep `q` as a compat alias.
 > - **Multi-artist / multi-genre tag splitting** (dinosonic
 >   MediaScanner separator defaults, hardcoded): artist strings
 >   (ARTIST/TPE1) split on `;` and `/` first, then per-segment
 >   feat./ft./with markers, case-insensitive dedupe; the first part
 >   is the main artist. ALBUMARTIST (TPE2) splits identically: the
 >   first non-empty part drives album identity (album id,
 >   album_artist), every part gets an artist row (batch-scan and
 >   single-file ingest commit sites) and an `album_artists_json`
 >   entry. Extra unlinked parts stay invisible in getArtists
 >   (artist visibility = media_file_artists ∪ the album's
 >   album-artist link). Display credits use dinosonic's
 >   `formatDisplayArtist`: a single artist as-is, otherwise
 >   "A, B & C" (DisplayArtist / DisplayAlbumArtist;
 >   DisplayComposer follows the same rule — delta v1.34). GENRE (TCON)
 >   splits on `;` and `,` with the same dedupe; the first part
 >   drives the single `genre` field, all parts go to `genres_json`.
 >   **Migration:** incremental scans skip unchanged files by
 >   (path, mtime, size) — the split applies after a force rescan;
 >   the scan's orphan cleanup deletes the old combined-name
 >   artist/album rows.
 > - **createShare returns the created share.** Previously a bare ok;
 >   the response now carries `shares.share[0]` with `id`, `url`
 >   (the public share URL), `description`, and the shared `entry`
 >   items — the client copies `shares.share[0].url` immediately.
 > - **OpenSubsonic extensions are a flat array.**
 >   `openSubsonicExtensions` is now a flat array of
 >   `{name, versions, ...}` objects (was a nested object); the
 >   client iterates it with `for...of` and threw on the object,
 >   recognizing zero extensions.
 > - **getStarred2 artist section wired.** Starred artist ids from
 >   artist_stats now hydrate to artist rows (the repo method
 >   existed but was never called); song/album behavior unchanged.
 > - **getAlbumInfo2 emits real stored data.** The empty TODO stub
 >   now returns the stored album's `largeImageUrl` (stored cover —
 >   CAA or local art), `notes` (the description tag, omitted when
 >   untagged), and `musicBrainzId`. Nothing synthesized.
 > - **Child.parent is the parent folder id.** getMusicDirectory /
 >   getSong emitted the album id; OpenSubsonic defines `parent` as
 >   the containing folder id. Onzoku directory ids are absolute
 >   paths, so it is derived from the track path.
 > - **Upload fixes.** `resolveUploadFolder` prefers the first
 >   accessible library that actually holds songs (an
 >   registered-but-empty library no longer swallows uploads; the
 >   plain first accessible one is the fallback). Failure responses
 >   carry descriptive messages (the panel shows them verbatim). The
 >   upload response now includes the real `title` / `artist` from
 >   the ingest, and the panel displays "artist — title · album ·
 >   genre · …".
 > - **Last.fm rework (MD5 api_sig session-key scheme).** The OAuth
 >   exchange is retired: `auth.getSignature` / `auth.getAuthToken` /
 >   `auth.getSignatures` are no longer called (Last.fm answers
 >   error 3 to them); `auth.getSession` is the live exchange. Flow:
 >   web-auth page → unauthenticated callback `?token=&success=1` →
 >   `auth.getSession` (MD5-signed) → `user.getInfo` → upsert the
 >   session key in `user_lastfm.api_token`. Every authenticated
 >   Last.fm call is MD5-signed (canonicalized parameters,
 >   `format` / `api_sig` excluded from the signature). `oauth.go`
 >   deleted. Tests: independent MD5 signature vectors; the m5 gate
 >   legs re-pinned to the session-key flow.
 > - **Admin panel: integrations + lyrics tabs.** Two new admin
 >   tabs: **integrations** (Last.fm / ListenBrainz link, unlink,
 >   status — `/rest/onzoku/integrations*`) and **lyrics** (the
 >   per-user provider chain — getLyricProviders /
 >   setLyricProviders). The panel is go:embed — JS changes require
 >   a rebuild + restart.
 > - **Gate:** unit tests — search2/3 `query` param (hit, `q`
 >   compat, no-match returns zero), splitArtists separators /
 >   feat-combos / dedupe, formatDisplayArtists, ALBUMARTIST + GENRE
 >   splitting through the real parseFile (tag-rewritten fixture),
 >   createShare url/entries, extensions flat-array unmarshal,
 >   getStarred2 artist, getAlbumInfo2 stored cover, Child.parent
 >   folder path. Same prepared statements on both engine legs;
 >   conformance gates unaffected except the m5 Last.fm legs
 >   (re-pinned in the rework). Last.fm auth-URL fix (found during
 >   the owner's live retest): `AuthURL` builds the web-auth link
 >   against the official `https://www.last.fm/api/auth/` base when
 >   the configured base is the official API host (a base pointing
 >   at a non-official host keeps its own host); the previous link
 >   pointed at the API host, which answers the browser with a 404.
 > + **delta v1.27** (2026-11-20, additive + fix — single-file
 >   ingest runs the scanner's post-scan passes; scrobble
 >   now-playing; upload validation error code):
 >
 > - **Uploads and podcast downloads finalize their album.**
 >   `IngestOne` (the single-file commit path, used by
 >   `upload.view` and the podcast worker) previously stopped at
 >   the committed media row — the album kept its `CreateAlbum`
 >   zero row (`songCount` 0, no duration/genre) until a rescan.
 >   After the commit, `IngestOne` re-runs the scanner's post-scan
 >   passes scoped to the ingested album, still under the engine's
 >   `writeMu` (no overlap with a scan write tx): the album
 >   aggregate (`songCount`, `duration`, `size`, `genre`, year
 >   range, display/album artist, compilation) is recomputed from
 >   the real committed rows and written back, and the cover chain
 >   resolves the album's + scoped artist's cover from the
 >   materialized art. `repo_scanner.go` gained the scoped query
 >   twins (the full-scan versions stay untouched). Failure is a
 >   warn log, never an error response — the file is already
 >   committed, and the next scan converges the same values. Gate:
 >   the m6 upload legs assert `songCount = baseline + 1`, real
 >   duration, and the album id unchanged (dynamic baseline read
 >   from the fixture album's `getAlbum` pre-upload — no hardcoded
 >   counts), both engines.
 > - **Ingest invalidates the metadata cache.** The in-memory
 >   per-user metadata cache (`track/album/artist:<uid>:<id>`,
 >   LRU, no TTL) kept serving the album view served *before* an
 >   upload (stale `songCount` / child track list). `Engine.OnIngest`
 >   fires after the commit + post-scan passes; the server drops
 >   every user's cached entries for the new track, its album, and
 >   the credited artists (track artists + album-artist parts +
 >   the display artist, plus the Various Artists row — a
 >   harmless no-op delete when absent).
 >   Same convention as the mutation handlers (star/delete already
 >   delete these keys). Regression test: prime `getAlbum`, upload
 >   a second byte-copy, assert the fresh `songCount` (fails
 >   without the invalidation).
 > - **Scrobble `submission=false` is a now-playing notification.**
 >   OpenSubsonic scrobble semantics: the local library is a no-op
 >   (no `scrobble` row, no stats) but a `nowplaying` outbox row is
 >   queued per linked service — Last.fm `track.updateNowPlaying`
 >   (no timestamp), ListenBrainz `playing_now` (one track,
 >   `listened_at` omitted). Unknown track id on this path → error
 >   70. Outbox kind `nowplaying` added to the dispatch worker
 >   (m5-scrobbling.md §2.1/§2.3 updated; m5 legs re-pinned).
 > - **Upload validation uses error code 10.** Bad extension and
 >   over-cap (`upload.maxMB`) now return `ErrMissingParameter`
 >   (10) with the descriptive message, not `ErrGeneric` (0) — the
 >   spec's "400" maps to code 10 (the same code a wrong share
 >   password uses), matching the codebase convention for
 >   client-validation failures. Gate asserts re-pinned to 10.
 > - **Gate:** unit tests (IngestOne post-scan passes; metadata
 >   cache invalidation) + the m6 upload conformance legs on both
 >   engines; m5 legs re-pinned for the now-playing flow.
 > + **delta v1.28** (2026-11-21, additive — per-user upload
 >   libraries):
 >
 > - **Uploads get per-user targets.** Two new landing rules replace
 >   the single shared `Uploads/` subfolder (m6-library-features.md
 >   §2.1/§2.4 updated):
 >   - **sid = the ROOT of a shared library** → the file lands in a
 >     per-user subfolder `<lib>/Uploads/<username>/` (created on
 >     demand). Uploaders into one shared library never collide; the
 >     folder is granted to the library, so every user with library
 >     access sees every uploader's files.
 >   - **no sid** → the file lands in the CALLER's private upload
 >     library, created lazily on first use: path
 >     `<data>/users/<username>/`, name `<username>'s uploads`, owned
 >     by the caller. Private by default (access granted to the
 >     owner only); an admin can share it explicitly via updateUser's
 >     `id` list.
 >   - **sid = any other folder** → as before, into that folder.
 > - **Schema:** `library.user_id` (varchar, default `''`, not null —
 >   `''` = shared, non-empty = the owning user's id). SQLite
 >   migration `015_per_user_uploads.sql`; PG ddl.sql column +
 >   trailing `ADD COLUMN IF NOT EXISTS`. No FK: an owned library is
 >   dropped explicitly in deleteUser (media rows first, in the same
 >   tx as the user delete).
 > - **Ownership is fixed for the life of the row.** The scanner's
 >   `upsertLibrary` never renames an owned library (its name is
 >   fixed at creation — a rescan of the `users/` path must not turn
 >   "bob's uploads" into "bob"); shared libraries keep the
 >   rename-on-touch behavior (skipped when the name is unchanged,
 >   so no-op scans don't churn `updated_at`). A forced rescan also
 >   can't leak an owned library: `walk()` grants access to the
 >   owner only, not to every user.
 > - **User-management handlers keep owned libraries consistent.**
 >   createUser grants only shared libraries (no per-user lib is
 >   created for a new user). updateUser's replacement `id` set
 >   always force-unions the user's own upload library (the user
 >   never loses their own uploads; the panel enforces ≥1 checked).
 >   deleteUser drops the owned library (content first) in the
 >   user's delete tx — files stay on disk. All three invalidate the
 >   `api_user:<name>` cache entry.
 > - **Admin surface:** the `onzoku/library` list carries an `owner`
 >   field (the owning user's name; absent for shared libraries).
 >   The panel shows the per-user upload libraries on the Uploads
 >   page (target-rules text + Name/Owner/Path/Songs table),
 >   per-library access checkboxes on the Users page (posting the
 >   repeatable `id` params to updateUser), and an Owner column on
 >   the overview libraries table.
 > - **Gate:** unit tests (private-lib creation + owner-only
 >   visibility; per-user subfolder landing; updateUser keeps own
 >   lib; deleteUser drops the owned row) + the rewritten m6 phase 4
 >   on both engines (per-user subfolder landing + bytes; private-lib
 >   creation with name/owner DB asserts; bob-can't-see the private
 >   lib via getMusicFolders + getSong 70; `owner` field on the
 >   `onzoku/library` list).
 > + **delta v1.29** (2026-11-21, additive — archive + multi-file
 >   uploads):
 >
 > - **upload.view accepts archives.** Besides single audio files,
 >   `upload.view` unpacks `.zip .tar .tgz .tbz2` (Go stdlib only:
 >   `archive/zip`, `archive/tar`, `compress/gzip`, `compress/bzip2`)
 >   into the SAME resolved target as a single upload (v1.28 rules:
 >   per-user subfolder at a shared lib root / the caller's private
 >   upload library / the explicit `sid` folder). The archive's
 >   directory structure is preserved. `.txz` (xz) is recognized but
 >   rejected with a specific message — xz is not in the Go stdlib
 >   and this build is stdlib-only (deviation from the originally
 >   approved format list).
 > - **Per-entry disposition (all real, nothing invented):** audio
 >   files are ingested one by one through `IngestOne` (the same
 >   parse+commit+post-scan-passes path a single upload uses — tag-
 >   based stable ids dedupe an archive's tracks against existing
 >   library content; a parse failure removes that one file and the
 >   rest still lands). Art files (jpg/jpeg/png/gif/bmp/webp) and
 >   `.lrc` sidecars are kept on disk next to the audio (the sidecar
 >   lyrics are ingested with the track; a later scan attaches the
 >   kept art as album cover). Everything else — other extensions,
 >   nested archives (never unpacked recursively), tar
 >   symlinks/hardlinks (never followed), entries over the per-file
 >   cap — is dropped and reported.
 > - **Caps.** Per entry: `upload.maxMB` (default 500 MB) — an entry
 >   over it is skipped + reported, not an error. Per archive:
 >   NEW `upload.maxUnpackedMB` (`ONZOKU_UPLOAD_MAX_UNPACKED_MB`,
 >   default 4096) total unpacked bytes; 500 file entries; 10 000
 >   total entries. Zip-slip (an entry resolving outside the target
 >   after `filepath.Clean`) rejects the whole upload with a named
 >   message. The uploaded archive file itself stays under the same
 >   `upload.maxMB` single-file cap.
 > - **Archive file lifecycle.** The archive stays in the target
 >   folder until full success (every entry kept or skipped cleanly
 >   and every audio file ingested), then it is removed. Any failure
 >   (corrupt archive, cap breach, zip-slip, partial ingest) keeps
 >   the archive + whatever was already ingested — the response is
 >   an error naming the first failure, and a rescan converges the
 >   rest (ingest dedupes on stable ids).
 > - **Response shape.** `upload.view` now answers
 >   `upload: { upload: [...], skipped: [...] }` — one `upload`
 >   entry per ingested file (a single-file upload carries exactly
 >   one, so the payload stays honest for both paths) and one
 >   `skipped` entry (`name` + `reason`) per dropped archive entry.
 >   The panel's Uploads page renders the per-file rows plus the
 >   skipped table.
 > - **Gate:** unit tests (zip structure+sidecar+archive-removal;
 >   tgz multi-track order; zip-slip rejection; unpacked cap;
 >   per-file cap skip; tar symlink skip; ingest-failure keeps
 >   archive) + m6 phase 4 archive legs on both engines (in-place
 >   unpack + bytes, 2 ingested entries, skip report, archive
 >   removed; zip-slip → 10 + no escape + archive kept).
 > + **delta v1.30** (2026-11-21, additive — relative-path,
 >   duplicate-upload-library, and deleted-file reconciliation
 >   fixes for the per-user upload path):
 >
 > - **Config paths resolved absolute at load.** `config.Load()`
 >   applies `filepath.Abs` to `data`, `transcode`, and every
 >   library path before validation and `MkdirAll`. A relative
 >   `paths.data` (the shipped default `./data`) previously
 >   resolved against the server's working directory, so an
 >   upload library stored as `data/users/<user>` was registered
 >   with a root that moved with the process — the core of the
 >   per-user-upload + deleted-file bug.
 > - **`ensureUserUploadLibrary` dedupes by absolute path.** The
 >   target is Abs-ified, then looked up by
 >   `ScannerRepo.LibraryIDByPath`. If a library row already
 >   exists at that path (e.g. added from the panel) it is
 >   REUSED — `GrantLibraryAccess` only — and its name and
 >   ownership are left untouched (a panel-added shared library
 >   does not become the uploader's private library). No second
 >   duplicate row is created.
 > - **Boot normalization.** NEW `Store.NormalizeRelativeLibraryPaths`
 >   (idempotent, runs before the scanner starts, warn-on-failure):
 >   for every library whose stored root is relative, one
 >   transaction rewrites the library path, every folder row
 >   under it (and the root's own parent row), the media-file
 >   paths + folder ids, and the scan-manifest paths to absolute.
 >   Converges an already-running instance without data loss.
 > - **Deletion reconciliation (uploads + force scan).** Two
 >   root causes left a `media_file` row alive after its file was
 >   removed from disk: (1) `IngestOne` linked its file with
 >   `SetScanFileMedia` (an UPDATE) — a file never walked by a
 >   scan (an upload) got no `scan_file` manifest row at all, and
 >   the diff only deletes from the manifest; (2) `Force` clears
 >   the library's manifest before the scan, so the pre-scan
 >   snapshot was empty and nothing could be seen as gone. Fixed
 >   both: `IngestOne` now upserts the file's `scan_file` row
 >   (real mtime + size from the parse-time stat) inside its
 >   commit transaction, and `diff()` additionally treats a
 >   `media_file` row with no manifest row and no walk hit as a
 >   delete (keyed by the zero (size,mtime) pair so it can never
 >   pair into a false move). A file deleted from disk now
 >   converges to gone (error 70) on the next scan of its owning
 >   library — force or not.
 > - **Admin surface.** The panel Uploads page gains a per-row
 >   **Scan** (force-scan the owning upload library) and **Remove**
 >   (unregister the library; content stays on disk) button.
 > - **Gate:** unit tests (`v130_test.go`: pre-added-library
 >   dedupe + keep-ownership; relative-path normalization) +
 >   `diff` tests (media-only orphan deletes, no false move,
 >   on-disk re-add) + m6 conformance legs on both engines
 >   (panel pre-add of a user's future private dir → sid-less
 >   upload reuses that one row with shared ownership kept; file
 >   deleted from disk + force scan → getSong 70; library remove
 >   → user back to their shared folders only).
> + **delta v1.31** (2026-11-21, additive — owner-controlled
 >   GLOBAL visibility of private upload libraries):
 >
 > - **`GET /rest/onzoku/uploadLibrary`** (any authenticated user,
 >   same auth level as `upload.view`): the CALLER's own private
 >   upload library and its real visibility state. `action=status`
 >   (default; the bare endpoint is a status query) →
 >   `onzokuUploadLibrary {id, name, path, owner, shared, songs,
 >   accessCount, userCount}` — `shared` is true only when EVERY
 >   user holds an access row; no upload yet → ok with no payload
 >   (absence is real, not invented). `action=share` → grant every
 >   user access: the library behaves like a normal one for
 >   everyone — it appears in their `getMusicFolders` (home view),
 >   `search2`, browse, and `getSong`/`stream` all work.
 >   `action=unshare` → strip every access row except the owner's
 >   (private again; the owner keeps access). Share/unshare
 >   before ever uploading → 70.
 > - **Admin side: `onzoku/library` gains `action=share` /
 >   `action=unshare`** (PermAdmin) acting on ANY library id —
 >   same helper, so an admin can bulk-toggle an upload library
 >   for its owner. Unknown id → 70.
 > - **Single source of truth.** Ownership (`library.user_id`) is
 >   never touched by the toggle — visibility is driven purely by
 >   the `user_library_access` rows that every visibility query
 >   already filters on, so a shared upload library IS a normal
 >   library, not a second mechanism (not a share link, not a
 >   client-side hack). New uploads keep landing in the same
 >   library (`ensureUserUploadLibrary` is unchanged).
 > - **Metadata-cache invalidation on unshare.** The per-user
 >   track/album/artist LRU (`track:<user>:<id>` keys, no TTL)
 >   would otherwise keep serving a cached `getSong` after the
 >   library went private. Unshare now deletes those entries for
 >   every user who lost access (NEW
 >   `TrackRepo.ListLibraryTrackRefs` — all track rows of the
 >   library regardless of access). List endpoints were already
 >   fresh: the middleware re-reads the access rows on every
 >   request; only the per-track cache lags.
 > - **Panel.** The Uploads page row gains **Visible to all** /
 >   **Private** buttons (admin-side of the same actions).
 > - **Gate:** unit test (`v131_test.go`: private-by-default
 >   isolation; owner share → other user's folders + stream;
 >   status counts; unshare → immediate 70 + owner keeps; admin
 >   share/unshare; unknown id 70; no-upload status/share) +
 >   m6 conformance legs on both engines (bob's upload library
 >   private by default for erin; owner share → erin sees +
 >   streams it; unshare → erin immediately 70, bob ok; admin
 >   share/unshare round-trip; cleanup remove).
> + **delta v1.32** (2026-11-21, additive — getTopSongs
 >   Last.fm fallback chain + getSimilarSongs v1 real scoring
 >   algorithm; Dinosonic as behavioral reference):
 >
 > - **`getTopSongs?artist=` (the fallback chain).** When the
 >   caller names an artist, the response is no longer just own
 >   play history. Chain, first non-empty wins: (1) Last.fm
 >   `artist.gettoptracks` (mbid preferred, count×2) INTERSECTED
 >   with the local tracks of that artist by normalized
 >   (trim+lowercase) title — Last.fm RANK order, only locally
 >   held titles are emitted (absent locally → absent in payload);
 >   (2) own play counts for that artist
 >   (`GetTopSongsByArtist`); (3) album/disc/track order of the
 >   artist's local tracks (`GetArtistTracksAlbumOrder`) — the
 >   artist path is never empty when the artist has local tracks.
 >   Unknown artist → 70 (unchanged). No `artist`/`id` → the
 >   user's own play history (unchanged).
 > - **`getSimilarSongs?id=` (v1, Dinosonic port).** The pool is
 >   the caller's whole visible track set minus the anchor.
 >   Score per candidate: genre 20 exact (case-insensitive) / 15
 >   GenresJSON overlap; shared artists 4 (+2 when ALL of the
 >   anchor's artists match); same album 2; BPM Δ≤5/10/20 →
 >   12/8/4; year Δ≤3/7/15 → 8/5/2; both starred 25; rating
 >   Δ0/1/2 → 20/15/8; play-count proximity Δ≤20 →
 >   `max(0, 20-Δ/5)` (exactly Dinosonic's formula). When
 >   Last.fm is enabled, `track.getsimilar` adds a boost of
 >   `match×10` keyed by `normTitle(artist)|normTitle(title)`
 >   for in-pool candidates only. Mix: score tiers (≥0.6·max /
 >   ≥0.25·max / >0 / 0), seeded shuffle WITHIN tiers, per-artist
 >   round-robin, then a final pass that re-places any track
 >   within 3 positions of a same-artist track when a non-forced
 >   spot exists. **Deliberate deviation:** Dinosonic shuffles
 >   with `Math.random`; onzoku seeds the RNG FNV-64a over
 >   `user.ID+"|"+anchor.ID`, so identical requests are
 >   deterministic (m1 asserts it). `offset` stays ignored
 >   (Dinosonic parity). `getSimilarSongs2` is untouched.
 > - **Both similar endpoints resolve `id` bidirectionally.** Per
 >   the OpenSubsonic note for tag-organizing servers, clients may
 >   use `getSimilarSongs` INSTEAD of `getSimilarSongs2` — and in
 >   the wild some clients send SONG ids to `getSimilarSongs2`
 >   (spec says artist id). So BOTH endpoints resolve `id` as a
 >   song or an artist: artist id → the tag-tier engine (§2.1),
 >   song id → the scored pool mix — identical results across the
 >   two endpoints for the same id, wrapped in each endpoint's own
 >   payload field; neither → 70.
 > - **Last.fm client.** New `GetTopTracks(ctx, artist, mbid,
 >   count)` and `GetSimilarTracks(ctx, artist, track, limit)` —
 >   GET, `api_key` only (no sig), silent degrade (disabled /
 >   error / empty → empty result, the next chain step wins).
 >   New types `TopTrack{Name, Rank}`, `SimilarTrack{Artist,
 >   Name, Match}`.
 > - **Repo.** New `TrackRepo.GetArtistTracksAlbumOrder` (album,
 >   disc, track order; 0 = no cap) and `TrackRepo.GetVisibleTracks`
 >   (whole visible pool, sort_title order, per-user stats
 >   joined).
 > - **Gate:** unit (`v132_test.go`: every scorer weight on real
 >   fields; seeded determinism + count-prefix on the mix builder;
 >   artist-gap-3 property; the top-songs chain end-to-end — LF
 >   off → album order, LF mock on → LF rank order with
 >   non-local titles filtered; similar-v1 anchor-excluded/no
 >   dupes/deterministic/prefix) + m1 conformance legs on both
 >   engines (14-song pool-anchored similar, deterministic,
 >   count=5 prefix; top-songs album order 14, Artist X 1 song,
 >   unknown artist 70, no-artist empty) + m5 conformance phase
 >   4 on both engines (mock Last.fm returns a DIFFERENT rank
 >   order than the local catalog → getTopSongs emits the LF
 >   order with non-local entries filtered; a `track.getsimilar`
 >   match boosts its in-pool song to the front; request
 >   jsonl proves the LF calls; deterministic). m6 stays
 >   114/114 on both engines (regression).
 > + **delta v1.33** (2026-11-22, additive — AudioMuse-AI
 >   integration, tech-spec §13; the P2 remainder
 >   `getQuickPicks` is NOT in this delta):
 >
 > - **Routes** — `getSonicSimilarTracks` + `findSonicPath`
 >   (PermNone) are always registered. While no AudioMuse link
 >   exists (env/config or the DB row), both answer the plain
 >   mux 404 — no subsonic body, observationally identical to
 >   the route being absent. `sonicSimilarity` is advertised in
 >   `getOpenSubsonicExtensions` ONLY while linked.
 > - **Link** — one server-level row `audio_muse_link` (id=1).
 >   Resolution per request: `ONZOKU_AUDIOMUSE_URL` +
 >   `ONZOKU_AUDIOMUSE_API_TOKEN` (env/config) win, the DB row is
 >   the fallback. Admin `onzoku/integrations/audiomuse/link`
 >   health-checks the URL before storing (dead URL → 50,
 >   nothing stored); `unlink` deletes the row. `onzoku/
 >   integrations` reports `audioMuse {linked, username}` —
 >   username doubles as the endpoint URL; the panel renders
 >   the card from it. (Fixed while in the panel: the JS read
 >   `listenbrainz`/`audiomuse` where the payload keys are
 >   `listenBrainz`/`audioMuse` — the ListenBrainz status was
 >   therefore always rendered unlinked; and the extensions
 >   parse now matches the flat-array wire shape.)
 > - **ID mapping** — local track ↔ AudioMuse item_id via
 >   `/api/search_tracks` (ILIKE), filtered to the exact
 >   normTitle artist|title match (a single unambiguous
 >   candidate is taken). Results map back to the caller's
 >   visible LOCAL tracks only — an AudioMuse hit with no local
 >   counterpart is omitted, never invented.
 > - **`getSonicSimilarTracks`** — default count 10. Overscan
 >   3×count (min 30); the candidate SET is cached ~1 h keyed
 >   (item_id, overscan) — the expensive lookup, never the
 >   sampled queue. Mix = top quartile always included + uniform
 >   random from the rest, ordered by distance. similarity =
 >   1 − distance (metric verified live: `similar_tracks.
 >   distance` = 1 − cosine of the 200-dim embeddings). Anchor
 >   excluded. Local track absent from AudioMuse → 70; unknown
 >   id → 70; missing id → 10.
 > - **`findSonicPath`** — default count 25 (= max_steps).
 >   Non-local intermediate nodes are omitted (start/end kept);
 >   per-node similarity = 1 − cosine(node.embedding,
 >   start.embedding) — the find_path payload carries no
 >   per-node distance, and `total_distance` is a different
 >   metric, never a similarity source. start==end → 0
 >   (Dinosonic parity); no path → 70; unknown start → 70;
 >   missing param → 10.
 > - **Moods enrichment** — background pass (boot, scan
 >   complete, link — idempotent, no-op while unlinked):
 >   `/api/map` single top label per track → `scanner.
 >   AudioMuseMood` (genreMoods first, else the fixed table
 >   electronic/dance→energetic, indie/rnb/soul/"female
 >   vocalists"→mellow, 80s→nostalgic, chillout→chill; unmapped
 >   label → track untouched). Mapped tracks' `moods_json` is
 >   overwritten (AudioMuse precedence over AcousticBrainz /
 >   scanner values); affected albums recompute as the deduped
 >   track union.
 > - **Gate:** unit (`server/v133_test.go`: not-linked 404s +
 >   no advertisement + status; link/unlink with a dead URL
 >   rejected; local mapping / order / similarity /
 >   count-prefix / candidate cache on the mock; path shape +
 >   per-node similarity vs known vectors + all four error
 >   codes; `scanner/v133_test.go`: the mood table +
 >   enrichment overwrite / untouched / album union) + new
 >   `v133-pass.sh` / `v133-pass-pg.sh` conformance legs, 39
 >   checks each on both engines (ports 4350/4351 sqlite,
 >   4360/4361 pg) + m7 integrations exact-match updated for
 >   the `audioMuse` field. m1/m5/m6 regressions stay green.
> + **delta v1.34** (2026-11-22, additive — displayComposer
 >   formatting):
 >
 > - **`displayComposer` follows the display-credit rule.** It was
 >   the raw COMPOSER tag — a multi-writer string (e.g. Amazon
 >   Music exports every writer into one `;`-separated COMPOSER
 >   tag) rendered unsplit. Now each COMPOSER value splits on
 >   artistSeparators (`;` / `/`), trims, dedupes
 >   case-insensitively (first occurrence wins), and formats like
 >   DisplayArtist / DisplayAlbumArtist — single name as-is, else
 >   "A, B & C". Absence stays empty (no placeholder). Both commit
 >   sites (batch scan + single-file ingest/upload) go through
 >   `parseFile`, so both are covered. Existing rows reformat on a
 >   FORCE rescan (incremental scans skip unchanged files).
 > - **Gate:** unit (`TestComposerNames`: multi-writer split,
 >   dedupe, trim, absent → empty, `formatDisplayNames`
 >   single/two/three) + fixture COMPOSER is now
 >   "Composer One; Composer Two" — the m1 conformance legs assert
 >   "Composer One & Composer Two" on both engines (m1 64/64
 >   sqlite + pg).
> + **delta v1.35** (2026-11-23, additive — `getTranscodeStream`,
 >   completing the transcoding extension):
 >
 > - **The decision mints the token.** `getTranscodeDecision`
 >   always carries `transcodeParams` whenever it decides a
 >   transcode (classic params, stored pref, and the ClientInfo
 >   body path alike). The token is an opaque
 >   `payload.signature` string (base64url, no padding): the
 >   payload is a signed JSON claim `{mediaId, mediaType,
 >   profileId, format, bitrate, exp}` and the signature is
 >   HMAC-SHA256 over the payload, keyed from the master key with
 >   a domain separator (`sha256(masterKey + "\x00onzoku:
 >   transcode-params:v1")`), so token MACs are not
 >   interchangeable with password ciphertexts. TTL 15 minutes —
 >   the token pins (media, profile) at decision time; a stale
 >   decision is a wrong stream. Mint failure leaves the field
 >   empty (the decision stands, the token is an optimization).
 >   `mediaType=podcast` decisions resolve the episode's
 >   downloaded media file to its track row (undownloaded episodes
 >   have no media — a real absence, not a synthetic one).
 > - **`/rest/getTranscodeStream.view`** (PermStream) exchanges the
 >   token for the raw encoded stream: verifies signature + TTL,
 >   cross-checks any client-supplied `mediaId`/`mediaType`
 >   against the claim (a mismatched replay → 400), maps the
 >   spec's `offset` (seconds) onto the existing seek path, and
 >   runs the existing transcoder pool (singleflight, on-disk LRU
 >   cache, SIGPIPE kill) + Range/206 machinery. Per the spec the
 >   errors are plain HTTP codes with a message body — no subsonic
 >   envelope on a stream route: 400 malformed/unknown profile,
 >   404 media gone, 410 expired token. A deleted profile row
 >   inside the TTL falls back to the claim's format/bitrate (the
 >   decision already proved the profile existed).
 > - **Advertisement:** `getOpenSubsonicExtensions` lists
 >   `transcoding` v1 unconditionally.
 > - **Gate:** unit (`server/v135_test.go`: mint/parse round-trip
 >   song+podcast, TTL enforcement via back-dated mint, six
 >   tamper shapes, hand-signed bad claims, handler pre-stream
 >   error paths) + m3 conformance phase 10 (items 15–22) on both
 >   engines — decision mints on both param paths, extension
 >   advertised, token → 200 mp3 @ ~320k, Range → 206 exact
 >   1000-byte slice with correct Content-Range, tampered → 400,
 >   independently-signed expired token → 410, missing → 400
 >   (m3 62/62 sqlite + pg).
 >
 > + **delta v1.37** (2026-11-23, additive — public cover art for
 >   shares, `publicCover.view`):
 >
 > - **Unauthenticated cover endpoint.** `GET
 >   /rest/publicCover.view?share=<id>&id=<coverArt>&size=<n>&pass=<pw>`
 >   serves the cover art of a share's entries to anyone holding the
 >   share URL — no subsonic auth (it is a `.view` plain-HTTP route,
 >   same family as `shareStream.view`). The `id` is the standard
 >   `coverArt` id and must **belong to the share**: `mf-` the shared
 >   track itself; `al-`/`al-…-d<n>` the album (or disc) of a shared
 >   track; `ar-` the artist of a shared track; `ir-` impossible
 >   (shares carry tracks only — a real absence). Ids are resolved
 >   under the share OWNER's user id via the shared
 >   `resolveCoverPath` (the same resolver `getCoverArt` uses,
 >   factored out of `getCoverArtHandler` — behavior unchanged). A
 >   cover the share does not reach stays a plain **404** — no
 >   placeholder pixels (REAL REAL OUTPUTS). `pass` is required when
 >   the share is password-protected (wrong/missing → 400); the
 >   share page carries it on the `<img>` URL.
 > - **Sizing + cache.** An empty/absent `size` serves the stored
 >   bytes as-is. A numeric `size` is a one-shot ffmpeg
 >   `scale=n:n` (tmp file with the real extension — ffmpeg picks
 >   the muxer from the filename — then atomic rename) into the
 >   on-disk cache `<data>/cache/public_covers/<id>_<size>.<ext>`,
 >   plus an in-memory entry keyed `pub:<id>:<size>` in the existing
 >   image cache. No ffmpeg (or a failed resize) → the original
 >   bytes, never an error. Every 200 carries
 >   `Cache-Control: public, max-age=86400` (the bytes are
 >   immutable per (id, size); the share page is the only thing that
 >   changes). Errors are plain HTTP — 400 missing `share`/`id` or
 >   wrong password, 404 unknown/expired share or cover not in the
 >   share — no subsonic envelope on a plain-HTTP route.
 > - **The share page renders the covers.** Each `share_page.html`
 >   entry gains a 40px `<img>` (lazy) whose `src` is the absolute
 >   `publicCover.view` URL for `mf-<trackId>` — embedded only when
 >   the entry actually carries an embedded cover (absence stays
 >   absent; a cover-less entry gets no `<img>`, not a grey box).
 >   Password-protected shares get `&pass=<pw>` appended when the
 >   page was unlocked with the password.
 > - **Reference:** Dinosonic's `publicCover` route
 >   (`dinosonic/src/client/api/index.ts`, share-page `metaImageUrl`
 >   wiring) — same shape (share-scoped, password-gated, sized),
 >   with the 404-on-absence rule instead of a default image.
 > - **Gate:** unit (`server/v137_test.go`: shared-track 200 +
 >   fixture bytes + headers, page `<img>` for covered entries only,
 >   404s for not-in-share/other-album/ir-/unknown-share, expired
 >   share 404, missing params 400, password gating 400/400/200 +
 >   page pass-through, `al-`/`ar-` membership resolution, resize
 >   path with a fake ffmpeg asserting exactly one invocation for
 >   two requests + the disk-cache file) + `docs/conformance/
 >   v137-pass.sh` / `v137-pass-pg.sh` on both engines (32/32 each:
 >   bytes == the fixture `cover.png` via `cmp`, page img rows, all
 >   absence 404s, album + artist covers, password gating,
 >   `size=128` → real ffmpeg 128×128 by ffprobe, exactly one
 >   resize, second request cached).
  >
  > + **delta v1.39** (2026-11-23, additive — Last.fm loved-track
  >   sync):
  >
  > - **One-way pull: remote loved → local star.** For each linked
  >   user the server sweeps Last.fm `user.getLovedTracks` (200/page —
  >   the API's page cap — a short page ends the set) and stars the
  >   matching local tracks. Matching is normalized artist|title
  >   (lower + trim, the scrobble-boost normalization) over the
  >   user's VISIBLE tracks, O(n)+O(m); on duplicate local rows the
  >   first in sort order wins. Absence stays absent — unmatched
  >   remote tracks cost nothing local.
  > - **Triggers.** Linking (the web-auth callback) starts the first
  >   sweep in the background. `POST
  >   /rest/onzoku/integrations/lastFm/sync` (PermAdmin; admin may pass
  >   `user=`) re-triggers idempotently — an in-flight sweep is left
  >   running, the response is the current sync state. Unlinked → 404;
  >   Last.fm unconfigured → 401. Optionally, `ONZOKU_LASTFM_SYNC_AFTER_SCAN`
  >   re-sweeps every linked user after a library scan (new files may
  >   match previously-unmatched remote tracks).
  > - **Add-only vs mirror.** Default is add-only: the sweep only
  >   ever stars. `ONZOKU_LASTFM_SYNC_MIRROR=true` also clears local
  >   stars that the sync set manages — the set is `lastfm_sync_track`,
  >   the exact rows the sweep starred, so a manual star the sync
  >   never touched survives. Mirror re-sweeps from page 0 (it needs
  >   the complete remote set); add-only resumes at the persisted
  >   `next_page`.
  > - **Budget: shared rate + persisted daily quota.** Every
  >   sk-signed Last.fm call (scrobble, love, loved-sync page fetch —
  >   the outbox traffic is covered by the same path) charges exactly
  >   one unit of the persisted 500/day counter, keyed
  >   `sha256(session key)` + UTC day, BEFORE the request is sent —
  >   the 501st call never leaves the server. A sweep that hits the
  >   budget stops at the page boundary with progress persisted
  >   (`next_page`, running `total`), does NOT stamp
  >   `lastSyncedAt` (a partial run is not a completed sync), and the
  >   next run after the day rolls over RESUMES at `next_page`,
  >   carrying the counted total forward. The shared API key is also
  >   rate-limited server-wide by a token bucket (default 1 req/s,
  >   `ONZOKU_LASTFM_RATE`, 0 = off) — one in flight at a time.
  > - **Schema:** `lastfm_sync` (one row per linked user:
  >   `next_page`, `total`, `syncing`, `first_synced_at`,
  >   `last_synced_at`), `lastfm_sync_track` (the sync set:
  >   user + track, what mirror mode may unstar), `lastfm_quota`
  >   (`sk`, `day`, `used`). Unlink drops all three rows; the stars
  >   themselves survive — unlink is not an unstar.
  > - **Panel.** The integrations panel gains `lastFmSync`
  >   (`linked`, `username`, `syncing`, `total`, `nextPage`,
  >   `firstSynced`, `lastSynced`) with a "Sync loved tracks" button
  >   on the linked Last.fm row; progress is pollable while `syncing`
  >   is true.
  > - **Config:** `ONZOKU_LASTFM_SYNC_MIRROR`,
  >   `ONZOKU_LASTFM_SYNC_AFTER_SCAN`, `ONZOKU_LASTFM_RATE` (file
  >   symmetry: `lastfm.syncMirror` / `lastfm.syncAfterScan` /
  >   `lastfm.rate`).
  > - **Gate:** unit (`integrations/lastfm_sync_test.go`: rate
  >   limiter spacing + cancel, quota 500 boundary + day rollover +
  >   per-sk independence, norm matching with non-matches skipped,
  >   quota stop at the page boundary with cursor + total persistence
  >   and resume at the persisted page, mirror clearing only the sync
  >   set, add-only never unstars, no-link no-op) +
  >   `docs/conformance/v139-pass.sh` / `v139-pass-pg.sh` on both
  >   engines (43/43 each: web-auth link + bad/good state,
  >   auto-sweep of a 202-track remote set spanning the 200/page cap,
  >   exactly the 4 matched local tracks starred with the duplicate
  >   resolved to one row, quota 3→5→501→1 across the
  >   re-sweep/exhaust/rollover, page-sequence proof from the mock's
  >   signed request log (incl. 1 req/s spacing), partial-run
  >   no-stamp, resume from the persisted page, unlink cleanup with
  >   stars surviving).
  >
  > + **delta v1.40** (2026-11-23, additive — Last.fm artist-info
  >   enrichment):
  >
  > - **What is enriched.** For each artist the server calls Last.fm
  >   `artist.getInfo` + `artist.getSimilar` (both public,
  >   api_key-only methods) and writes the REAL returned values onto
  >   the artist row: `biography` (rune-truncated to the column width
  >   `varchar(255)` — no DDL change), `external_url` (the Last.fm
  >   page URL), `mbz_artist_id`, `similar_artists` (names, raw), and
  >   stamps `external_info_updated_at`. A real empty similar set
  >   (API error 7) overwrites with `[]`. Absence stays absent — a
  >   not-found artist (API error 6) settles as `missing` and the row
  >   is left byte-for-byte untouched; a transient failure leaves the
  >   artist pending for the next run.
  > - **Image gap-fill.** The largest image tier is downloaded to
  >   `$DATA/art/artist/<id>.<ext>` (atomic tmp+rename, 10 MiB cap)
  >   ONLY when `large_image_url` is empty or the file is gone. The
  >   scanner's cover always wins — an existing valid file is never
  >   replaced.
  > - **Budget: public calls, no quota charge.** These methods carry
  >   api_key only (no `sk`, no `api_sig`), so the persisted 500/day
  >   authenticated-call counter is NEVER charged; the shared 1 req/s
  >   token bucket (`ONZOKU_LASTFM_RATE`) applies like every other
  >   Last.fm call.
  > - **Triggers.** (1) Post-scan pass, config-gated
  >   `ONZOKU_LASTFM_ARTISTINFO_AFTER_SCAN` — after a scan completes the
  >   engine walks every pending artist. (2) Lazy: `getArtistInfo` /
  >   `getArtistInfo2` on an artist with no recorded attempt enqueues
  >   a single-artist background run — the first call returns the
  >   local state, the next returns the real data. (3) Admin `POST
  >   /rest/onzoku/integrations/lastFm/artistInfo` (PermAdmin): no
  >   `artist=` → full pass; `artist=<name>` → that one artist.
  >   Requires only Last.fm to be enabled. An in-flight pass is left
  >   running; settled artists are never re-fetched.
  > - **Schema:** `lastfm_artist_info` (`artist_id` PK, `status`
  >   `ok`/`missing`, `updated_at`) — no row = pending, resumable
  >   across restarts; both engines (SQLite migration 018, PG DDL).
  > - **Panel.** The integrations panel gains `artistInfo`
  >   (`enabled`, `running`, `total`, `enriched`, `missing`) with an
  >   "Artist info" row on the linked Last.fm line; progress is
  >   pollable while `running` is true.
  > - **Config:** `ONZOKU_LASTFM_ARTISTINFO_AFTER_SCAN` (file
  >   symmetry: `lastfm.artistInfoAfterScan`).
  > - **Gate:** unit (`integrations/lastfm_artist_info_test.go`:
  >   pass settlement with real fields, transient → stays pending →
  >   retry, scanner cover never replaced, bio rune-truncation at
  >   255, lazy Enqueue no-ops, disabled no-op) +
  >   `docs/conformance/v140-pass.sh` / `v140-pass-pg.sh` on both
  >   engines (51/51 each: auto post-scan pass settles enriched=2 /
  >   missing=3 with the real mock bio/URL/mbid/similar byte-for-byte,
  >   missing rows untouched, gap-fill file with the mock's exact
  >   bytes and the scanner cover winning, getArtistInfo(2) real
  >   fields with similar names resolved to real rows only,
  >   getCoverArt ar- bytes, quota untouched, exact mock call
  >   sequence with no api_sig/sk and 1 req/s spacing, idempotency,
  >   fresh-boot lazy enqueue settling in the background,
  >   per-artist trigger settling a missing artist).
  >
  > + **delta v1.41** (2026-11-23, **fix** — info endpoints emit
  >   fetchable image URLs, getAlbumInfo is no longer a stub):
  >
  > - **Fetchable URLs, never server paths.** `getAlbumInfo` /
  >   `getAlbumInfo2` / `getArtistInfo` / `getArtistInfo2` now emit
  >   the `*ImageUrl` fields as absolute
  >   `http://<host>/rest/getCoverArt?id=...` URLs (built from the
  >   request host) instead of the stored server-local file paths —
  >   a client can GET them. Albums get one URL per STORED tier
  >   (`size=120` / `220` / `384`, the scanner's materialized
  >   tiers); artist covers are single-tier (no `size`). Unstored
  >   tiers are omitted — absence stays absent.
  > - **`getAlbumInfo` (1) is real.** It was an empty stub; it now
  >   serves the same stored fields as `getAlbumInfo2` (notes from
  >   the description tag, stored `musicBrainzId`, per-tier image
  >   URLs) — Onzoku stores no similar-album set, so that is the only
  >   2-exclusive field.
  > - **`ar-`/`al-` id prefixes.** Both artist-info handlers now
  >   accept the spec's `ar-<id>` form (they only resolved bare ids
  >   / names before); the album handlers already accepted `al-<id>`.
  > - **Gate:** unit (`v141_test.go`: all three stored tiers → three
  >   fetchable URLs + notes, unstored tiers omitted, no-cover row
  >   emits no URLs, artist cover → `ar-` URL / omitted when absent,
  >   `getAlbumInfo` 1 == 2 fields) + both `v140-pass*.sh` conformance
  >   legs (55/55 each, +4: getArtistInfo `largeImageUrl` is the
  >   getCoverArt URL, getAlbumInfo2 emits one URL per stored tier,
  >   `size=120` serves the stored 120-tier bytes, cover-less album
  >   omits the fields).
  >
  > + **delta v1.42** (2026-11-23, additive — Last.fm album-info
  >   enrichment):
  >
  > - **What is enriched.** For each album the server calls Last.fm
  >   `album.getInfo` (public, api_key-only) and writes the REAL
  >   returned values onto the album row: `description` (the
  >   undocumented `wiki.summary`, rune-truncated to the column width
  >   `varchar(255)` — and ONLY when the album currently has no
  >   description), `external_url` (the Last.fm page URL — a new
  >   column mirroring the artist naming, never `last_fm_url`),
  >   `mbz_album_id` (gap-fill only when empty; a stored MusicBrainz
  >   id is never overwritten). The call queries by `mbid` when the
  >   row carries one, else by `artist`+`album`. Absence stays absent
  >   — an album Last.fm does not know (API error 6, or a 200 with an
  >   empty album object) settles as `missing` and the row is left
  >   byte-for-byte untouched; a transient failure leaves the album
  >   pending for the next run.
  > - **Image gap-fill.** The largest image tier is downloaded to
  >   `$DATA/art/album/<id>.<ext>` (atomic tmp+rename, 10 MiB cap)
  >   ONLY when the album has no stored cover from any source
  >   (embedded, folder, CAA or a prior gap-fill — any of the tier
  >   files or the canonical present). One canonical file is written
  >   and referenced by all three tier URLs via the existing
  >   `SetAlbumCover(..., source="lastfm")` path; `resolveAlbumCover`
  >   keeps it (the default branch preserves a `lastfm` cover whose
  >   files are intact), and the scanner's orphan cleanup keeps
  >   referenced files. The scanner's cover always wins.
  > - **API surface.** `getAlbumInfo` / `getAlbumInfo2` emit
  >   `lastFmUrl` (the stored page URL) alongside the existing
  >   `notes` / `musicBrainzId` — all real stored fields, no
  >   fabrication.
  > - **Budget: public calls, no quota charge.** `album.getInfo`
  >   carries api_key only (no `sk`, no `api_sig`), so the persisted
  >   500/day authenticated-call counter is NEVER charged; the shared
  >   1 req/s token bucket (`ONZOKU_LASTFM_RATE`) applies like every
  >   other Last.fm call.
  > - **Triggers.** (1) Post-scan pass, config-gated
  >   `ONZOKU_LASTFM_ALBUMINFO_AFTER_SCAN` — after a scan completes the
  >   engine walks every pending album. (2) Lazy: `getAlbumInfo` /
  >   `getAlbumInfo2` on an album with no recorded attempt enqueues a
  >   single-album background run — the first call returns the local
  >   state, the next returns the real data. (3) Admin `POST
  >   /rest/onzoku/integrations/lastFm/albumInfo` (PermAdmin): no
  >   `album=` → full pass; `album=<name>` → that one album. Requires
  >   only Last.fm to be enabled. An in-flight pass is left running;
  >   settled albums are never re-fetched.
  > - **Schema:** `lastfm_album_info` (`album_id` PK, `status`
  >   `ok`/`missing`, `updated_at`) — no row = pending, resumable
  >   across restarts — plus `album.external_url`; both engines
  >   (SQLite migration 019, PG DDL).
  > - **Panel.** The integrations panel gains `albumInfo`
  >   (`enabled`, `running`, `total`, `enriched`, `missing`) with an
  >   "Album info" row; progress is pollable while `running` is true.
  > - **Config:** `ONZOKU_LASTFM_ALBUMINFO_AFTER_SCAN` (file symmetry:
  >   `lastfm.albumInfoAfterScan`).
  > - **Gate:** unit (`integrations/lastfm_album_info_test.go`: pass
  >   settlement with real fields, no-summary row stays
  >   description-less, transient → stays pending → retry, scanner
  >   cover never replaced, notes rune-truncation at 255, mbid
  >   precedence, lazy Enqueue no-ops, disabled no-op) +
  >   `docs/conformance/v142-pass.sh` / `v142-pass-pg.sh` on both
  >   engines (45/45 each: auto post-scan pass settles enriched=2 /
  >   missing=1 with the real mock notes/URL/mbid byte-for-byte,
  >   missing rows untouched, gap-fill file with the mock's exact
  >   bytes and the scanner cover winning, getAlbumInfo(2) real
  >   notes/musicBrainzId/lastFmUrl, getCoverArt al- bytes, quota
  >   untouched, exact mock call sequence with no api_sig/sk and 1
  >   req/s spacing, idempotency, fresh-boot lazy enqueue settling in
  >   the background, per-album trigger settling a missing album).
  >
  > + **delta v1.43** (2026-11-24, **fix** — admin panel: editable
  >   per-user roles, empty user list, non-admin "Forbidden"):
  >
  > - **Editable roles.** The Users table rendered roles as a read-only
  >   text column and only exposed the library-access checkboxes, even
  >   though `updateUser` already accepts every role flag
  >   (`user_management_handlers.go`). The Roles column is now a set of
  >   editable checkboxes — all 12 flags `updateUser` accepts (admin,
  >   settings, stream, download, upload, playlist, coverArt, comment,
  >   podcast, share, jukebox, videoConv) — and the per-row Save sends
  >   every role flag (`true`/`false`) together with the checked library
  >   set in a single `updateUser` call. The handler's existing
  >   `auth:user:` / `api_user:` cache invalidation makes it live on the
  >   user's next request.
  > - **Empty user list.** `ensureUsers` read the `getUsers` response at
  >   `subsonic-response.user`, but `getUsersHandler` emits it at
  >   `subsonic-response.users.user` (`resp.Users`, marshalled
  >   `json:"users"`) — so the panel always rendered an empty table and
  >   a freshly created user never appeared. It now reads the correct
  >   path.
  > - **Non-admin "Forbidden".** The panel page is unauthenticated and
  >   the login gate called `ping` (PermNone), which succeeds for any
  >   authenticated user — so a non-admin was let in and then hit
  >   "Forbidden" (60) on every tab; the login button's code-60 "not an
  >   admin" branch was dead. Login and the auto-login path now call
  >   `getUsers` (PermAdmin), verifying credentials AND admin in one
  >   call (40/44 = bad creds, 60 = valid non-admin, ok = admin);
  >   non-admins are stopped at the login form with "This account is not
  >   an admin."
  > - **Gate:** `node --check` on the panel plus the full gate green
  >   (build / vet / gofmt / node / `go test -tags sqlite_fts5
  >   ./...`, 12 packages ok). No REST contract, schema, or backend
  >   change; no new conformance legs — the `getUsers` / `updateUser`
  >   REST surface is unchanged.
  >
  > + **delta v1.44** (2026-11-24, **fix** — admin panel: open to ANY
  >   authenticated user; the user-level tabs are self-scoped, not
  >   admin-only):
  >
  > - **Login model.** The v1.43 single-`getUsers` gate locked every
  >   non-admin out at the login form, but the user-level tabs
  >   (Upload, Lyrics, Integrations) are per-user features, not admin
  >   features. Login now runs the panel's two-probe sequence: `ping`
  >   (PermNone) verifies the stored credentials (40/44 = bad creds,
  >   the form stays), then `getUsers` (PermAdmin) classifies the
  >   account — ok = admin, 60 = valid non-admin (the panel signs in
  >   either way). The auto-login boot path runs the same two probes.
  > - **Tab gating (frontend only, no new contract).** The five
  >   server-level tabs (Overview, Scan, Users, Keys, Logs) are marked
  >   `data-admin` and hidden for non-admins; a non-admin lands on
  >   `#/upload`. Reaching a hidden tab by hash shows an "Admin only"
  >   notice. Every per-endpoint permission is still enforced by the
  >   API — the frontend hides, the server scopes.
  > - **onzoku/scan is open, scoped per action (PermAdmin → PermNone).**
  >   `status` / `trigger` / `pause` stay admin-only (60 for a
  >   non-admin). `force` additionally admits the OWNER of a named
  >   library: a non-admin may force exactly one target — their own
  >   private upload library — and the ownership check precedes the
  >   library lookup (unknown or someone else's id → 60, never a
  >   whole-server force). The status/force payload for a non-admin is
  >   owner-scoped: it carries only the rows of libraries that account
  >   actually owns (real rows; every other library is omitted, never
  >   synthesized).
  > - **The per-user integrations surface is open (PermAdmin →
  >   PermNone).** `onzoku/integrations` (status), `lastFm/link`,
  >   `lastFm/unlink`, `lastFm/sync`, `listenBrainz/link`,
  >   `listenBrainz/unlink`: `onzokuResolveUser` now admits a non-admin
  >   targeting their OWN account (no `user=` param) and still
  >   answers 60 when a non-admin names anyone else. The library-wide
  >   enrichment triggers `lastFm/artistInfo` / `lastFm/albumInfo`
  >   stay PermAdmin. `onzoku/server`, `onzoku/library`, `onzoku/lyricsTrace`
  >   stay PermAdmin.
  > - **Panel surfaces per role.** Upload tab: a non-admin lists their
  >   own upload library from the existing self-scoped `onzoku/uploadLibrary`
  >   status (no payload until the first upload — absence is real),
  >   the per-row Scan button is the owner force above, and
  >   Visible-to-all / Private go through `onzoku/uploadLibrary`
  >   `share` / `unshare`; Remove stays admin. Integrations tab: no
  >   user picker for non-admins (every action targets the current
  >   user), the Artist/Album info rows render "library-wide (admin)"
  >   with no button. Lyrics tab: search and the per-account source
  >   preference stay open (both PermNone); the provider-chain Trace
  >   (PermAdmin `onzoku/lyricsTrace`) renders a muted note instead of
  >   a button.
  > - **Gate:** unit (`v144_test.go`: `TestPanelNonAdminSurface` —
  >   the two-probe classification, every admin-only surface 60, scan
  >   per-action scoping, integrations self vs `user=`, route-open
  >   proof via 50-not-60; `TestPanelNonAdminUploadForce` — the real
  >   upload lands in the caller's own private library, the status
  >   row is the real row, force is owner-only and owner-scoped, the
  >   admin still sees every row) +
  >   `docs/conformance/v144-pass.sh` / `v144-pass-pg.sh` on both
  >   engines (30/30 each: the non-admin is created through the real
  >   `createUser` REST call, then probed through the same two-probe
  >   login the panel uses; every admin-only route stays 60, the
  >   upload round-trip is real, the force payload is exactly the
  >   owner's row, the admin is untouched end-to-end). No schema
  >   change.
  >
  > + **delta v1.45** (2026-11-24, **fix** — createUser: a "visible
  >   to all" upload library is inherited by users created AFTER it
  >   was shared; no re-sharing by hand):
  >
  > - **The gap.** v1.28 `createUser` auto-granted only the SHARED
  >   (no-owner) libraries and skipped every owned upload library —
  >   even one the owner had already set "visible to all" via
  >   `onzoku/uploadLibrary share` (v1.31: an access row for every
  >   user). A newly created user never saw it until someone
  >   re-granted it.
  > - **The fix.** createUser snapshots the library list AND the user
  >   set BEFORE the user insert, then grants the new user every
  >   existing library that is either no-owner (v1.28, unchanged) or
  >   owned with an access row held by EVERY pre-existing user
  >   (visible-to-all, v1.31 semantics). The pre-insert snapshot is
  >   what makes the check exact: N rows compared against the N
  >   existing users, not the N+1 that includes the new user.
  >   Private and partially-shared libraries stay manual.
  > - **Semantics.** Global visibility follows the user set: a
  >   library marked visible to all is visible to everyone created
  >   after the mark. Unshare is unchanged (v1.31: strips back to
  >   the owner, existing non-owners lose access too). The rule is
  >   evaluated at creation time against the current state —
  >   re-share after an unshare means the NEXT new user inherits
  >   again.
  > - **Gate:** unit (`v145_test.go`: `TestCreateUserInheritsVisible
  >   Libraries` — a real upload lands in the owner's private
  >   library, the owner share is the real v1.31 endpoint, a user
  >   created after the share sees the real library row in
  >   getMusicFolders and streams the real track; while private the
  >   next user sees nothing and getSong → 70; unshare strips the
  >   inherited row (owner-only); re-share + next user re-inherits)
  >   + `docs/conformance/v145-pass.sh` / `v145-pass-pg.sh` on both
  >   engines (12/12 each, ports 4402/4403: the admin's own real
  >   upload, the real share/unshare endpoints, three users created
  >   through the real `createUser` REST call at three different
  >   visibility states, plus the v1.28 baseline — plain shared
  >   (no-owner) fixture libraries still auto-grant, guarded
  >   non-vacuous). No schema change.
  >
  > + **delta v1.46** (2026-11-24, **fix** — spec-audit sweep: every
  >   remaining gap between the OpenSubsonic contract and the wire,
  >   verified against the full endpoint dump; systemic "honest
  >   semantics" pass over dormant stubs):
  >
  > - **Systemic — missing REQUIRED parameter → 10** (was ok/70):
  >   stream, download, getSimilarSongs, getSimilarSongs2, search2,
  >   search3 (the `query`/`q` alias pair: absent → 10, empty value
  >   still valid for search3 sync), getCoverArt,
  >   deletePodcastChannel, deletePodcastEpisode.
  > - **Systemic — swallowed DB errors** now surface as error 0
  >   instead of an empty ok: getMusicFolders, getGenres, getArtist,
  >   getAlbum, getSong, getIndexes, getArtists, getArtistInfo(2),
  >   getAlbumInfo(2), getShares, getInternetRadioStations,
  >   search2/3 (all three FTS sections).
  > - **Jukebox (jukeboxControl) — real in-memory state.** New
  >   `internal/server/jukebox.go`: mutex-guarded queue, current
  >   index, play flag, position, gain. All 11 spec actions —
  >   get, status (1.7.0), set, start, stop, skip, add, clear,
  >   remove, shuffle, setGain — operate on and return that state;
  >   missing action/index/gain → 10, unknown track id or
  >   out-of-range index → 70. `gain` is stored 0..1 and emitted as
  >   `volume`, an integer percentage 0..100 (never a raw gain).
  >   Onzoku still has no host audio — the state is real, nothing is
  >   audible, and nothing pretends otherwise.
  > - **User management.** getUser: non-admin may fetch only their
  >   own account (someone else's → 403). createUser / updateUser /
  >   changePassword: `enc:` (hex) passwords are decoded before
  >   encryption at rest (new `subsonic.DecodePasswordInput`). Roles
  >   are parsed strictly: a present-but-malformed role bool → 10;
  >   an absent role keeps the default (stream + settings on, rest
  >   off) — the old "absent means flip" is gone. `musicFolderId`
  >   on create/update grants real library access. changePassword
  >   admits self-or-admin.
  > - **getNowPlaying** emits the two spec-required fields:
  >   `minutesAgo` (real, from the queue's changed timestamp) and
  >   `playerId` (stable per-user FNV-1a derivation — one "player"
  >   per user, never invented per call).
  > - **getStarred / getStarred2**: full artist/album/song
  >   resolution; getStarred2 additionally honours `musicFolderId`
  >   (album filter).
  > - **Album lists.** getAlbumList / getAlbumList2 validate `type`
  >   against the 10 spec types (unknown → 10, was 70), apply
  >   fromYear/toYear (byYear) and genre (byGenre) conditionally;
  >   the sort map gained byyear and bygenre. getSongsByGenre:
  >   missing `genre` → 10.
  > - **Lyrics.** getLyrics emits the spec's single `lyrics` object;
  >   getLyricsByArtist keeps `lyricsList` (shared
  >   `respondLyricsByArtist(w, r, artist, title, single)`).
  > - **Chat.** getChatMessages attaches `chatMessages` to the
  >   response (was a bare ok with the data discarded); missing
  >   `id` → 10 on both get and add.
  > - **Bookmarks / queue.** getPlayQueueByIndex emits the spec
  >   element `playQueueByIndex` (not `playQueue`) and derives
  >   `currentIndex` from the current song id when the queue
  >   predates index tracking. createBookmark: `position` is
  >   int64 (parse error → 10), upsert resets `created`.
  > - **Podcasts.** createPodcastChannel takes `url` (`id` kept as
  >   compat alias). getPodcasts: `includeEpisodes` defaults TRUE
  >   (the spec default; the old false hid every episode),
  >   malformed → 10. deletePodcastChannel / deletePodcastEpisode:
  >   missing id → 10, unknown id → 70 (was ok for anything).
  > - **hls.m3u8 / getCaptions — honest stubs.** id required → 10,
  >   unknown id → 70, else 70 with a descriptive message (Onzoku
  >   does not segment); getCaptions `format` validated srt|vtt.
  > - **Scrobble.** `id` required (zero ids → 10); one unknown id
  >   no longer aborts the batch — the rest are processed and the
  >   batch answers 70 afterwards (both submission paths); bad
  >   `time` values skipped per id; stats write errors propagate.
  > - **Playlists.** createPlaylist with an existing `playlistId`
  >   updates (owner check, rename, full track replacement).
  >   updatePlaylist: malformed `public` → 10, errors surfaced.
  >   Track updates no longer wipe stored name/comment/public.
  > - **Shares / radio.** updateShare / deleteShare: only the
  >   creator or an admin may touch a share (foreign → 70).
  >   updateInternetRadioStation no longer wipes
  >   name/streamUrl/homepageUrl on a partial update.
  > - **Browsing.** getIndexes: `lastModified` is the real max of
  >   the folder rows' modified_at (epoch 0 when empty — not
  >   "now") and `ifModifiedSince` is honoured (classic).
  >   getArtists: index buckets by RUNE (`indexLetter`), so
  >   non-ASCII names land in their real bucket. getArtistInfo(2)
  >   similar-artists: `count` + `includeNotPresent` honoured;
  >   stored names resolve to real artist rows, and only when
  >   includeNotPresent is set do unresolved names appear as
  >   name-only entries (real name, id absent — not invented).
  >   getAlbumInfo(2): accepts an album id OR a song id (song →
  >   its album); unknown → 70.
  > - **Search.** search3: missing query → 10; the empty-query
  >   sync path is now a DETERMINISTIC flat listing (paged,
  >   alphabetical — not random), so paged sync is stable.
  >   search2 / search3: 1.12.0+ `musicFolderId` filters albums to
  >   one library (access-checked); AlbumID3 gained
  >   `musicFolderId` (populated in ToAPI).
  > - **Stream / download.** stream: missing id → 10;
  >   `estimateContentLength=true` (1.8.0+) sets the estimated
  >   Content-Length on transcoded full streams as an upper bound
  >   (duration × effective kbps × per-format overshoot scale —
  >   opus 1.25 … mp3 1.02, see m3-transcode.md §2.13), so clients
  >   prefetch the whole live encode; default stays chunked.
  >   Seek semantics fixed the same delta: the byte→time seek map now
  >   inverts the scaled rate (seeks no longer land scale× late / past
  >   EOF), an open-ended Range 206 stays chunked with Content-Range
  >   only (the tail re-encode emits the final frame even for a
  >   one-byte request, which aborted a declared-length connection),
  >   and a Range at/past the declared total → 416 `bytes */total`.
  >   download: missing id → 10, and it now serves the
  >   ORIGINAL file — the endpoint takes no transcode parameters,
  >   so the old transcode-decision path could have handed back a
  >   re-encode under the original name.
  > - **getLicense — honest.** Onzoku is self-hosted: `valid=true`
  >   and nothing else. The invented email / 0000-00-00 expiry
  >   fields are gone (the spec requires only `valid`).
  > - **Config symmetry.** config.example.json and the test env
  >   list now cover the remaining `ONZOKU_*` vars: ONZOKU_DB,
  >   ONZOKU_DB_DSN, ONZOKU_SCAN_BATCH, ONZOKU_TRANSCODE_WORKERS,
  >   ONZOKU_UPLOAD_MAX_UNPACKED_MB, ONZOKU_LASTFM_ALBUMINFO_AFTER_SCAN,
  >   ONZOKU_AUDIOMUSE_URL, ONZOKU_AUDIOMUSE_API_TOKEN; the file side
  >   gains `upload.maxUnpackedMB`, the lastfm sync flags + rate,
  >   and the `audiomuse` section (the struct fields all existed —
  >   only the example and test env lagged).
  > - **Gate:** unit (`v146_test.go`: `TestJukeboxControlStateMachine
  >   V146` — the full action matrix incl. gain 0.5 → volume 50,
  >   out-of-range 10/70 split; `TestMissingRequiredParamsV146` —
  >   nine endpoints → 10; `TestDeletePodcastUnknownV146`;
  >   `TestGetLicenseHonestV146` — nothing invented;
  >   `TestGetNowPlayingRequiredFieldsV146` — playerId stable;
  >   `TestGetPlayQueueByIndexElementV146` — element name +
  >   derived index) + full gate green (build / vet / gofmt / node
  >   / `go test -tags sqlite_fts5 ./...`, 12 packages ok) +
  >   conformance legs on both engines. No schema change.
  >
  > + **delta v1.47** (2026-11-25, **fix** — Feishin client
  >   compatibility: the three real failures the Feishin client
  >   (OpenSubsonic 1.16.1) exposed in the wild, each verified
  >   against the reference implementation):
  >
  > - **byYear — presence, not value.** getAlbumList / getAlbumList2
  >   `type=byYear` now validate fromYear / toYear *presence* only
  >   (the spec contract: "required if type=='byYear'" — present,
  >   not positive). `toYear=0` is the client-side open-bound
  >   sentinel ("from 2026 to now", Navidrome convention) and is
  >   accepted; the DB layer already treats <= 0 as "no bound". The
  >   old value check (`fromYear <= 0 || toYear <= 0`) rejected the
  >   sentinel with error 10 on every Feishin byYear request.
  >   Missing params are still 10 (the v1.46 contract).
  >   (album_song_lists_handlers.go, validateAlbumListType)
  > - **reportPlayback — r.Form, not r.URL.Query().** The handler
  >   read the query string only, so a urlencoded POST (Feishin
  >   sends its params in the body) came back with every param
  >   empty → spurious error 10. It now reads the merged r.Form
  >   (query + body) like every other handler.
  >   (media_annotation_handlers.go, reportPlaybackHandler)
  > - **CAA fill — one /front request per album.** The pre-v1.47
  >   code parsed the CAA JSON release response with a wrong shape
  >   (top-level `images`, `release` a *string*, `types` not
  >   `imageTypes`, capitalized "Front") so json.Decode failed on
  >   every live request — the fill rate was 0%. It is now a single
  >   `GET {base}/{mbid}/front` per album: 200 image/* fills, 404
  >   is honest absence (errNoFrontCover; the fill resumes on the
  >   next scan). Verified live 2026-11-25 on the owner's library:
  >   200 image/jpeg for 40/42 tagged releases, honest 404 for the
  >   other 2, 0 mismatches on the 42-album embedded-art
  >   comparison. (scanner/caa.go)
  > - **Gate:** unit (`v147_test.go`:
  >   `TestValidateAlbumListTypeByYearPresenceV147`,
  >   `TestReportPlaybackBodyParamsV147`,
  >   `TestAlbumList2ByYearOpenBoundV147` — open bound, explicit
  >   bound, below-range empty, v1 + v2, fromYear>toYear
  >   reversal, the 0-sentinel non-reversal, missing-param 10s) +
  >   full gate green. No schema change.
  >
  > + **delta v1.48** (2026-11-27, **fix** — audit fix round 1:
  >   getAlbumList2 sort semantics aligned to the reference, and
  >   the scanner metadata that was declared but never written —
  >   album release dates + 5 metadata columns, the "finalize
  >   class" S1 — wired end-to-end):
  >
  > - **Schema — 6 new `media_file` columns.** `release_date` /
  >   `original_release_date` (DATE / ORIGINALDATE tags, full tag
  >   precision `YYYY[-MM[-DD]]` — the legacy `year` column keeps
  >   collapsing to 4 digits for the wire `year` field), `version`,
  >   `mbz_release_group_id`, `label`, `release_type`. SQLite
  >   migration `020_track_metadata.sql`; Postgres `ddl.sql` plus
  >   idempotent ALTERs for live PG databases. Both ingest paths
  >   (full scan, single-file upload) write them through the same
  >   `queryTrackUpsert`.
  > - **Parse.** DATE / ORIGINALDATE via `parseDateValue` — valid
  >   prefixes only (2021-06-15, 2021-06, 2021), never padded,
  >   never collapsed, garbage dropped; `year` = the year part,
  >   YEAR tag as fallback. VERSION /
  >   MUSICBRAINZ_RELEASEGROUPID / LABEL / RELEASETYPE captured
  >   as-is. EXPLICIT → `explicit_status` via `parseExplicit`
  >   ("true"/"1"/"yes" → `explicit`, "false"/"0"/"no" → `clean`,
  >   anything else absent). (scanner/parse.go)
  > - **Finalize — identical on both paths.** Album-level values
  >   are computed from the real per-track rows: dates = per-album
  >   MODE with a precision tiebreak (`pickDateMode` — three
  >   tracks on 2021-06-15 beat two on 2021); version /
  >   mbz_release_group_id / explicit_status = per-album MODE;
  >   record_labels / release_types = DISTINCT. This now actually
  >   writes `album.release_date`, `original_release_date`,
  >   `version`, `mbz_release_group_id`, `explicit_status`,
  >   `record_labels_json`, `release_types_json` (previously:
  >   created with defaults, never updated — always null on the
  >   wire). Full scan (scanner.go) and single-file ingest
  >   (ingest.go) call the same per-album mode / DISTINCT repo
  >   queries. (db/repo_scanner.go, scanner/scanner.go,
  >   scanner/ingest.go)
  > - **Sort semantics — per the reference (dinosonic
  >   getAlbumList.ts).** `newest` = release date DESC at full
  >   precision, undated albums sink last, `created_at` DESC
  >   tiebreak. `byyear` keeps the `max_year` range filter; the
  >   order is now by release date, reversed when fromYear > toYear
  >   (and the range swapped) per the spec, with the 0 sentinel
  >   never reversing. `bygenre` = genre, then name.
  >   `highest` / `frequent` / `recent` are PER-USER, driven by
  >   the caller's real interaction rows: highest from the caller's
  >   `album_stats.rating` (setRating), frequent from
  >   `SUM(track_stats.play_count)` over the album's tracks,
  >   recent from `MAX(track_stats.play_date)` — the new `ps`
  >   subquery join in `queryGetAlbumBase` binds the caller's user
  >   id; unplayed albums sort as epoch, not NULL. The album
  >   table's own play_count / played_at / user_rating columns are
  >   never written, so they are not read here. (db/repo_albums.go)
  > - **Wire — the fields existed, now they carry real data.**
  >   Album objects (getAlbum, getAlbumList2, getStarred(2)) emit
  >   `version`, `releaseDate` / `originalReleaseDate` (ItemDate at
  >   the source string's precision — year-only stays year-only,
  >   no 01-01 padding), `recordLabels`, `releaseTypes`,
  >   `explicitStatus`; absent tags → field omitted.
  >   `mbz_release_group_id` stays internal (no wire field in the
  >   spec or the reference). (db/models.go ToAPI, types/album.go)
  > - **Engine-level fixes found while proving the above on both
  >   engines.** (1) ToAPI's date parse padded year-only dates to
  >   `YYYY-01-01` — now emits the source precision. (2)
  >   mattn/go-sqlite3 converts TEXT→time.Time only for *declared*
  >   timestamp columns; expression results (`MAX(ts.play_date)`)
  >   arrive as raw stored strings → a generic scan error (code 0)
  >   on frequent / recent for any user with a play_date. New
  >   `db.FlexTime` helper (8-case unit test) in `scanAlbum`
  >   (last_play) and `MaxLibraryScanAt`. (3) PG:
  >   `COALESCE(MAX(play_date), '')` is not a valid timestamptz —
  >   the unplayed sentinel is `'1970-01-01'` (valid in both
  >   dialects).
  > - **Gate:** `docs/conformance/v148-pass.sh` (SQLite) +
  >   `v148-pass-pg.sh` (Postgres), 34/34 each — a real tagged
  >   fixture library: exact newest / byYear orderings (both
  >   directions), full-precision dates + metadata on the
  >   media_file and album rows, exact recordLabels / releaseTypes
  >   JSON, per-user highest / frequent / recent driven by real
  >   track_stats / album_stats (the rated + played user sorts
  >   first with playCount and played set; the unplayed user:
  >   playCount 0, played absent). m1 / m2 regressions green both
  >   engines (64/64 ×2, 72/72 + 73/73); the parity suite extended
  >   (track fingerprints +6 fields + album_id, album.get
  >   +metadata, per-user per-sort ordering fingerprints for
  >   newest / highest / frequent / recent / alphabetical, both
  >   engines); unit suite green (12 packages).
  > - **Backfill (live library).** The owner's library (4,517
  >   files) predates the change; there is no one-time pass —
  >   restart + an admin `force` rescan recomputes everything from
  >   the tags.
  >
  > + **delta v1.49** (2026-12-06, **replace + fix** — Last.fm removal
  >   to MusicBrainz + CAA + ListenBrainz, public cover URLs on
  >   info endpoints, and metadata-update / re-upload deduplication):
  >
  > - **Last.fm removed -> MusicBrainz + CAA + ListenBrainz.**
  >   Removed all Last.fm code, config (`ONZOKU_LASTFM_*`), admin routes
  >   (`lastFm/*`), webadmin auth UI, and tables (`user_lastfm`,
  >   `lastfm_quota`, `lastfm_sync`, `lastfm_sync_track`,
  >   `lastfm_artist_info`, `lastfm_album_info`; `scrobble_outbox`
  >   `lastfm` rows purged on migration `022_musicbrainz_cover_share.sql`
  >   and mirrored in `ddl.sql`). Replacement stack:
  >   - **MusicBrainz (`integrations/musicbrainz.go`, `enrich.go`):**
  >     rate-limited WS/2 lookups + Wikipedia REST summary & Wikidata
  >     (`enwiki` / `P18`) fallback for artist biographies/images and
  >     album notes/MBIDs, tracked in `mb_artist_info` &
  >     `mb_album_info`, and parsing `MUSICBRAINZ_ARTISTID` /
  >     `MUSICBRAINZ_ALBUMARTISTID` into `artist.mbz_artist_id`.
  >   - **Cover Art Archive (`scanner/caa.go`):** `/release/{mbid}/front`
  >     with `/release-group/{rgid}/front` fallback when missing or 404.
  >   - **ListenBrainz (`integrations/listenbrainz.go`,
  >     `listenbrainz_sync.go`, `outbox.go`):** scrobble & now-playing
  >     submissions enriched with `recording_mbid`, `release_mbid`,
  >     `artist_mbids`, `isrc`, `duration_ms`; `recording-feedback`
  >     for star/unstar + loved-track sync (`listenbrainz_sync`,
  >     `listenbrainz_sync_track`); `top-recordings-for-artist` for
  >     `getTopSongs`; Labs `similar-artists` / `similar-recordings` for
  >     `getArtistInfo2` / `getSimilarSongs`. Config knobs:
  >     `ONZOKU_MUSICBRAINZ_*` and `ONZOKU_LISTENBRAINZ_SYNC_*`.
  > - **Public cover URLs on info endpoints.** `getArtistInfo(2)` /
  >   `getAlbumInfo(2)` / `getStarred` artist images now emit
  >   unauthenticated `publicCover.view?id=...&token=...` URLs backed
  >   by the `cover_share` table instead of authenticated
  >   `/rest/getCoverArt` URLs that failed without credentials.
  > - **Metadata-update / re-upload deduplication (`scanner/match.go`,
  >   `ingest.go`, `scanner.go`, `server/upload_handlers.go`).** Both
  >   `/rest/upload` (scoped per user's upload library and target
  >   folder) and scanner rename+retag moves match existing tracks in
  >   the same library by `ISRC` -> `MBZRecordingID`/`MBZTrackID` ->
  >   `(releaseDir, discNumber, trackNumber, album)` (plus exact path),
  >   updating tags and file paths in place while preserving track IDs
  >   and user stats, and pruning orphaned empty albums/artists.
  >
  > + **delta v1.50** (2026-12-06, **replace** — QQ Music -> Netease Cloud Music lyrics provider):
  >
  > - Replaced `lyrics_qq.go` (and dropped `github.com/jixunmoe-go/qrc`)
  >   with [lyrics_netease.go](internal/server/lyrics_netease.go),
  >   using EAPI AES-128-ECB (`cloudsearch/pc` + `song/lyric/v1`).
  > - Supports both **YRC** word/syllable-synced lyrics (`words[]` /
  >   `cueLine` on enhanced requests) and **LRC** line-synced fallback.
  > - Strips Netease top-of-lyric trash: embedded JSON credit blocks
  >   (`{"t":0,"c":[{"tx":...}]}`), leading credit/header lines
  >   (`作词`/`作曲`/`编曲`/`制作人`/English credit prefixes, `[by:...]`,
  >   `Title - Artist` banners) before real sung lyrics begin, and
  >   pure-music notice placeholders.
  > - Configurable provider key `netease` (legacy `"qq"` entries in
  >   `user_props.lyric_providers` auto-map to `"netease"`), config
  >   `lyrics.neteaseBase` / env `ONZOKU_NETEASE_BASE`.
  >
  > + **delta v1.51** (2026-12-12, **fix** — `upload.view` `sid` accepts a library id):
  >
  > - `sid` stays a folder id (absolute path) as specified; when it is
  >   not a folder id but parses as a **numeric library id** the caller
  >   can access, it resolves to that library's **root** with the v1.28
  >   target rules (user-owned → its root; shared → the per-user
  >   `<lib>/<uploadFolder>/<username>` subfolder). Unknown ids still
  >   fail with the named "no uploadable library" error; no new response
  >   field, no behavior change for folder ids or `sid`-less uploads.
  > - Reason: the kikite upload dialog only has `getMusicFolders`
  >   (library ids) to offer as a target and was sending those as `sid`,
  >   so every chosen target failed `unknown folder "<n>"`. The client
  >   also gains an explicit "no sid" default (its own upload library).
  > Date: 2026-11-02
> Source of truth: this spec supersedes the planning writeup
> (`~/.opencode/plan/onzoku-server-writeup.md`); the client contract is the
> frozen `kikite/docs/tech-spec.md` v1.0.

---

## 1. Product definition

**Onzoku** is a single-binary Go server: an **OpenSubsonic-compatible media
server** with a real scanner, FFmpeg transcoding, lyrics providers,
scrobbling integrations, and the client's admin panel served at `/admin/`
(the same panel, bundled in). It is the primary
target server for the **kikite** Flutter client (repo `kikite`,
spec frozen v1.0), but must work against **any** OpenSubsonic client —
the existing `Dino` (Expo) and `dino-desktop` (React/Electron) apps are the
test harness during the server phase.

- **Kikite, not a port:** `dinosonic` (Deno) is a **behavioral reference
  only** — its `MediaScanner.ts` jank list is the anti-requirements, and its
  admin panel / transcoding / lyrics behavior is consulted for *what a
  feature should do*. Nothing is ported.
- **Pre-production:** spec first; implementation starts on the owner's
  signal at M0. Dinosonic keeps developing in parallel.
- **One binary, one build:** the admin panel (web build of the client's) is
  `go:embed` at `/admin/` into every build (no lite/full variants).
  Estimated binary 15–25 MB (mattn sqlite + go-taglib cgo; FFmpeg is an
  external exec, not linked).

### Identity

| Item | Value |
|---|---|
| Server name | **Onzoku** (provisional placeholder — same rename batch as the client) |
| Module | `github.com/rapidfuge/onzoku` |
| Versioning | `0.0.x` per milestone → **`1.0.0` at M8** |
| Default port | **4100** (replaces the `5972` placeholder; matches deployment shown in client mockups) |
| Default data dir | `./data` (cover cache, transcode cache, logs) |
| API token client name (`c=`) | `Onzoku` (admin API uses `OnzokuAdmin`) |
| Naming constants | single rename-cheap block in `internal/identity/` — server name, `c=` values, deep-link strings, `/admin/` path |

---

## 2. 1.0 scope — LOCKED (decided 2026-11-01)

**In 1.0:**

- Library scan + tag parsing + FTS search (§5)
- Streaming: **raw + FFmpeg transcode** (`maxBitRate`/`format`, `transcodeOffset`) (§6)
- Cover art: embedded → folder art → **CAA fill only (last resort, never
  overwrites local art)**; resize tiers **120 / 220 / 384** (§5.5)
- Structure 100% from local tags — **no MBZ lookups in 1.0** (CAA uses MBZ
  only to *find* a release for art, never to touch structure/info)
- Playlists · stars / ratings · local play stats
- **All 3 auth modes** (API token, `md5(password+salt)`, legacy `u/p`) +
  **API keys with deep linking** (§4.1)
- Lyrics: embedded (USLT/SYLT/LRC) + `.lrc` sidecars + **LRCLIB / lrc.red
  providers** + `songLyrics` extension — line types + **v2 karaoke** (§7)
- `startScan` / `getScanStatus` with **true progress** (persisted, resumable)
- **Multi-user** — user management, per-user permissions / libraries / stats
- **Scrobbling: local history + `getScrobbles` · Last.fm (OAuth, async
  scrobble, loved sync) · ListenBrainz**
- **Shares** (public URLs, optional expiry/password)
- **Podcasts** (RSS worker, episode downloads)
- **Internet radio** (station CRUD)
- **Uploads** (`upload.view` — client uploads audio files into a folder;
  ingested through the scanner stack, §5.9)
- **Similar tracks: `getSimilarSongs2`** (tag-based, in-process) — the
  client's instant-mix/auto-extend path. `getSonicSimilarTracks`
  (AudioMuse, delta v1.33) is live ONLY while an AudioMuse link
  exists — otherwise the client falls back to `getSimilarSongs2`.
- **Admin surface (locked):** **one admin panel — the client's — two
  hosts.** The panel is the kikite client's admin UI (entered only via
  Settings → [server] → **Server admin**, shown when the server advertises
  the Onzoku extension **and** the account is `isAdmin`); the **server
  bundles a web build of the same panel** and serves it at `/admin/`
  (`go:embed`, always present). One area set, same names and order, both
  hosts: **Overview · Scan · Users · Keys · Integrations · Transcode ·
  Logs** — the web host shows the five ops essentials (Overview · Scan ·
  Users · Keys · Logs); the client shows all seven. Chrome is identical on
  every surface — Onzoku logo, **‹ Exit admin** row below it, area nav,
  server chip; exit is host-provided (client: back to the app exactly where
  you left off; web: server root). **One admin API, no logic in the
  panel.** Bundling = version lock: the panel the server serves is the
  panel of its own build, never out of sync with its admin API (§8).
- Version: 0.0.x during development → **1.0.0 at M8**

**Out of 1.0 (dormant routes/tables, light up later):**

- **Jukebox** — definitely later, with a proper design pass (dinosonic's was
  janky; do not port it)
- HLS + captions · chat (route registered, stays stubbed)
- Spotify covers · `onzoku/v1 getQuickPicks` (the AudioMuse P2
  remainder, §13; the rest of §13 landed in delta v1.33)

---

## 3. Current state → target

The existing `onzoku/` codebase (Go 1.25, ~5,000 lines, 65 files) is the
**starting point, not a rewrite base**. Verified 2026-11-01:

### 3.1 What's real (keep)

- **Route surface complete on paper** — ~80 routes in
  `internal/server/routes.go:11-119` (full Subsonic + OpenSubsonic core).
- **Auth — all three modes work**: encrypted passwords
  (`subsonic/auth.go:30-51`), salted-MD5 tokens (`auth.go:90-93`), **API
  keys** — hashed storage, expiry, auth-result caching
  (`system_handlers.go:42-63`, `middleware.go:25-35`). `apiKeyAuthentication
  v1` advertised.
- **DB schema is good** — 9 embedded `.sql` migrations
  (`internal/db/schema/`): core library/folder tree · normalized
  artists/albums · `media_file` with audio specs + replay gain +
  `embed_art_path` · users + props + api keys + library access · playlists ·
  interactions (stats/scrobbles/shares) · **FTS5** · internet radio +
  podcasts. Migration runner with `schema_migrations` ledger.
- **Response layer**: XML/JSON/JSONP negotiation, error envelope, LRU image
  cache with HIT/MISS headers.
- **Stream/download**: real file serving with Range support.

### 3.2 What's stub (to be filled, per milestone)

| Area | State | Milestone |
|---|---|---|
| Scanner | Zero `Walk`/`WalkDir` — both handlers 2-line fakes | M1 (v1) → M2 (complete) |
| Ingestion | No path for data to enter the DB | M1 |
| Tag parsing | No metadata library | M1 |
| Transcoding | Raw passthrough; FFmpeg configured, never executed | M3 |
| Lyrics | Skeleton; no line types, no v2, `enhanced` never read | M4 |
| Cover resize | `size` used only in cache key | M2 |
| Podcasts | Tables + routes, no RSS worker | M6 |
| Scrobbling | Local table only; `getScrobbles` not registered | M5 |
| Multi-user API | Tables exist; admin endpoints thin | M6 |
| Admin API + bundled client panel | None | M7 |
| Ops | **0 tests, no CI, no Dockerfile, no Makefile, no flags, no graceful shutdown** | M0 |
| Config | Hardcoded `./config.json`, auto-generated defaults, no env vars | M0 |

### 3.3 Bugs fixed in M0

1. `routes.go:98` — `rest/getChatMessages.view` missing leading slash →
   dead route.
2. Two SQLite drivers — drop unused `modernc.org/sqlite`; keep
   `mattn/go-sqlite3` (stays the fallback engine — delta v1.5).
3. Filename typos — `reponder.go` → `responder.go`,
   `media_retreival_handlers.go` → `media_retrieval_handlers.go`.

### 3.4 Missing registrations (add as the feature lands)

`getScrobbles` (M5) · `getSonicSimilarTracks` / `findSonicPath`
(v1.33, §13 — always registered, plain 404 while unlinked; they
replace the earlier placeholder name `getSonicSimilarity`) ·
`getJukeboxStatus` / `userPresence` / `getLyricsByArtist` (with their
features; `getLyricsByArtist` is part of the songLyrics extension family →
M4) · `upload` (M6, §5.9).

---

## 4. Architecture

### 4.1 Stack

| Concern | Choice | Notes |
|---|---|---|
| Language / runtime | Go (current module, 1.25) | single binary |
| Database | **Postgres 16 (primary)** — `pgx/v5` stdlib, pure Go · **SQLite (fallback)** — `mattn/go-sqlite3` (cgo) | one schema, per-engine DDL; `ONZOKU_DB` picks the engine (delta v1.5) |
| HTTP | existing stdlib router surface | no framework change |
| Tag parsing | **go-taglib** (cgo, libtag) | tags, pictures, USLT/SYLT, replay gain |
| Audio probe | **avo** | duration/sample rate/bitrate/channels/bit depth without full-file reads |
| Image resize | **imaging** | cover tiers 120/220/384 |
| Transcoding | **FFmpeg** — external `exec`, binary on PATH or `ONZOKU_FFMPEG_PATH` | never linked |
| Caching | `maypok86/otter` LRU (existing) + disk caches | images, transcode, provider lyrics |
| Admin panel (web) | web build of the client's panel, `go:embed` at `/admin/` | bundled at build time (M7) |
| Docker | `CGO_ENABLED=1` static build | boring, well-trodden |

### 4.2 Target layout (evolves from current, no restructure)

```
cmd/onzoku/                     # main, flags, graceful shutdown
internal/
  server/                     # routes + handlers (current)
  subsonic/                   # auth, response envelope (current)
  db/                         # repos + schema/ migrations (current)
  scanner/                    # M1/M2 — walk/diff/work-items/state
  ingest/                     # tag parse + probe + commit (go-taglib/avo)
  stream/                     # M3 — FFmpeg pipeline, profiles, cache
  cover/                      # M2 — chain, tiers, CAA fill
  lyrics/                     # M4 — parsers, providers (LRCLIB/lrc.red)
  scrobble/                   # M5 — local, Last.fm, ListenBrainz
  admin/                      # M7 — admin API + log ring buffer
  config/                     # M0 — env + file + defaults
  identity/                   # naming constants block (rename-cheap)
  webadmin/                   # M7 — go:embed build output (web build of the client panel; source lives in the client)
docs/
  tech-spec.md                # this file
  conformance/                # curl-based conformance script + fixtures
```

### 4.3 Configuration & environment (redesigned in M0)

Replace the hardcoded `./config.json` with: **defaults → config file (JSON,
optional) → `ONZOKU_*` env vars (win)**, plus CLI flags for the few things
that matter at launch.

**Delta v1.25 (symmetry):** every setting below is reachable via env, the
JSON config file, or both — a hybrid per key. The config file mirrors the
env names as JSON keys (`masterKey`, `publicUrl`, `upload.maxMB`,
`upload.folder`, `podcast.maxMB`, `lastfm.key/.secret/.base`,
`listenbrainz.base`, `lyrics.lrclibBase/.lraredBase/.qqBase`,
`coverArt.base`, plus the pre-existing blocks); `cache.authSize` /
`cache.metadataSize` get env twins `ONZOKU_AUTH_CACHE_SIZE` /
`ONZOKU_METADATA_CACHE_SIZE`. The table lists the env names; the file keys
are the same values under their JSON spelling.

| Setting | Env | Default | Notes |
|---|---|---|---|
| Listen host / port | `ONZOKU_HOST` / `ONZOKU_PORT` | `0.0.0.0` / **4100** | |
| Data dir (caches, logs) | `ONZOKU_DATA` | `./data` | |
| DB engine | `ONZOKU_DB` | `postgres` | `postgres` \| `sqlite` — fallback for small hosters (delta v1.5) |
| Postgres DSN | `ONZOKU_DB_DSN` | `postgres://onzoku:onzoku@localhost:5432/onzoku` | used when `ONZOKU_DB=postgres`; repo `docker-compose.yml` ships the DB (delta v1.5) |
| Scan commit batch | `ONZOKU_SCAN_BATCH` | per engine: **Postgres 50 / SQLite 1000** | files per commit tx — also the memory knob (delta v1.5) |
| Libraries (initial) | `ONZOKU_LIBRARIES` | — | comma-separated absolute paths; DB remains source of truth after first run (admin API adds/removes) |
| Log level | `ONZOKU_LOG_LEVEL` | `info` | `debug/info/warn/error` |
| Scan workers | `ONZOKU_SCAN_WORKERS` | CPU count | §5.3 |
| Auto-scan interval | `ONZOKU_SCAN_INTERVAL` | `0` (off) | seconds; per-library override in admin |
| Inotify watcher | `ONZOKU_INOTIFY` | `off` | opt-in — flaky on network mounts (§5.3) |
| FFmpeg path | `ONZOKU_FFMPEG_PATH` | `ffmpeg` (PATH) | |
| Transcode cache dir/size | `ONZOKU_TRANS_CACHE_DIR` / `_SIZE` | `$DATA/transcode` / 1 GB | LRU eviction by age |
| Cover cache | `ONZOKU_COVER_CACHE_SIZE` | 512 MB | |
| Auth / metadata cache | `ONZOKU_AUTH_CACHE_SIZE` / `ONZOKU_METADATA_CACHE_SIZE` | 1 000 / 5 000 entries | in-memory (delta v1.25 env twins) |
| Log ring buffer | `ONZOKU_LOG_RING` | 5 000 | lines, §8.4 |
| Master key | `ONZOKU_MASTER_KEY` | ephemeral per boot | 16/24/32 bytes; AES key for password storage — keep stable (delta v1.25: also `masterKey` in the config file) |
| Public URL | `ONZOKU_PUBLIC_URL` | derived from host:port | base URL in share links |
| Upload cap / folder | `ONZOKU_UPLOAD_MAX_MB` / `ONZOKU_UPLOAD_FOLDER` | 500 / `Uploads` | §5.9 |
| Podcast cap | `ONZOKU_PODCAST_MAX_MB` | 500 | episode download cap |
| Last.fm | `ONZOKU_LASTFM_KEY` / `_SECRET` / `_BASE` | off | key enables, secret enables scrobbling, base = endpoint override |
| ListenBrainz | `ONZOKU_LISTENBRAINZ_BASE` | default endpoint | tokens per-user in admin; base = endpoint override |
| Lyrics provider bases | `ONZOKU_LRCLIB_BASE` / `ONZOKU_LRARED_BASE` / `ONZOKU_QQ_BASE` | public endpoints | endpoint overrides (mocks/tests) |
| Cover Art Archive base | `ONZOKU_CAA_BASE` | CAA release endpoint | endpoint override (mocks/tests) |

**Graceful shutdown (M0):** SIGINT/SIGTERM → stop accepting → in-flight
streams finish or get 5 s grace → active scan persists state and pauses →
DB flushed → exit 0. A restart resumes any in-progress scan (§5.3).

**Structured logging (M0):** every line carries `time · level · component ·
message · kv`; feeds (a) stdout (Docker), (b) optional file, (c) the **log
ring buffer** consumed by the admin API + `/admin/` Logs area (§8.4).

### 4.4 New schema (on top of the existing 9 migrations)

- **`scan_file`** — the per-file manifest (path, type, mtime, size, track id
  link). Created in M1 with the first scanner; *every* later incrementality
  hangs off this table (decision: built from day one, not retrofitted).
- **`scans`** — persisted scan state per library: status, phase, processed,
  total, started/finished, error list (§5.3).
- **`transcode_profile`** + per-user/per-client overrides (M3).
- **`lyric`** — stored lyrics with **source** column (§5.6).
- **Integration link tables** (Last.fm / ListenBrainz per user, M5).
- Existing `share`, `internet_radio`, `podcast_*` tables are used as-is.

---

## 5. Scanner design — LOCKED (decided 2026-11-01)

The scanner is the part of dinosonic the owner considers most janky; this
is the from-scratch replacement design.

### 5.1 Architecture — three phases

1. **Walk + manifest** — `filepath.WalkDir` over each library; stat
   *everything* (audio, `.lrc` sidecars, folder art) into `scan_file`
   (path, type, mtime, size). No parsing. This pass defines the **true
   total** for progress.
2. **Diff → work items** — manifest vs DB:

   | Detected change | Work item | Cost |
   |---|---|---|
   | Audio file mtime/size changed | **full re-parse** (tags + probe + embedded art + embedded lyrics) | high |
   | `.lrc` appeared / changed / deleted beside a track | **lyrics refresh for that track only** — no audio re-read | trivial |
   | Folder art appeared / changed | **cover re-evaluation for that album** (new folder art replaces a CAA fill, never an embedded cover) | trivial |
   | File appeared | add | — |
   | File disappeared + appeared elsewhere with same size+mtime | **move** — keep track ID, all history preserved (content-hash tiebreaker) | — |
   | File disappeared, no match | delete (orphan cleanup removes cover *files* too, not just rows) | — |
   | Nothing changed | skip — file not opened | zero |

3. **Parse + commit** — worker pool (default = CPU count,
   `ONZOKU_SCAN_WORKERS`) executes work items; DB transactions in batches
   (per-engine defaults: Postgres 50, SQLite 1000 — `ONZOKU_SCAN_BATCH`
   overrides; delta v1.5).

**Milestone split:** M1 ships *full scans only* (walk → stat → parse →
commit) built on the `scan_file` manifest from day one; M2 adds the diff →
work-item engine, move detection, sidecars, and multi-library.

### 5.2 Incrementality & identity

- **Skip key: (path, mtime, size)** — single open per file (parse reads
  stat from the same handle).
- **Move detection** — (size, mtime) match preserves track ID, stars,
  counts, scrobbles across folder reorgs; content hash as tiebreaker.
  (Dinosonic loses all of this on a move — the headline fix.)
- **Album identity: (album artist, album name), tag-based only** —
  same-named albums (deluxe/standard) merge; missing TPE2 can split.
  Accepted as standard tag-based behavior; no folder-override in 1.0.
- **Artists: structured parsing** — `feat.` / `ft.` / `with` etc. mark a
  *role* (featured), not a new artist; TPE2 = album artist; no union-hack of
  split-string + TPE array.
- **Formats:** flac, mp3, ogg, opus, m4a, aac, wav, aiff, **ape, wv, dsf**
  (hi-res extras included per owner).
- **Moods (delta v1.1):** the scanner is the only **1.0 writer** of
  `moods_json` — ID3 `TMOO` when present, else a small fixed
  genre→moods mapping (few dozen genres; unknown genre → empty). The
  column/API field already exist (`Media.Moods`, album `moods_json`,
  `ArtistInfo2.Moods`); previously nothing populated them.

### 5.3 Scan state, triggers, resumability

- Scan state **persisted in DB** (`scans`): status, phase, processed, total,
  started/finished, errors — **survives restart, resumable**.
- `getScanStatus` reports real progress:
  `{scanning, phase, processed, total, lastScan, errors}`.
- Triggers: `startScan` (client) + auto interval (`ONZOKU_SCAN_INTERVAL`,
  0 = off) + **inotify opt-in** (off by default) + **manual force-rescan
  per library** (admin API / panel).
- Known edge: a tag editor that preserves mtime *and* swaps
  size-identical tags is invisible → backstops are inotify (catches the
  write event) + force-rescan.
- **Multi-library**: each library walks/diffs/scans independently with its
  own status; per-user library access via existing `user_library_access`.

### 5.4 Stack notes

go.senan.xyz/taglib (TagLib 2.1.1 embedded Wasm via wazero — pure Go, no
cgo) for tags/pictures/USLT/replay gain **and** probe (duration/bitrate/
rate/channels/depth via `ReadProperties`) · imaging for cover resize (one
original + pre-generated 120/220/384 tiers) · Docker static cgo build
(cgo remains only for the SQLite amalgamation — pgx is pure Go).

> **Delta v1.4 (2026-11-03, M1 build):** the original "go-taglib (cgo,
> libtag) + avo" plan is superseded. The canonical libtag Go binding
> (`vbatts/go-taglib`) is an unmaintained 2012 clone, and no current
> `avo` module exists at the recorded path. The modern TagLib binding
> `go.senan.xyz/taglib` (sentriz/go-taglib) embeds TagLib 2.1.1 as Wasm:
> zero new C dependencies, no libtag build step in Docker, and
> `ReadProperties` covers the probe the avo dep was for. Confirmed by
> the M1 flac parse spike (tags, properties, embedded-image
> read/write all green).

> **Delta v1.5 (2026-11-12, owner decision):** **Postgres 16 is the
> primary database. SQLite is the fallback engine** — first-class for
> small hosters (a 2nd option), not legacy. `ONZOKU_DB=postgres|sqlite`
> (default `postgres`); DSN via `ONZOKU_DB_DSN`; a `docker-compose.yml`
> in the repo ships `postgres:16-alpine` for the default path.
>
> **Why (bench, 2026-11-12 — 3300-file library, 12 scan workers, full
> rescan wall ms, 2 runs; scrobble/search reader probes every 200 ms
> during the scan):**
>
> | engine · journal · batch | 50 | 1000 | 5000 |
> |---|---|---|---|
> | Postgres | **20074 / 18973** | 22401 / 26213 | 66546 / 55705 |
> | SQLite · journal | 30456 / 29146 | 27384 / 25551 | 55343 / 80141 |
> | SQLite · WAL | 27017 / 19435 | 21453 / 22974 | 86295 / 66108 |
>
> Reader p95 during the scan (ms): SQLite journal batch 1000 = 4335
> (batch commits stall readers); SQLite WAL 1000 = 7; **Postgres:
> readers never stalled** at any batch. Findings: ① batch 5000 is
> slow on every engine — memory, not SQL (a 5000-row batch keeps ~500
> MB of art blobs live through commit; art phase 6–10 s → 30–70 s GC),
> so batch size doubles as a memory knob; ② SQLite journal-mode
> commits block readers — WAL fixes it, but journal mode is what
> existing deploys have; ③ Postgres is fastest at 50, on par with the
> best SQLite cell, with zero reader stalls. A single writer
> (`SetMaxOpenConns(1)`) + MVCC readers removes most of the §10
> "write contention" risk class.
>
> **How (dialect hub):** one schema, two dialects, one repo set.
> (a) DDL — PG: one transactional script (tsvector + GIN index +
> plpgsql triggers replace FTS5); SQLite: the existing numbered
> migrations. (b) Query dialect — PG only, via a pgx-stdlib connector
> wrapper: `?`→`$n`; `INSERT OR REPLACE`→`ON CONFLICT … DO UPDATE`
> (9 upsert tables); `IFNULL`→`COALESCE`; `starred = 1/0`→`TRUE/FALSE`;
> `user` quoted (shadowed by `pg_catalog.user`); the one `LastInsertId`
> call site gets `RETURNING id`. SQLite passes through unchanged. The
> FTS divergence is quarantined in `repo_search.go` (FTS5 `MATCH`/`rank`
> vs `@@ websearch_to_tsquery('english', …)` / `ts_rank`, reusing the
> MATCH parameter's ordinal). Repos, prepared statements, and the
> `ExecTx`/`Copy(tx)` pattern are unchanged. The TEMP-table stale-delete
> path stays on both dialects (both engines' DDL is transactional and
> the tx is pinned to one connection — hence `SetMaxOpenConns(1)` on
> the PG pool too). **Per-engine batch defaults: Postgres 50,
> SQLite 1000** (`ONZOKU_SCAN_BATCH` overrides either). SQLite opens with
> `journal_mode=WAL`. `pgx/v5` is pure Go — the static-scratch Docker
> build is unchanged. CI gains a Postgres service leg: the repo parity
> suite runs against both engines, and the container smoke boots
> against a `postgres:16-alpine` sidecar.

### 5.5 Cover art (per locked art-fill-only decision)

Chain: **embedded front cover → folder art (`cover.jpg`, `folder.*`,
`front.*`, …) → CAA fill only when nothing exists**. Local always wins;
**no source-priority scoring** (the dinosonic bug where a 3000px CAA
vinyl-photo outscores a 1000px embedded official). Orphan cleanup deletes
files *and* rows. Artist cover = most-frequent album cover. **CAA fill is
album-only** and runs as a **separate background phase after the scan** —
rate-limited, parallel, cached; never a serial HTTP tail blocking scan
completion. Served via `getCoverArt?size=` tiers 120/220/384
(pre-generated; larger `size` requests downscale from 384).

### 5.6 Lyrics (ingestion side)

- Ingest: embedded USLT/SYLT + `.lrc` sidecars (same stem,
  case-insensitive). **Sidecar wins over embedded** (explicit per-file
  choice).
- Every stored lyric records its **source**
  (`embedded` / `sidecar:<path>` / `provider`) → deleting a `.lrc` falls
  back correctly; changing one refreshes only that track's lyrics.
- Provider lyrics (LRCLIB/lrc.red, §7) are the last fallback, only when
  the track has neither embedded nor sidecar.

### 5.7 Dinosonic jank → fix map

| # | Dinosonic jank | Onzoku fix |
|---|---|---|
| 1 | Fake progress (totalFiles == count) | True total from walk phase; phase + processed/total in persisted scan state |
| 2 | Serial parse, full-file reads | Worker pool + avo probe (no full read for duration) |
| 3 | mtime-only incremental, double open | (path, mtime, size) key, single open, inotify + force-rescan backstops |
| 4 | Multi-artist string-split union hack | Structured artist/featured parsing |
| 5 | Album merge/split edge cases | Accepted (tag-based, standard); no folder override in 1.0 |
| 6 | KV read-modify-write per track, unbounded song[] | Normalized SQLite schema, batched transactions |
| 7 | Full-DB-walk cleanup every scan | Per-scan diff from manifest; cleanup = manifest vs DB only |
| 8 | Orphaned cover files leak on disk | Cleanup deletes files + rows |
| 9 | Source-priority cover scoring | Chain with local-always-wins, no scoring |
| 10 | Serial MBZ/Last.fm/Spotify tail | CAA fill only, background phase, rate-limited, parallel |
| 11 | History lost on file move | Move detection, ID + history preserved |
| 12 | In-memory scan state | Persisted, resumable scan state |

### 5.8 Mood enrichment (optional, config-gated, off by default — delta v1.1)

1.0 ships the tag/genre moods from §5.2 only. As an **opt-in background
phase** (same pattern as CAA fill — runs after the scan, rate-limited,
parallel, never blocks scan completion):

- **AcousticBrainz** via the MusicBrainz recording IDs the CAA phase
  already resolves: per-recording acoustic features (valence/arousal,
  energy, danceability) mapped into the same small mood vocabulary
  (Navidrome-style). Public API, no auth beyond a rate limit.
- **AudioMuse-AI** (P2, §13) — when linked, its per-track mood/axis data
  takes precedence over AcousticBrainz values.

Enriched values overwrite scanner-derived moods; a re-parse (tag change)
restores the tag/genre baseline, and the next enrichment run re-applies.

### 5.9 Music upload (`upload.view`, M6 — delta v1.3)

Standard OpenSubsonic `upload` (multipart POST; params: `file`, optional
`sid` target folder, optional `album`/`artist` hints). Behavior:

- **Auth:** any authenticated user (no extra permission in 1.0).
- **Target folder:** `sid` → that library folder; absent → a configurable
  default upload folder (default `<library>/Uploads`, created on first
  upload). A `sid` outside the library → standard error.
- **Filename:** sanitized (path separators and control chars stripped);
  collision → `name (1).ext` dedup, never an overwrite.
- **Format:** extension whitelist = the §5.4 scanner format list;
  anything else is rejected with a standard error, file not written.
- **Size cap:** `upload.max_mb` config (default **500 MB**); over the cap
  → error, temp file cleaned up.
- **Ingest:** once the write lands, parse through the §5.4 stack as a
  single file and commit its `media_file` + `scan_file` rows — the file
  is browseable/streamable immediately, no rescan needed. `album`/
  `artist` hints are ignored in 1.0 (local tags are truth).
- **Response:** standard `UploadResponse` (id + id3 fields populated from
  the parsed tags).

---

## 6. Streaming & transcoding (M3)

- **Raw:** existing `serveFile` (Range support kept).
- **Transcode:** FFmpeg external exec. Pipeline:
  `ffmpeg -i src [profile args] -f <container> pipe:1` → stream to client
  with correct `Content-Type`, `Accept-Ranges`, Range support, and
  client-disconnect → process kill.
- **Request resolution (the client's quality chip depends on this):**
  client sends `maxBitRate` (kbps) and/or `format`
  (`mp3|ogg|opus|aac|flac|...`).
  1. No `maxBitRate`/`format` → raw.
  2. `format` set → transcode to that format at exactly `maxBitRate`
     when set (> 0), else the format's highest tier (best quality).
  3. `maxBitRate` only → raw if source is playable at ≤ maxBitRate in its
     native format (opus/ogg/mp3/flac/aac); else transcode to the best
     profile at or under maxBitRate.
  The *effective* (format, bitrate) actually delivered is what the client's
  quality chip displays — the server must never silently under- or
  over-deliver vs the params.
- **Profiles:** built-in set (opus 96/128/160, aac 96/128/160, mp3
  128/192/320, flac copy) + admin-managed custom profiles (§8.2).
  **Per-user and per-client overrides** (dinosonic behavior kept):
  e.g. phone client → opus 96.
- **`transcodeOffset` extension:** seek/offset streaming —
  `-ss <offset>` before `-i` (fast seek); combined with Range on raw.
- **`estimateContentLength` (1.8.0+, delta v1.46):** opt-in for
  transcoded full streams on a cache miss — declare an estimated
  Content-Length (upper bound on the real body, per-format overshoot
  scale) instead of chunked, so the client media pipeline prefetches
  the live encode and its buffer indicator reaches the end of the
  track (no pre-encoding). Default stays chunked. Seek semantics:
  the byte→time seek mapping inverts the same scaled rate the client
  uses for time→byte, so seeks land where the client expects; a
  closed Range declares the exact capped body length, an open-ended
  Range stays chunked with Content-Range only (the tail re-encode
  emits the final frame even for a one-byte request), and a range at
  or past the declared total → 416 `bytes */total`.
  m3-transcode.md §2.13.
- **Transcode cache:** disk LRU (dir/size configurable §4.3), key =
  (track id, mtime, profile) → serves repeated/low-power clients without
  re-encoding; eviction by age; invalidated when the track re-parses.
- **Concurrent transcodes** bounded (default: workers); queue behind a
  busy profile.

---

## 7. Lyrics (M4)

- **Ingestion** per §5.6 (embedded USLT/SYLT + sidecar, source recorded).
- **Providers (last fallback only):** **LRCLIB** (public API, no key),
  then **lrc.red** (public API, no key; timed tracks only — facts
  below). Cache results (disk, per track + source version);
  rate-limit; failures fall through to "no lyrics" — never block a
  request on a provider.
  - **LRCLIB live-API facts (delta v1.11):** `/api/get` answers a single
    result object (HTTP 200) on a hit and a 404 error object on a miss
    (array responses are accepted as a legacy shape). Lookups send
    `artist_name` / `track_name` / `album_name` **and `duration`**
    (seconds) — LRCLIB only matches records within ±2 s, so duration
    pins the right version of a track.
  - **lrc.red live-API facts (delta v1.14):** public, no key; its
    terms ask for an identifying User-Agent (sent: `Onzoku/1.0
    (OpenSubsonic media server; https://github.com/rapidfuge/onzoku)`).
    Chain (delta v1.16, ISRC-first; direct path refined v1.19): the
    track's stored ISRC tags are tried directly first — normalized
    (trimmed, uppercased, 12–13 alphanumerics, deduped) and fetched
    as `GET /s/{isrc}.json`; a timed record is a hit with no title
    round-trip (delta v1.19: the ISRC names the recording, so catalog
    title drift — brackets vs parens, feat styling — is not a miss),
    but when both sides carry a duration it must fit ±2 s (the track's exact,
    unrounded duration — the LRCLIB query alone sends whole seconds;
    a mismatch moves to the next ISRC or the search); a 200 that is
    not a timed record (live: "Not in the catalog.") is a miss, not an
    error. No
    stored ISRC, or none matched, falls to `GET /search.json?q=<artist
    title>` → hits carry `isrc`/`title`/`artist`/`duration`; the hit
    is picked by exact title (case-insensitive — search hits are
    candidates, so the title is still required there), artist and
    duration (±2 s) tie-break. `GET /s/{isrc}.json` → track record with `sync` (`word` /
    `line` / `none`) and `files` (`lrc`, `ttml`, `lyricsfile`;
    absolute URLs or relative to the API origin). Untimed tracks
    (`sync: none`) have no LRC, so they are a miss — lrc.red serves
    timed lyrics only. The `.lrc` (line-level) is always fetched;
    the `.lyricsfile` (same open YAML format as LRCLIB) only when
    `sync: word`. **TTML (delta v1.18):** a word-synced record also
    fetches `files.ttml` when present (lrc.red's word-timed TTML,
    `lrc:timing="Word"`). Its `<head>` declares the track's agents
    (`ttm:agent type="…" xml:id="…"`, no names) and its `<body>`
    attributes every line to one: `<p>` carries `ttm:agent`,
    falling back to the enclosing `<div>`, then `<body>`;
    backing-vocal words nest inside the main `<p>` as
    `ttm:role="x-bg"` spans. A TTML fetch failure is not an error —
    the word-sync hit stands, the agent metadata is simply absent.
    Origin overridable via `ONZOKU_LRARED_BASE`
    (default `https://lrc.red`).
  - **Word sync (delta v1.11, refined v1.13):** word-synced records
    carry a `lyricsfile` YAML (open format: per-line `start_ms`/`end_ms`,
    per-word `words[].start_ms`). Onzoku parses it; `enhanced=true`
    responses use the real per-word timings for `cueLine` (byte offsets
    derive from the word sequence). The provider cache record carries
    the lyricsfile so an enhanced request after a restart needs no
    refetch. **Caveat (delta v1.13):** LRCLIB also serves records
    whose lyricsfile has zero `words[]` entries (line-level only), so
    `cueLine` is emitted only when the file actually carries word
    entries; lines of a word-synced file without word entries get a
    whole-line cue.
   - **Enhanced preference (delta v1.12, refined v1.13, extended
     v1.15, re-walked v1.23):** for `enhanced=true`, a provider result with real
     word-level timing (a `lyricsfile` with word entries) displaces
     stored line-level LRC — stored LRC carries no word timing, and
     since delta v1.13 line-level sources emit no `cueLine` at all, a
     real word-synced source is strictly better. Stored still wins
     when the provider has no word timing (miss, plain, or line-level
     only, including a wordless lyricsfile); the classic
     (non-enhanced) preference is unchanged (stored wins, provider
     last resort). `enhancedSource=provider` bypasses stored entirely
     (diagnostic override). **Within the chain (delta v1.15, re-ranked
     v1.17, superseded v1.23, word-priority v1.24):** over the
     user's source hierarchy (default chain lrclib → lrc.red → qq;
     the v1.15/v1.17 total order no longer applies) — classic
     requests: the first enabled source with real lyrics wins and
     the walk stops. Enhanced requests prioritize word sync: a
     line-level or plain hit is held as the fallback (the first such
     hit in walk order) and the walk keeps looking — the first
     word-synced hit wins wherever it sits in the user's list, so a
     word result from a lower-ranked source beats a line result from
     a higher-ranked one; if no source serves word sync, the held
     fallback is the result. A line-level disk-cache entry is
     provisional for enhanced requests: the live chain is
     re-checked against the user's walk — a word-synced winner
     upgrades the entry, which is then final; a line-level outcome
     leaves it as-is (and a provisional entry outranking the live
     fallback is served — no downgrade). Word-synced entries are
     served straight from cache.
   - **Provenance (delta v1.12, refined v1.13):** every resolution
     logs one `msg=lyrics` debug line — `source`
     (`stored:sidecar:<path>` / `stored:embedded` / `lrclib` /
     `lrc.red` / `none` / `unknown` for pre-provenance cache),
     `timing` (`word` = real per-word onsets, `line` = line-level
     only, `plain` = no timing, `-` = no lyrics), `cached`, and `ref`
     (the LRCLIB / lrc.red track page, or the file path for stored
     lyrics). Provenance is persisted in the provider cache envelope
     so cache hits log the truth.
- **`songLyrics` extension — full conformance:**
  - `getLyricsBySongId` + `enhanced` param
  - `getLyrics` (artist/text), `getLyricsByArtist`
  - **line types**: verse / chorus / bridge / intro / outro / instrumental
  - **v2 payload: token-level (karaoke) timing** — synced lines with
    per-token offsets, so the client can render word-level highlighting.
    **agents[] (delta v1.18):** multi-voice attribution from the lrc.red
    TTML (fetch + parse rules in the provider facts above; full shape in
    the delta entry): `agents[]` lists exactly the voices that own lines
    in the TTML head's declaration order — main artist first,
    features after (delta v1.20); every attributed `cueLine`
    carries `agentId`;
    `role:"bg"` cueLines are stacked sub-lines of their parent, never a
    grid column; a solo track emits neither `agents[]` nor `agentId`.
  - Payload source: sidecar/embedded LRC (synced or unsynced) → provider
    synced/unsynced → plain text. Line types derived from LRC `[...]`
    metadata tags / provider fields where present, else `unknown`.
- **Conformance proof:** the conformance script inspects real v2 payloads
  (old clients can't render them; the kikite client will).

---

## 8. Admin API + admin panel (M7) — one panel, two hosts, LOCKED

One admin API, one panel (the client's), two hosts, no logic in the panel.

### 8.1 Access

- Any of the 3 auth modes; the account must carry the **admin** permission
  (existing `user_props`). `tokenInfo` already exposes it.
- **Client-side gating (kikite spec delta):** the client shows
  "Server admin" (Settings → [server]) **only when** the server advertises
  the Onzoku extension (below) **and** `isAdmin` — on any other server there
  is no admin surface anywhere in the app.

### 8.2 Onzoku detection + admin API surface

- **Detection:** `getOpenSubsonicExtensions` advertises a
  **`onzoku/v1`** extension (name + server version + capability list). This is
  the only thing the client probes; it doubles as the Onzoku version signal.
- **Standard admin** (Subsonic): `createUser` / `modifyUser` / `deleteUser`
  with permission flags + `user_library_access` management.
- **Onzoku-namespaced endpoints** (`/rest/onzoku/…`, XML+JSON, admin only):
  | Endpoint | Purpose |
  |---|---|
  | `onzoku/apiKey` (create / list / revoke; label + optional expiry) | same hashed, expiring, cached tokens the client + deep links use |
  | `onzoku/scan` (trigger / status / force, per library) | drives the Scan area on both hosts |
  | `onzoku/server` | version, uptime, DB size/FTS health, FFmpeg presence, library counts |
  | `onzoku/logs` | ring-buffer query: level filter, text search, tail cursor, limit (§8.4) |
  | `onzoku/logs/download` | current buffer as `.log` (plain text) |
  | `onzoku/integrations` | Last.fm / ListenBrainz link-unlink per user (OAuth flows) |
  | `onzoku/transcodeProfile` | CRUD custom profiles + per-user/per-client overrides |
  | `onzoku/library` | list/add/remove/force-rescan (DB is source of truth) |

- **API key deep linking:** stream/download/cover URLs accept the API key
  directly (existing) — the client's `dino://add-server` / share deep links
  embed a scoped, optionally expiring key.

### 8.3 Web host at `/admin/` (bundled client panel)

- The panel is the client's admin UI (§1); the server bundles a **web build
  of it** and serves it at `/admin/` (`go:embed`, always present — single
  binary, version-locked to its own admin API).
- **One area set, same names and order on every surface: Overview · Scan ·
  Users · Keys · Integrations · Transcode · Logs.** The web host shows the
  five ops essentials: **Overview** (vitals, live scan card with
  phase/processed/total, server info) · **Scan** (per-library status /
  trigger) · **Users** (list) · **Keys** (quick create/revoke) · **Logs**
  (§8.4); the client shows all seven. Chrome is identical on every surface
  — Onzoku logo, **‹ Exit admin** row below it, server chip — and exit is
  host-provided (web: server root; client: back to the app where you left
  off); at phone width the sidebar becomes horizontal segments (back header
  = exit). (Client's former "Server" area is split: server info → Overview,
  log preview → Logs as the full viewer — no "View all" step.)
- Design tokens are the client's (teal accent, dark) — the panel is the
  client.
- While a scan is in progress the primary action is **Pause**; idle shows
  **Trigger scan** (state-paired buttons, not both primary).
- Headless-first: this is the surface for when no client app is open.

### 8.4 Server logs (decision #30)

- **Ring buffer: last 5 000 lines** in memory (`ONZOKU_LOG_RING`), fed by the
  structured logger.
- `onzoku/logs`: query params `level` (info/warn/error), `q` (substring
  search), `after` (sequence cursor for tailing), `limit`. The viewer is
  **one identical layout on every surface** (level filter · text search ·
  auto-refresh · `.log` download): the web-host Logs area and the client's
  Logs area both poll with `after` for auto-refresh.
- **Client app logs are a separate thing** (kikite spec, client side):
  Settings → Diagnostics → App logs — drift-backed ring buffer in the app,
  filter All/Warn/Error (same labels as the server viewer), clear, export via OS share sheet with versions
  attached; visible to all users, no admin needed. Server never sees them
  except in bug-report exports.

---

## 9. Milestone plan (vertical slice — spec slice first, then build)

**Method (locked):** every milestone = (1) **spec slice written + locked** →
(2) types/DB/pure logic with unit tests, then handlers → (3) self-verify:
CI green + conformance pass on touched endpoints → (4) **owner manual test,
one-by-one, against live Docker + real library** → (5) freeze.
Per-milestone **feature branch**; merge to `main` + 0.0.x bump only after
the test pass. `main` is always runnable. **Gate (all three):** CI unit
tests green · conformance pass · owner manual list fully passed.

**Test harness legend (per test below):**
- **Dino** — old Expo mobile app (speak OpenSubsonic)
- **dino-desktop** — old React/Electron app
- **curl** — conformance script in `docs/conformance/` (XML/JSON + error
  codes)
- **browser** — `/admin/` (web host of the panel)
- every milestone is tested against a **live Docker container + the
  owner's real library**, never stubs.

### M0 — Foundation
- Config/env/flags per §4.3 (default port 4100); graceful shutdown;
  structured logging + ring buffer; CI (build / `go vet` / golangci-lint /
  `go test -race` / Docker build); Dockerfile (cgo static); Makefile.
- Fix the 3 known bugs (§3.3); drop `modernc.org/sqlite`.
- Unit tests: auth (all 3 modes + API keys), XML/JSON/JSONP encoding,
  param parsing, migration runner.
- Conformance script v1: `ping` / `getLicense` / `tokenInfo` / error codes.
- **Spec slice:** §4 (config/shutdown/logging) + conformance harness
  format — **written + locked at `docs/milestones/m0-foundation.md`
  (delta v1.2).**
- **Owner test (M0 process delta, delta v1.2):** runs against the
  **local binary** (container boot/SIGTERM smoke is CI-automated): fresh
  boot from empty config → starts on 4100; SIGTERM exits clean, DB
  uncorrupt; ping / tokenInfo conform in XML and JSON; wrong password /
  bad API key → correct error codes. **From M1 onward: live Docker +
  real library per legend.**

### M1 — First playable (thin end-to-end)
- Scanner **v1: full scans** — walk+manifest (`scan_file` from day one) →
  go-taglib + avo parse → batched commits; worker pool.
- Ingestion: tracks/albums/artists/folders normalized; FTS5 populated.
- Browse: `getMusicDirectory` / `getArtists` / `getAlbum` /
  `getAlbumList2` / `getSong` / `search2` / `getGenres` / `getIndexes`.
- Raw stream + download (Range); embedded covers served as-is.
- Real `startScan` / `getScanStatus` — persisted state, **true totals**
  (jank #1, #12 fixed).
- **Spec slice:** §5.1 (v1 subset) + §3.4 registrations.
- **Owner test:**
  - **Dino + dino-desktop:** add Onzoku server (all 3 auth modes, each once) →
    scan the real library → browse → **music plays** → covers show.
  - **curl:** scan status during scan shows real `processed/total` and
    completes; `getScanStatus` after restart is consistent; stream Range
    request returns 206.

### M2 — Scanner completion + cover pipeline
- Incremental: diff → work items (§5.1 table); (path,mtime,size) skip;
  single open per file.
- **Move detection** (size+mtime, hash tiebreaker) — ID + history preserved.
- `.lrc` sidecar pickup (trivial work item, no re-parse).
- **Cover chain v2**: folder art → CAA fill-only (background phase,
  rate-limited) + resize tiers 120/220/384 via imaging; orphan cleanup
  deletes files + rows.
- FTS5 incremental per work item; **multi-library** (independent
  scans/status); inotify opt-in; persisted resumable scan state
  (kill mid-scan → restart → continues).
- **Spec slice:** §5 (full) + §5.5/§5.6.
- **Owner test:**
  - **curl:** incremental rescan speed on a 12k-track library (expect
    seconds, not minutes); change one tag → only that track re-parsed (log
    assertion); add/remove/rename files → correct DB + FTS.
  - **Dino:** move a folder → stars/play counts survive; delete a `.lrc`
    → lyrics fall back; add `cover.jpg` to an art-less album → appears.
  - **Dino + dino-desktop:** albums with no local art get CAA-filled
    covers; albums with local art are never overwritten (check before/
    after on a tagged sample).
  - **curl:** kill -9 mid-scan → restart → `getScanStatus` resumes;
    force-rescan per library.

### M3 — Streaming + transcoding
- FFmpeg pipeline + profiles + per-user/client overrides (§6).
- `maxBitRate`/`format` resolution rules; `transcodeOffset`; Range/resume
  on raw and transcode; transcode cache + eviction; concurrency bound.
- **Spec slice:** §6.
- **Owner test:**
  - **curl:** `stream?maxBitRate=96&format=opus` → actual delivered
    bitrate/format within contract (probe the response); no params → raw;
    `format=mp3&maxBitRate=128` → 128k mp3; mid-stream seek via
    `transcodeOffset` + Range 206.
  - **Dino:** quality selection over Wi-Fi vs a throttled profile (cellular
    simulation) — effective quality matches the request; kill client mid-
    stream → ffmpeg process reaped.

### M4 — Lyrics
- LRCLIB + lrc.red providers (cache, rate-limit, fail-through).
- `songLyrics` full: `getLyricsBySongId` + `enhanced`, line types,
  **v2 karaoke tokens**; `getLyrics` / `getLyricsByArtist`.
- Embedded/sidecar precedence with source recorded (§5.6).
- **Spec slice:** §7.
- **Owner test:**
  - **curl:** v2 payload inspection on 3 classes of tracks — synced
    sidecar, embedded-only, provider-only (line types present, token
    timing valid offsets, unsynced fallback for plain-text).
  - **Dino:** synced lyrics still render (old app = v1 consumer
    regression); provider lyrics appear for a track with no local source.

### M5 — Scrobbling
- Local history + **`getScrobbles`** (register route).
- **Last.fm:** OAuth link (admin integration), **async** scrobble queue,
  loved (star) sync; **ListenBrainz** per-user submit.
- Threshold: submit only ≥ `min(duration/2, 240s)`; correct scrobble-on-skip.
- **Spec slice:** threshold rules + queue/retry semantics.
- **Owner test:**
  - **Dino:** play 5 tracks (1 skipped early) → `getScrobbles` (curl)
    shows exactly the right 4, no dupes on re-play.
  - **Dino + curl:** scrobble → verify on **Last.fm** web (async, ≤
    minutes) + **ListenBrainz** submissions page; star a track → loved
    sync on Last.fm.

### M6 — Library features
- Multi-user surface: user mgmt API depth (permissions,
  `user_library_access`), per-user stats isolation.
- **Shares** — public URLs, optional expiry/password, list/edit/delete.
- **Podcasts** — RSS worker (channel add/refresh, episode download,
  `getPodcasts` family).
- **Internet radio** — station CRUD, stream pass-through.
- **Uploads** — `upload.view` per §5.9 (folder target, default upload
  folder, format whitelist, size cap, immediate single-file ingest).
- **Spec slice:** share URL scheme + expiry/password; podcast worker
  cadence/limits.
- **Owner test:**
  - **Dino + dino-desktop:** create second user (curl admin) → login as
    both → library access respected; stats isolated.
  - **Dino:** create share → open URL in a browser (logged-out) → streams;
    expiry/password variants.
  - **Dino:** add podcast feed → episodes appear → play; radio station
    CRUD + stream.
  - **Dino:** upload a file (folder target + default folder) → appears
    in the library and streams; bad extension rejected; >500 MB
    rejected.

### M7 — Admin API + bundled client panel
- Admin API per §8.2 (standard + Onzoku-namespaced), incl. **log ring-buffer
  query + download**; `onzoku/v1` extension advertised.
- Web host: the client panel's **web build** at `/admin/` (`go:embed`;
  five ops essentials — Overview / Scan / Users / Keys / **Logs**); CI
  bundles it into the binary.
- **Spec slice:** §8 (endpoint shapes frozen for the client delta).
- **Owner test:**
  - **browser:** full panel pass — trigger scan from the Scan area, watch
    live progress, Pause/Trigger pairing; create + revoke a key; user
    list; Logs area: level filter, search, auto-refresh, `.log` download.
  - **curl:** every `onzoku/*` endpoint conformance; non-admin user →
    403; `getOpenSubsonicExtensions` lists `onzoku/v1`.
  - **Dino:** still fully functional (regression).

### M8 — Hardening → 1.0.0
- Load test (N concurrent streams + transcodes; DB contention).
- Error-code conformance sweep (all endpoints, XML+JSON).
- Security review: auth edge cases, path traversal on stream/download,
  key hashing, share URL entropy, rate limits on CAA/LRCLIB/lrc.red.
- Changelog, docs, release **1.0.0** (Docker + standalone binary).
- **Spec slice:** conformance sweep matrix.
- **Owner test:**
  - **Dino + dino-desktop:** full regression pass — one feature at a time
    against the 1.0.0 binary (auth ×3, browse, play raw/transcoded,
    playlists, stars, shares, lyrics, scrobble, scan, downloads).
  - **curl:** conformance sweep 100% pass.

---

## 10. Testing strategy

**Philosophy (same as client):** pure logic is the backbone and gets heavy
unit testing; everything else is verified manually, one feature at a time,
by the owner, per milestone.

### 10.1 Unit tests (heavy)

| Module | What gets tested |
|---|---|
| **Scanner diff** | every row of the §5.1 work-item table (change/add/move/delete/sidecar/folder-art/skip) on fixture trees, incl. (path,mtime,size) edge cases |
| **Move detection** | size+mtime match, hash tiebreaker, ID + history preservation |
| **Artist parsing** | featured-artist roles, TPE2 album-artist, structured split fixtures |
| **Tag ingest** | go-taglib/avo output per format (flac/mp3/ogg/opus/m4a/aac/wav/aiff/ape/wv/dsf fixture files) |
| **Cover chain** | embedded → folder → CAA precedence; folder art replaces CAA fill, never embedded; tier generation |
| **Lyrics** | LRC parse (multi-timestamp lines, offsets), USLT/SYLT extract, source recording + fallback, v2 token-timing construction |
| **Stream resolution** | §6 maxBitRate/format decision table (raw vs transcode, per-user/client override) |
| **Scrobble** | threshold `min(dur/2, 240s)`, skip/seek cases, dedupe, async queue retry |
| **Auth** | 3 modes + API keys (hash, expiry, cache), error codes |
| **Encoding** | XML/JSON/JSONP envelope, error mapping |
| **Scan state** | resumability (persist → restore), phase/processed/total accounting |

- `go test -race` in CI; fixture audio files committed under
  `internal/*/testdata/`.

### 10.2 Conformance script (`docs/conformance/`)

- curl-based (or Go, same runner), per-milestone endpoint list; asserts
  envelope, error codes, **and content** (delivered codec/bitrate via
  `ffprobe`, v2 lyrics token shape, scan status math).
- Runs in CI against a throwaway container with a fixture library; the full
  matrix runs against the owner's live Docker box at gate time.

### 10.3 Manual (owner, one-by-one)

- Every §9 milestone has its explicit **owner test list** above; a milestone
  freezes only when the list is fully passed. The harness is marked per
  test (Dino / dino-desktop / curl / browser).

---

## 11. Risk register

| Risk | Blast radius | Mitigation | Fallback |
|---|---|---|---|
| go-taglib coverage of **ape/wv/dsf** | M1 ingest | format-coverage unit tests with real fixtures per format | avo-probe-only metadata for exotic formats (stream raw, minimal tags) |
| cgo static Docker build (libtag) | M0/M1 | standard static recipe; CI builds the image every push | multi-stage with static libtag from a pinned toolchain image |
| FFmpeg absent/mismatched at runtime | M3 | startup check + `onzoku/server` reports version; clear error in stream | raw-only mode with a logged warning (server still playable) |
| CAA rate limits during big backfills | M2 fill phase | background phase, rate-limited + parallel + cached; never blocks scans | fill resumes later; local art untouched either way |
| LRCLIB / lrc.red API drift | M4 | provider adapters behind one interface; conformance fixtures | fail-through to "no lyrics"; other provider; local sources always win |
| SQLite write contention (streams + scan + stats) | M8 | single writer (WAL), batched commits, scan pauses writes under load | per-milestone load test surfaces it early; delta v1.5: Postgres primary (MVCC readers) largely mitigates |
| Transcode CPU saturation (concurrent) | M3 | bounded worker pool, queue; per-profile limits | lower concurrency default |
| 12k+ track library scan time regression | M2 | true-incremental by design; CI fixture library sized ~10k | worker count knob |

---

## 12. Open items (non-blocking)

1. **Final naming** — "Onzoku" / client "Dino" / `dino://` are placeholders;
   settled together in one rename batch (constants block §1 makes it cheap).
2. ~~Default port 4100 vs 5972~~ — **resolved at v1.0 lock: 4100** (matches
   mockups); the `5972` code placeholder is replaced in M0.
3. Jukebox design pass — later, with a proper design (not 1.0).
4. **AudioMuse-AI** — owner decides whether to run the service; the
   integration is implemented (delta v1.33, §13), so the decision is
   "link it", not "design it".

---

## 13. P2 — AudioMuse-AI integration (delta v1.1, decided
2026-11-02; **implemented in delta v1.33**, except `getQuickPicks`)

Post-1.0 **optional** integration. When AudioMuse is not linked, Onzoku
behaves exactly as specified in §1–§12 — the client falls back to
`getSimilarSongs2` (§2). Nothing in 1.0 assumes AudioMuse exists.

**Implementation status (delta v1.33):** the link row + admin
link/unlink, `getSonicSimilarTracks`, `findSonicPath`, the
`sonicSimilarity` advertisement (linked-only), and the moods
enrichment pass are implemented and conformed on both engines
(`docs/conformance/v133-pass.sh` / `v133-pass-pg.sh`). The mix
algorithm (overscan 3×/min 30, top-quartile-always + uniform random
from the rest, distance-ordered) and the candidate-SET cache
((item_id, overscan), ~1 h) are implemented exactly as specified.
What this section does not pin down, as implemented: (1) the
per-entry `similarity` value — `similar_tracks.distance` is
1 − cosine of the 200-dim embeddings (verified live), so
similarity = 1 − distance; `find_path` nodes carry no distance, so
per-node similarity = 1 − cosine(node.embedding, start.embedding)
and `total_distance` (a different metric) is never a similarity
source; (2) the mood mapping is a fixed label table (genre moods
first) over `/api/map`'s single top label per track, not a free-form
mood/axis vector — the §5.8 precedence rule (AudioMuse overwrites
AcousticBrainz / scanner values; albums recompute as the deduped
union) is as specified. `onzoku/v1 getQuickPicks` remains the P2
remainder (still unimplemented).

- **Integration model — server-level, not per-user** (mirrors dinosonic):
  one link for the whole server — `AUDIOMUSE_URL` + `AUDIOMUSE_API_TOKEN`
  (env vars + admin API, §4.3/§8). Admin panel → **Integrations**: a single
  server-wide link row (same row pattern as Last.fm / ListenBrainz, but
  one row — no OAuth, no per-user state).
- **Prerequisite:** AudioMuse-AI is a **separately self-hosted service**
  (own Postgres + workers; full-library analysis run; 8 GB RAM / AVX2
  class). The owner decides whether to run it — Onzoku never bundles it.
- **When linked:**
  - **Moods enrichment** — background phase (§5.8, same pattern as CAA
    fill): per-track mood/axis data pulled into `moods_json`, taking
    precedence over AcousticBrainz and scanner values.
  - **Sonic similarity endpoints** — `getSonicSimilarTracks` +
    `findSonicPath` registered, and **`sonicSimilarity` advertised in
    `getOpenSubsonicExtensions` only while linked** — the client's
    capability probe then switches its instant-mix source (client spec
    §5.2 / §6.11). Implementation is a **precomputed-embedding lookup**
    (AudioMuse computes similarity at analysis time, no live analysis) —
    must land in tens of ms.
  - **Mix generation — overscan + sample (anti-repetition):** the
    embedding lookup is deterministic — the same seed would return the
    same list on every request. So a request for `size` tracks first
    resolves the **top `3× size` candidates** (min 30) and then **samples
    the final queue**: the top quartile of that candidate set (closest to
    the seed) is always included, the remainder is filled by uniform
    random from the rest. The final queue is **ordered by sonic distance
    to the seed** so the mix still flows (seed first). Fresh sample on
    every request → Radio on the same track yields a **different mix each
    time**. (`findSonicPath` stays deterministic — a path is a path.)
  - **Mix cache — cache the candidate set, not the final queue:** keyed
    `(seed id, size)`, short TTL (~1 h). It stores the deterministic
    top-`3×size` candidate list (the expensive AudioMuse lookup), never
    the sampled queue; the per-request sampling above runs against the
    cached set, so a repeat Radio is both fast *and* fresh.
  - **`onzoku/v1 getQuickPicks`** — promoted from the client spec's v1.1
    candidate: server-side pick cards + prebuilt queues (seed + 30–50
    tracks). The listening-history half is computed from Onzoku's own
    `track_stats` (AudioMuse cannot read Onzoku's scrobbles — Onzoku is not a
    server it supports); the sonic half from AudioMuse. Sampling here is
    **seeded by (date, user)** instead of per-request random — stable
    within a day, consistent across devices, mirroring the client's
    daily-seed recipe (client spec §6.11). Makes the Quick picks row
    cross-device consistent.
- **Out of scope for this integration:** per-user AudioMuse state, any
  UI of our own for the AudioMuse service, live (non-cached) similarity
  computation in the request path.
