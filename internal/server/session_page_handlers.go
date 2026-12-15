package server

import (
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/pulsar-dt/onzoku/internal/webclient"
)

var sessionJoinCodeRe = regexp.MustCompile(`^[A-Za-z0-9]{4,16}$`)

var sessionHandoffTmpl = template.Must(template.New("session_handoff").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="0;url={{.DeepLink}}">
<title>Join Listen-Along · Kikite</title>
<style>
  :root { color-scheme: dark light; }
  body { font-family: system-ui, -apple-system, sans-serif; margin: 3rem auto; max-width: 34rem; padding: 0 1.25rem; background: #0f0f11; color: #eceef2; }
  h1 { font-size: 1.4rem; margin-bottom: .5rem; }
  p { color: #9ca3af; line-height: 1.5; }
  .actions { display: flex; flex-wrap: wrap; gap: .75rem; margin: 1.25rem 0 1.5rem; }
  .open-app { display: inline-block; padding: .6rem 1.2rem; border-radius: 6px; background: #3b82f6; color: #fff; text-decoration: none; font-weight: 500; }
  .open-app:hover { background: #2563eb; }
  .open-web { display: inline-block; padding: .6rem 1.2rem; border-radius: 6px; background: #1f2430; color: #eceef2; border: 1px solid #323846; text-decoration: none; font-weight: 500; }
  .open-web:hover { background: #2a3140; }
  .details { background: #16181d; border: 1px solid #262a34; border-radius: 8px; padding: .9rem 1rem; margin-top: 1rem; }
  .detail-row { display: flex; flex-direction: column; gap: .2rem; margin-bottom: .7rem; }
  .detail-row:last-child { margin-bottom: 0; }
  .detail-label { font-size: .75rem; text-transform: uppercase; letter-spacing: .06em; color: #9ca3af; }
  .detail-value { font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace; font-size: .95rem; color: #eceef2; word-break: break-all; }
  .get-kikite { margin-top: 1.5rem; padding-top: 1rem; border-top: 1px solid #262a34; font-size: .9rem; color: #9ca3af; }
  .get-kikite a { color: #60a5fa; text-decoration: none; font-weight: 500; }
  .get-kikite a:hover { text-decoration: underline; }
</style>
</head>
<body>
<h1>Join Listen-Along</h1>
<p>Opening Kikite to join this Listen-Along session. If the app does not open automatically, choose an option below or enter the details manually.</p>
<div class="actions">
  <a class="open-app" href="{{.DeepLink}}">Open in Kikite</a>
{{- if .HasWebUI}}
  <a class="open-web" href="/session/{{.Code}}?web=1">Open in Web App</a>
{{- end}}
</div>
<div class="details">
  <div class="detail-row">
    <span class="detail-label">Join Code</span>
    <code class="detail-value">{{.Code}}</code>
  </div>
{{- if .ServerURL}}
  <div class="detail-row">
    <span class="detail-label">Server</span>
    <code class="detail-value">{{.ServerURL}}</code>
  </div>
{{- end}}
</div>
<p class="get-kikite">Don&#39;t have Kikite? <a href="https://github.com/Pulsar-DT/kikite/releases/latest" target="_blank" rel="noopener noreferrer">Download Kikite for Linux, macOS, Windows, Android &amp; iOS &rarr;</a></p>
</body>
</html>`))

const sessionInvalidCodeHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Invalid Session Link · Kikite</title>
<style>
  :root { color-scheme: dark light; }
  body { font-family: system-ui, -apple-system, sans-serif; margin: 3rem auto; max-width: 34rem; padding: 0 1.25rem; background: #0f0f11; color: #eceef2; }
  h1 { font-size: 1.4rem; margin-bottom: .5rem; }
  p { color: #9ca3af; line-height: 1.5; }
</style>
</head>
<body>
<h1>Invalid Listen-Along Link</h1>
<p>This session link does not contain a valid join code.</p>
</body>
</html>`

type sessionHandoffData struct {
	Code      string
	ServerURL string
	DeepLink  template.URL
	HasWebUI  bool
}

// sessionPageHandler serves a privacy-preserving URI handoff page for
// GET /session/<joinCode> links (e.g. from Discord Rich Presence "Join Listen-Along").
// It intentionally never queries s.sharedSessions or the database so unauthenticated
// visitors cannot probe whether a session exists or read host/track metadata.
func (s *Server) sessionPageHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	rawCode := strings.TrimPrefix(r.URL.Path, "/session/")
	if !sessionJoinCodeRe.MatchString(rawCode) {
		w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(sessionInvalidCodeHTML))
		}
		return
	}

	// Explicit opt-in to the hosted Web App SPA (?web=1).
	if r.URL.Query().Get("web") == "1" && webclient.ServeShareSPA(w, r, s.config.WebDir) {
		return
	}

	w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}

	upperCode := strings.ToUpper(rawCode)
	serverURL := s.effectivePublicURL()
	if serverURL == "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]), "https") {
			scheme = "https"
		}
		if r.Host != "" {
			serverURL = scheme + "://" + r.Host
		}
	}

	deepLink := "kikite://session/" + upperCode
	if serverURL != "" {
		deepLink += "?server=" + url.QueryEscape(serverURL)
	}

	_ = sessionHandoffTmpl.Execute(w, sessionHandoffData{
		Code:      upperCode,
		ServerURL: serverURL,
		DeepLink:  template.URL(deepLink),
		HasWebUI:  webclient.HasWebUI(s.config.WebDir),
	})
}
