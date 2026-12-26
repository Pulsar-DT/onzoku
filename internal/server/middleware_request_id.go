package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
)

const (
	requestIDHeader    = "X-Request-Id"
	maxRequestIDLength = 128
)

type requestIDContextKey struct{}

// RequestIDFromContext returns the correlation ID attached to ctx, or "" if none is present.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, ok := ctx.Value(requestIDContextKey{}).(string); ok {
		return id
	}
	return ""
}

func withRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDContextKey{}, id)
}

func sanitizeRequestID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) == 0 || len(s) > maxRequestIDLength {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' && c != '.' {
			return "", false
		}
	}
	return s, true
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return len(s) > 0
}

// extractTraceparentID parses a W3C traceparent header ("vv-<32hex>-<16hex>-<2hex>")
// and returns the lowercase 32-hex trace-id when valid and non-zero.
func extractTraceparentID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	parts := strings.Split(s, "-")
	if len(parts) != 4 {
		return "", false
	}
	if len(parts[0]) != 2 || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return "", false
	}
	if !isHexString(parts[0]) || !isHexString(parts[1]) || !isHexString(parts[2]) || !isHexString(parts[3]) {
		return "", false
	}
	if strings.EqualFold(parts[0], "ff") {
		return "", false
	}
	traceID := strings.ToLower(parts[1])
	if traceID == "00000000000000000000000000000000" {
		return "", false
	}
	return traceID, true
}

func generateRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("req-%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func resolveRequestID(r *http.Request) string {
	if r != nil {
		if id, ok := sanitizeRequestID(r.Header.Get(requestIDHeader)); ok {
			return id
		}
		if id, ok := extractTraceparentID(r.Header.Get("traceparent")); ok {
			return id
		}
	}
	return generateRequestID()
}

// requestID assigns a correlation ID to each request (from X-Request-Id, W3C traceparent,
// or a freshly generated random ID), stores it on the request context, and echoes X-Request-Id
// on the response.
func (s *Server) requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := resolveRequestID(r)
		w.Header().Set(requestIDHeader, reqID)
		next.ServeHTTP(w, r.WithContext(withRequestID(r.Context(), reqID)))
	})
}

type panicWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *panicWriter) WriteHeader(code int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *panicWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(p)
}

func (w *panicWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *panicWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// recoverPanic catches panics in downstream HTTP handlers, logs the panic value,
// stack trace, request correlation ID, and path, and returns a 500 Internal Server Error
// if no response has been written yet.
func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pw := &panicWriter{ResponseWriter: w}
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			// Preserve net/http's sentinel abort panic semantics.
			if rec == http.ErrAbortHandler {
				panic(http.ErrAbortHandler)
			}

			s.httpMetrics.panicsTotal.Add(1)
			reqID := RequestIDFromContext(r.Context())
			if s.log != nil {
				s.log.Error("http handler panic recovered",
					"reqId", reqID,
					"method", r.Method,
					"path", accessLogPath(r.URL.Path),
					"panic", fmt.Sprint(rec),
					"stack", string(debug.Stack()),
				)
			}

			if pw.wroteHeader {
				return
			}

			pw.Header().Set("X-Content-Type-Options", "nosniff")
			if reqID != "" {
				pw.Header().Set(requestIDHeader, reqID)
			}
			s.applyCORSOrigin(pw, r)

			wantsJSON := r.URL.Query().Get("f") == "json" ||
				strings.HasPrefix(r.URL.Path, "/api/") ||
				strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
			if wantsJSON {
				pw.Header().Set("Content-Type", "application/json; charset=utf-8")
				pw.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(pw).Encode(map[string]any{
					"error":     "internal server error",
					"requestId": reqID,
				})
				return
			}
			pw.Header().Set("Content-Type", "text/plain; charset=utf-8")
			pw.WriteHeader(http.StatusInternalServerError)
			_, _ = pw.Write([]byte("internal server error\n"))
		}()

		next.ServeHTTP(pw, r)
	})
}
