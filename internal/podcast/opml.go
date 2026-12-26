package podcast

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/db"
	"github.com/pulsar-dt/onzoku/internal/scanner"
)

const maxOPMLSize = 5 << 20 // 5 MiB

// OPMLFeed represents a single podcast subscription entry in an OPML 2.0 document.
type OPMLFeed struct {
	Title       string `json:"title"`
	XMLURL      string `json:"xmlUrl"`
	HTMLURL     string `json:"htmlUrl,omitempty"`
	Description string `json:"description,omitempty"`
}

// OPMLRejectedEntry records a feed URL rejected during OPML import (e.g. SSRF or invalid scheme).
type OPMLRejectedEntry struct {
	XMLURL string `json:"xmlUrl"`
	Reason string `json:"reason"`
}

// OPMLImportResult summarizes the outcome of an OPML import operation.
type OPMLImportResult struct {
	Imported []OPMLFeed          `json:"imported"`
	Skipped  []string            `json:"skipped"`
	Rejected []OPMLRejectedEntry `json:"rejected"`
	Errors   []OPMLRejectedEntry `json:"errors"`
}

type opmlDocument struct {
	XMLName xml.Name `xml:"opml"`
	Version string   `xml:"version,attr"`
	Head    opmlHead `xml:"head"`
	Body    opmlBody `xml:"body"`
}

type opmlHead struct {
	Title       string `xml:"title,omitempty"`
	DateCreated string `xml:"dateCreated,omitempty"`
}

type opmlBody struct {
	Outlines []opmlOutline `xml:"outline"`
}

type opmlOutline struct {
	Text        string        `xml:"text,attr,omitempty"`
	Title       string        `xml:"title,attr,omitempty"`
	Type        string        `xml:"type,attr,omitempty"`
	XMLURL      string        `xml:"xmlUrl,attr,omitempty"`
	HTMLURL     string        `xml:"htmlUrl,attr,omitempty"`
	Description string        `xml:"description,attr,omitempty"`
	Outlines    []opmlOutline `xml:"outline,omitempty"`
}

// ExportOPML serializes podcast feeds into an OPML 2.0 XML document.
func ExportOPML(title string, feeds []OPMLFeed) ([]byte, error) {
	if strings.TrimSpace(title) == "" {
		title = "Onzoku Podcasts"
	}
	outlines := make([]opmlOutline, 0, len(feeds))
	for _, f := range feeds {
		xmlURL := strings.TrimSpace(f.XMLURL)
		if xmlURL == "" {
			continue
		}
		name := strings.TrimSpace(f.Title)
		if name == "" {
			name = xmlURL
		}
		outlines = append(outlines, opmlOutline{
			Text:        name,
			Title:       name,
			Type:        "rss",
			XMLURL:      xmlURL,
			HTMLURL:     strings.TrimSpace(f.HTMLURL),
			Description: strings.TrimSpace(f.Description),
		})
	}
	doc := opmlDocument{
		Version: "2.0",
		Head: opmlHead{
			Title:       title,
			DateCreated: time.Now().UTC().Format(time.RFC1123Z),
		},
		Body: opmlBody{Outlines: outlines},
	}
	raw, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal opml: %w", err)
	}
	return append([]byte(xml.Header), append(raw, '\n')...), nil
}

// ExportChannelsOPML converts database podcast channel models into an OPML 2.0 XML document.
func ExportChannelsOPML(title string, channels []*db.PodcastChannelModel) ([]byte, error) {
	feeds := make([]OPMLFeed, 0, len(channels))
	for _, ch := range channels {
		if ch == nil || strings.TrimSpace(ch.URL) == "" {
			continue
		}
		feeds = append(feeds, OPMLFeed{
			Title:       ch.Title,
			XMLURL:      ch.URL,
			Description: ch.Description,
		})
	}
	return ExportOPML(title, feeds)
}

// ParseOPML parses an OPML 1.x/2.0 XML document and extracts deduplicated podcast feeds,
// flattening nested category outlines.
func ParseOPML(r io.Reader) ([]OPMLFeed, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxOPMLSize+1))
	if err != nil {
		return nil, fmt.Errorf("read opml: %w", err)
	}
	if len(body) > maxOPMLSize {
		return nil, fmt.Errorf("opml exceeds %d bytes", maxOPMLSize)
	}
	var doc opmlDocument
	if err := xml.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("parse opml: %w", err)
	}

	seen := make(map[string]struct{})
	var feeds []OPMLFeed
	var walk func(outlines []opmlOutline)
	walk = func(outlines []opmlOutline) {
		for _, o := range outlines {
			xmlURL := strings.TrimSpace(o.XMLURL)
			if xmlURL != "" {
				key := strings.ToLower(xmlURL)
				if _, dup := seen[key]; !dup {
					seen[key] = struct{}{}
					title := firstNonEmpty(strings.TrimSpace(o.Title), strings.TrimSpace(o.Text))
					feeds = append(feeds, OPMLFeed{
						Title:       title,
						XMLURL:      xmlURL,
						HTMLURL:     strings.TrimSpace(o.HTMLURL),
						Description: strings.TrimSpace(o.Description),
					})
				}
			}
			if len(o.Outlines) > 0 {
				walk(o.Outlines)
			}
		}
	}
	walk(doc.Body.Outlines)
	return feeds, nil
}

// ImportOPML parses an OPML stream, validates every feed URL against SSRF rules,
// skips already-subscribed channels, and subscribes new feeds using fetchFn (defaulting to Fetch).
func ImportOPML(ctx context.Context, store *db.Store, r io.Reader, fetchFn func(ctx context.Context, feedURL string) (*Feed, error)) (*OPMLImportResult, error) {
	feeds, err := ParseOPML(r)
	if err != nil {
		return nil, err
	}
	res := &OPMLImportResult{
		Imported: []OPMLFeed{},
		Skipped:  []string{},
		Rejected: []OPMLRejectedEntry{},
		Errors:   []OPMLRejectedEntry{},
	}
	if len(feeds) == 0 {
		return res, nil
	}

	existingByURL := make(map[string]struct{})
	existingByID := make(map[string]struct{})
	if store != nil && store.Extras != nil {
		existing, err := store.Extras.GetAllChannels(ctx)
		if err != nil {
			return nil, fmt.Errorf("list existing channels: %w", err)
		}
		for _, ch := range existing {
			if ch == nil {
				continue
			}
			existingByURL[strings.ToLower(strings.TrimSpace(ch.URL))] = struct{}{}
			existingByID[ch.ID] = struct{}{}
		}
	}

	if fetchFn == nil {
		fetchFn = Fetch
	}

	for _, f := range feeds {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if err := ValidateFeedURL(ctx, f.XMLURL); err != nil {
			res.Rejected = append(res.Rejected, OPMLRejectedEntry{
				XMLURL: f.XMLURL,
				Reason: err.Error(),
			})
			continue
		}

		lowerURL := strings.ToLower(f.XMLURL)
		chID := scanner.StableID("podcastchannel|" + lowerURL)
		if _, ok := existingByURL[lowerURL]; ok {
			res.Skipped = append(res.Skipped, f.XMLURL)
			continue
		}
		if _, ok := existingByID[chID]; ok {
			res.Skipped = append(res.Skipped, f.XMLURL)
			continue
		}

		parsed, ferr := fetchFn(ctx, f.XMLURL)
		if ferr != nil {
			res.Errors = append(res.Errors, OPMLRejectedEntry{
				XMLURL: f.XMLURL,
				Reason: ferr.Error(),
			})
			continue
		}

		title := firstNonEmpty(parsed.Title, f.Title)
		desc := firstNonEmpty(parsed.Description, f.Description)
		if store != nil && store.Extras != nil {
			if err := store.Extras.CreateChannel(ctx, &db.PodcastChannelModel{
				ID:               chID,
				URL:              f.XMLURL,
				Title:            title,
				Description:      desc,
				OriginalImageURL: parsed.ImageURL,
				Status:           "completed",
			}); err != nil {
				res.Errors = append(res.Errors, OPMLRejectedEntry{
					XMLURL: f.XMLURL,
					Reason: err.Error(),
				})
				continue
			}
			for _, e := range parsed.Episodes {
				ep := &db.PodcastEpisodeModel{
					ID:          scanner.StableID("podcastepisode|" + strings.ToLower(e.URL)),
					ChannelID:   chID,
					Enclosure:   e.URL,
					Title:       e.Title,
					Description: e.Description,
					Status:      "new",
					Duration:    e.Duration,
					FileSize:    e.Size,
				}
				if !e.PubDate.IsZero() {
					ep.PublishDate.Valid = true
					ep.PublishDate.Time = e.PubDate
				}
				_ = store.Extras.UpsertEpisode(ctx, ep)
			}
		}

		existingByURL[lowerURL] = struct{}{}
		existingByID[chID] = struct{}{}
		res.Imported = append(res.Imported, OPMLFeed{
			Title:       title,
			XMLURL:      f.XMLURL,
			HTMLURL:     f.HTMLURL,
			Description: desc,
		})
	}
	return res, nil
}
