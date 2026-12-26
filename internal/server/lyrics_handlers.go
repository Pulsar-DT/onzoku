package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
	"github.com/pulsar-dt/onzoku/internal/types"
)

type storedLyricEntry struct {
	Text   string `json:"text"`
	Source string `json:"source"`
}

func localLyrics(b []byte) (string, string) {
	if len(b) == 0 {
		return "", ""
	}
	var entries []storedLyricEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		return "", ""
	}
	for _, e := range entries {
		if strings.TrimSpace(e.Text) != "" {
			return e.Text, e.Source
		}
	}
	return "", ""
}

// ensureTrackLyrics populates track.Lyrics from the database when it has not
// been loaded yet (general track list/lookup queries omit t.lyrics).
func (s *Server) ensureTrackLyrics(ctx context.Context, userID string, track *db.TrackModel) {
	if track == nil || len(track.Lyrics) > 0 || track.ID == "" || s.store == nil {
		return
	}
	var (
		raw []byte
		err error
	)
	if userID != "" && s.store.Tracks != nil {
		raw, err = s.store.Tracks.GetTrackLyrics(ctx, userID, track.ID)
	} else if s.store.Scanner != nil {
		raw, err = s.store.Scanner.GetLyrics(ctx, track.ID)
	}
	if err == nil && len(raw) > 0 {
		track.Lyrics = raw
	}
}

func (s *Server) resolveLyrics(ctx context.Context, artist, title, album string, track *db.TrackModel, enhanced, skipStored bool) (string, string, string, lyricsSource) {
	if lyricPrefFrom(ctx) == nil {
		ctx = s.ctxWithUserLyricPrefs(ctx)
	}

	var (
		stored    string
		storedSrc string
		trackPath string
		dur       float64
		isrcs     []string
		sidecar   sidecarLyrics
	)
	if track != nil {
		dur = track.Duration
		trackPath = track.Path
		stored, storedSrc = localLyrics(track.Lyrics)
		isrcs = track.ISRCJSON
		if track.Path != "" {
			sidecar = readSidecarLyrics(track.Path)
		}
	}

	prefs := lyricPrefFrom(ctx)
	if prefs == nil {
		prefs = defaultLyricPrefs()
	}
	tiered := isTieredLyricPrefs(prefs)
	traceOpts := lyricTraceFrom(ctx)

	// Sidecar .lrc / .lyricsfile.yaml files on disk are served directly without
	// re-fetching from external providers unless explicitly bypassed.
	// When enhanced word-sync lyrics are requested and the sidecar only has line/plain
	// lyrics, fall through to consult word-sync providers so autoSaveSidecarLyrics can
	// upgrade to .lyricsfile.yaml, while keeping the sidecar as a guaranteed fallback.
	var sidecarFallbackText string
	if !skipStored && !traceOpts.SkipCache && !traceOpts.AllProviders && sidecar.found() {
		text := strings.TrimSpace(sidecar.text())
		if text != "" {
			if !enhanced || sidecar.HasWordSync {
				file := ""
				wordSync := false
				if enhanced && sidecar.HasWordSync {
					file = sidecar.LyricFile
					wordSync = true
				}
				lineSync := wordSync || hasLRC(text)
				src := lyricsSource{
					Source:   sidecar.effectiveSource(),
					WordSync: wordSync,
					LineSync: lineSync,
					Cached:   sidecar.Provider != "",
					Ref:      sidecar.primaryPath(),
					Steps: []providerStep{{
						Provider:  "sidecar",
						Consulted: true,
						Outcome:   "hit",
						Rank:      rankName(timingRank(file, lineSync, text)),
						Detail:    sidecar.stepDetail(),
					}},
				}
				s.log.Debug("lyrics", "artist", artist, "title", title,
					"source", src.Source, "timing", src.timing(), "cached", src.Cached, "ref", src.Ref)
				return text, file, "", src
			}
			sidecarFallbackText = text
		}
	}
	if sidecar.found() {
		if scText := strings.TrimSpace(sidecar.text()); scText != "" {
			stored = scText
			storedSrc = "sidecar"
		}
	}

	storedRank := rankName(0)
	if hasLRC(stored) {
		storedRank = rankName(1)
	}
	storedMatchesTier := func(tier string) bool {
		if skipStored || strings.TrimSpace(stored) == "" {
			return false
		}
		if tier == "line" {
			return hasLRC(stored)
		}
		if tier == "plain" {
			return !hasLRC(stored)
		}
		return true
	}

	embeddedOrd := len(prefs)
	embeddedEnabled := false
	hasProviderBeforeEmbedded := false
	for _, row := range prefs {
		if row.Provider == "embedded" {
			if row.Enabled && (!tiered || storedMatchesTier(row.Quality)) && row.Order < embeddedOrd {
				embeddedEnabled = true
				embeddedOrd = row.Order
			}
		} else if row.Enabled && (enhanced || !tiered || row.Quality != "word") {
			if row.Order < embeddedOrd {
				hasProviderBeforeEmbedded = true
			}
		}
	}

	needProviders := enhanced || skipStored || traceOpts.AllProviders || !embeddedEnabled || (stored != "" && hasProviderBeforeEmbedded)
	var (
		text string
		file string
		ttml string
		src  lyricsSource
	)
	if tiered && needProviders && s.lyricProv != nil {
		text, file, ttml, src = s.lyricProv.fetchWithStored(
			ctx, artist, title, album, isrcs, dur, enhanced,
			storedLyricsContext{Text: stored, Source: storedSrc, Path: trackPath, Skip: skipStored},
		)
	} else {
		storedStep := providerStep{Provider: "stored", Consulted: !skipStored && (embeddedEnabled || traceOpts.AllProviders)}
		switch {
		case skipStored:
			storedStep.Detail = "skipped (provider-only request)"
		case !embeddedEnabled && !traceOpts.AllProviders:
			storedStep.Detail = "disabled in preference"
		case !embeddedEnabled && traceOpts.AllProviders:
			if stored != "" {
				storedStep.Outcome = "hit"
				storedStep.Rank = storedRank
				storedStep.Detail = storedSrc + " (disabled in preference)"
			} else {
				storedStep.Outcome = "miss"
				storedStep.Detail = "no non-blank stored lyric (disabled in preference)"
			}
		case stored != "":
			storedStep.Outcome = "hit"
			storedStep.Rank = storedRank
			storedStep.Detail = storedSrc
		default:
			storedStep.Outcome = "miss"
			storedStep.Detail = "no non-blank stored lyric"
		}

		var provSteps []providerStep
		if needProviders && s.lyricProv != nil {
			text, file, ttml, src = s.lyricProv.fetch(ctx, artist, title, album, isrcs, dur, enhanced)
			provSteps = src.Steps
		}
		if !skipStored && embeddedEnabled && stored != "" && (text == "" || !enhanced || !src.WordSync) {
			text, file, ttml, src = stored, "", "", lyricsSource{Source: "stored:" + storedSrc, LineSync: hasLRC(stored), Ref: trackPath}
		}
		src.Steps = append([]providerStep{storedStep}, provSteps...)
	}
	servedFromSidecar := false
	if sidecarFallbackText != "" {
		sidecarLineSync := hasLRC(sidecarFallbackText)
		sidecarRank := timingRank("", sidecarLineSync, sidecarFallbackText)
		if text == "" || timingRank(file, src.LineSync, text) <= sidecarRank {
			prevSteps := src.Steps
			if src.Source != "stored:sidecar" {
				prevSteps = append(prevSteps, providerStep{
					Provider:  "sidecar",
					Consulted: true,
					Outcome:   "hit",
					Rank:      rankName(sidecarRank),
					Detail:    sidecar.stepDetail(),
				})
			}
			text = sidecarFallbackText
			file = ""
			ttml = ""
			servedFromSidecar = true
			src = lyricsSource{
				Source:   sidecar.effectiveSource(),
				LineSync: sidecarLineSync,
				Cached:   sidecar.Provider != "",
				Ref:      sidecar.primaryPath(),
				Steps:    prevSteps,
			}
		}
	}
	if src.Source == "" {
		src.Source = "none"
	}
	if !strings.HasPrefix(src.Source, "stored:") && text != "" {
		src.Instrumental = src.Instrumental || !hasLyricLines(text)
	}
	if enhanced && !servedFromSidecar && track != nil && track.Path != "" && text != "" && !traceOpts.SkipCache && !skipStored && isExternalLyricsProvider(src.Source) {
		s.autoSaveSidecarLyrics(ctx, track, text, file, src.Source)
	}
	s.log.Debug("lyrics", "artist", artist, "title", title,
		"source", src.Source, "timing", src.timing(), "cached", src.Cached, "ref", src.Ref)
	return text, file, ttml, src
}

func buildStructuredLyrics(track *db.TrackModel, text, lyricFile, ttml string, enhanced bool, src lyricsSource) *types.StructuredLyrics {
	var sl *types.StructuredLyrics
	if enhanced && lyricFileHasWords(lyricFile) {
		if lf, err := parseLyricFile(lyricFile); err == nil && len(lf.Lines) > 0 {
			sl = structuredLyricsFromLyricFile(track, lf, ttml)
		}
	}
	if sl == nil {
		p, err := parseLyrics(text)
		if err != nil || p == nil {
			p = &parsedLyrics{Lang: langUnknown}
			p.Lines = []parsedLine{{Value: text}}
		}
		sl = &types.StructuredLyrics{
			DisplayArtist: track.Artist,
			DisplayTitle:  track.Title,
			Lang:          p.Lang,
			Offset:        p.Offset,
			Synced:        p.Synced,
			Line:          make([]types.Line, 0, len(p.Lines)),
		}
		if enhanced {
			sl.Kind = "main"
		}
		for _, ln := range p.Lines {
			l := types.Line{Value: ln.Value}
			if ln.HasStart {
				l.Start = &ln.Start
			}
			if enhanced && ln.Type != lineTypeUnknown {
				l.Type = ln.Type
			}
			sl.Line = append(sl.Line, l)
		}
	}
	if enhanced && src.Source != "" && src.Source != "none" {
		sl.Source = src.Source
		sl.Timing = src.timing()
		sl.Instrumental = src.Instrumental
	}
	return sl
}

func structuredLyricsFromLyricFile(track *db.TrackModel, lf *lyricFile, ttml string) *types.StructuredLyrics {
	sl := &types.StructuredLyrics{
		DisplayArtist: track.Artist,
		DisplayTitle:  track.Title,
		Lang:          lf.Lang,
		Synced:        true,
		Kind:          "main",
		Line:          make([]types.Line, 0, len(lf.Lines)),
		CueLine:       make([]types.CueLine, 0, len(lf.Lines)),
	}

	var refs map[int]ttmlLineRef
	var declared []string
	if doc := parseTtml(ttml); doc != nil {
		refs = doc.ByStart
		declared = doc.AgentOrder
	}
	owning := make(map[string]bool)
	for _, wl := range lf.Lines {
		if r, ok := refs[wl.Start]; ok {
			owning[r.Agent] = true
		}
	}
	order := make([]string, 0, 2)
	for _, id := range declared {
		if owning[id] {
			order = append(order, id)
		}
	}
	seen := make(map[string]bool)
	for _, id := range order {
		seen[id] = true
	}
	for _, wl := range lf.Lines {
		if r, ok := refs[wl.Start]; ok && owning[r.Agent] && !seen[r.Agent] {
			seen[r.Agent] = true
			order = append(order, r.Agent)
		}
	}
	multi := len(order) >= 2
	for j, id := range order {
		role := "voice"
		if j == 0 {
			role = "main"
		}
		if multi {
			sl.Agents = append(sl.Agents, types.Agent{ID: id, Role: role})
		}
	}

	for i, wl := range lf.Lines {
		value := wl.Value
		if wv := concatWordValues(wl.Words); wv != "" {
			value = wv
		}
		start := wl.Start
		l := types.Line{Value: value, Start: &start}
		if wl.End > 0 {
			end := wl.End
			l.End = &end
		}
		sl.Line = append(sl.Line, l)

		out := cueLineFromWordLine(i, wl)
		if out.Value == "" {
			out.Value = value
		}
		cl := types.CueLine{Index: out.Index, Start: out.Start, End: out.End, Value: out.Value}
		if multi {
			if r, ok := refs[wl.Start]; ok {
				cl.AgentID = r.Agent
				if r.Bg {
					cl.Role = "bg"
				}
			}
		}
		for _, q := range out.Cue {
			cl.Cue = append(cl.Cue, types.Cue{
				Start:     q.Start,
				End:       q.End,
				ByteStart: q.ByteStart,
				ByteEnd:   q.ByteEnd,
				Value:     q.Value,
			})
		}
		sl.CueLine = append(sl.CueLine, cl)
	}
	return sl
}

func (s *Server) getLyricsBySongIdHandler(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)
	id := r.Form.Get("id")
	if id == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}

	enhanced := r.Form.Get("enhanced") == "true"
	if localSessionID, remoteTrackID, ok := parseFederatedTrackID(id); ok {
		if s.federatedSessions == nil || !s.sharedSessions.IsUserInSession(localSessionID, user.Username) {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			return
		}
		if localTrack, _, isLocal := s.resolveLocalContributedTrack(ctx, localSessionID, remoteTrackID); isLocal {
			s.ensureTrackLyrics(ctx, "", localTrack)
			response := subsonic.NewResponse(nil)
			response.LyricsList = &types.LyricsList{}
			if text, file, ttml, src := s.resolveLyrics(ctx, localTrack.Artist, localTrack.Title, localTrack.Album, localTrack, enhanced, false); text != "" {
				response.LyricsList.StructuredLyrics = []types.StructuredLyrics{
					*buildStructuredLyrics(localTrack, text, file, ttml, enhanced, src),
				}
			}
			s.respond(w, r, response)
			return
		}
		lyrics, err := s.federatedSessions.ResolveLyrics(ctx, localSessionID, remoteTrackID, enhanced)
		if err != nil {
			if errors.Is(err, errSessionForbidden) {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrForbidden))
			} else {
				s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			}
			return
		}
		response := subsonic.NewResponse(nil)
		response.LyricsList = &types.LyricsList{
			StructuredLyrics: lyrics,
		}
		s.respond(w, r, response)
		return
	}

	track, err := s.store.Tracks.GetTrack(ctx, user.ID, id)
	if err != nil || track == nil {
		if fallbackTrack, _ := s.resolveSessionTrackFallback(ctx, user.Username, id); fallbackTrack != nil {
			track = fallbackTrack
			s.ensureTrackLyrics(ctx, "", track)
		} else {
			s.respondError(w, r, subsonic.NewError(subsonic.ErrDataNotFound))
			return
		}
	} else {
		s.ensureTrackLyrics(ctx, user.ID, track)
	}

	response := subsonic.NewResponse(nil)
	response.LyricsList = &types.LyricsList{}
	skipStored := r.Form.Get("enhancedSource") == "provider"
	if text, file, ttml, src := s.resolveLyrics(ctx, track.Artist, track.Title, track.Album, track, enhanced, skipStored); text != "" {
		response.LyricsList.StructuredLyrics = []types.StructuredLyrics{
			*buildStructuredLyrics(track, text, file, ttml, enhanced, src),
		}
	}
	s.respond(w, r, response)
}

func (s *Server) getLyricsHandler(w http.ResponseWriter, r *http.Request) {
	artist := r.Form.Get("artist")
	if artist == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	s.respondLyricsByArtist(w, r, artist, r.Form.Get("title"), true)
}

func (s *Server) getLyricsByArtistHandler(w http.ResponseWriter, r *http.Request) {
	artist := r.Form.Get("artist")
	if artist == "" {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrMissingParameter))
		return
	}
	s.respondLyricsByArtist(w, r, artist, r.Form.Get("title"), false)
}

func (s *Server) respondLyricsByArtist(w http.ResponseWriter, r *http.Request, artist, title string, single bool) {
	ctx := r.Context()
	user := subsonic.UserFromContext(ctx)

	var track *db.TrackModel
	tracks, err := s.store.Tracks.GetTracksByArtistTitle(ctx, user.ID, artist, title)
	if err != nil {
		s.respondError(w, r, subsonic.NewError(subsonic.ErrGeneric))
		return
	}
	for _, t := range tracks {
		if raw, lerr := s.store.Tracks.GetTrackLyrics(ctx, user.ID, t.ID); lerr == nil && len(raw) > 0 {
			if lt, _ := localLyrics(raw); lt != "" {
				t.Lyrics = raw
				track = t
				break
			}
		}
	}
	if track == nil && len(tracks) > 0 {
		track = tracks[0]
	}

	artistName, titleName, album := artist, title, ""
	if track != nil {
		artistName, titleName, album = track.Artist, track.Title, track.Album
	}
	text, _, _, _ := s.resolveLyrics(ctx, artistName, titleName, album, track, false, false)

	response := subsonic.NewResponse(nil)
	if text != "" {
		ly := types.Lyrics{Artist: artistName, Title: titleName, Value: text}
		if single {
			response.Lyrics = &ly
		} else {
			response.LyricsList = &types.LyricsList{Lyrics: []types.Lyrics{ly}}
		}
	} else if !single {
		response.LyricsList = &types.LyricsList{}
	}
	s.respond(w, r, response)
}
