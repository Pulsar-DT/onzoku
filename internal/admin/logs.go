package admin

import (
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/logging"
)

const (
	LogsDefaultLimit = 200
	LogsMaxLimit     = 1000
)

type LogsQuery struct {
	Level slog.Level
	Q     string
	After int64
	Limit int
}

// ParseLogsQuery validates the onzoku/logs params.
func ParseLogsQuery(level, q, after, limit string) (LogsQuery, error) {
	query := LogsQuery{Level: slog.LevelDebug, Q: strings.ToLower(q), After: -1, Limit: LogsDefaultLimit}
	if level != "" {
		switch strings.ToLower(level) {
		case "debug":
			query.Level = slog.LevelDebug
		case "info":
			query.Level = slog.LevelInfo
		case "warn":
			query.Level = slog.LevelWarn
		case "error":
			query.Level = slog.LevelError
		default:
			return LogsQuery{}, InvalidParam{"level"}
		}
	}
	if after != "" {
		n, err := strconv.ParseInt(after, 10, 64)
		if err != nil || n < 0 {
			return LogsQuery{}, InvalidParam{"after"}
		}
		query.After = n
	}
	if limit != "" {
		if n, err := strconv.Atoi(limit); err == nil {
			switch {
			case n <= 0:
				query.Limit = LogsDefaultLimit
			case n > LogsMaxLimit:
				query.Limit = LogsMaxLimit
			default:
				query.Limit = n
			}
		}
	}
	return query, nil
}

func FilterEntries(entries []logging.Entry, query LogsQuery) (out []logging.Entry, next int64) {
	if len(entries) > 0 {
		next = entries[len(entries)-1].Seq
	}
	q := strings.ToLower(query.Q)
	for _, e := range entries {
		if e.Level < query.Level {
			continue
		}
		if e.Seq <= query.After {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Line), q) {
			continue
		}
		out = append(out, e)
	}
	if out == nil {
		out = []logging.Entry{}
	}
	if len(out) > query.Limit {
		out = out[len(out)-query.Limit:]
	}
	return out, next
}

// FormatDownload renders the buffer as .log text: one `<RFC3339Nano> <LEVEL> <line>` per entry.
func FormatDownload(entries []logging.Entry) string {
	var b strings.Builder
	b.Grow(len(entries) * 80)
	for _, e := range entries {
		b.WriteString(e.Time.UTC().Format(time.RFC3339Nano))
		b.WriteByte(' ')
		b.WriteString(strings.ToUpper(e.Level.String()))
		b.WriteByte(' ')
		b.WriteString(e.Line)
		b.WriteByte('\n')
	}
	return b.String()
}
