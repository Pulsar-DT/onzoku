// Package podcast implements the podcast RSS stack: feed fetching/parsing and the sequential download worker.
package podcast

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	fetchTimeout = 15 * time.Second
	maxFeedSize  = 5 << 20
	maxEpisodes  = 100
)

// Feed is the parsed channel-level feed data.
type Feed struct {
	Title       string
	Description string
	Author      string
	ImageURL    string
	Episodes    []Episode
}

// Episode is one feed item with a downloadable enclosure.
type Episode struct {
	URL         string
	Title       string
	Description string
	PubDate     time.Time
	Duration    int
	Size        int64
	Type        string
}

type xmlFeed struct {
	XMLName xml.Name   `xml:"rss"`
	Channel xmlChannel `xml:"channel"`
}

type xmlChannel struct {
	Title        string      `xml:"title"`
	Description  string      `xml:"description"`
	ItunesTitle  string      `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd title"`
	ItunesAuthor string      `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd author"`
	ItunesImage  itunesImage `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd image"`
	Items        []xmlItem   `xml:"item"`
}

type itunesImage struct {
	Href string `xml:"href,attr"`
}

type xmlItem struct {
	GUID           string         `xml:"guid"`
	Title          string         `xml:"title"`
	PubDate        string         `xml:"pubDate"`
	Description    string         `xml:"description"`
	ItunesDuration string         `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd duration"`
	Enclosures     []xmlEnclosure `xml:"enclosure"`
}

type xmlEnclosure struct {
	URL    string `xml:"url,attr"`
	Length string `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

// Fetch downloads and parses the feed at feedURL.
func Fetch(ctx context.Context, feedURL string) (*Feed, error) {
	u, err := url.Parse(feedURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("feed url must be http(s): %q", feedURL)
	}
	client := &http.Client{Timeout: fetchTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch feed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch feed: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedSize+1))
	if err != nil {
		return nil, fmt.Errorf("read feed: %w", err)
	}
	if len(body) > maxFeedSize {
		return nil, fmt.Errorf("feed exceeds %d bytes", maxFeedSize)
	}

	var f xmlFeed
	if err := xml.Unmarshal(body, &f); err != nil {
		return nil, fmt.Errorf("parse feed: %w", err)
	}
	c := f.Channel

	feed := &Feed{
		Title:       firstNonEmpty(c.ItunesTitle, c.Title),
		Description: c.Description,
		Author:      c.ItunesAuthor,
		ImageURL:    c.ItunesImage.Href,
	}

	eps := make([]Episode, 0, len(c.Items))
	for _, it := range c.Items {
		var enc xmlEnclosure
		found := false
		for _, e := range it.Enclosures {
			if e.URL != "" {
				enc, found = e, true
				break
			}
		}
		if !found {
			continue
		}
		eps = append(eps, Episode{
			URL:         enc.URL,
			Title:       it.Title,
			Description: it.Description,
			PubDate:     parsePubDate(it.PubDate),
			Duration:    parseITunesDuration(it.ItunesDuration),
			Size:        parseSize(enc.Length),
			Type:        enc.Type,
		})
	}
	sort.SliceStable(eps, func(i, j int) bool {
		if !eps[i].PubDate.Equal(eps[j].PubDate) {
			return eps[i].PubDate.After(eps[j].PubDate)
		}
		return eps[i].URL < eps[j].URL
	})
	if len(eps) > maxEpisodes {
		eps = eps[:maxEpisodes]
	}
	feed.Episodes = eps
	return feed, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func parsePubDate(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func parseITunesDuration(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	var total int
	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return 0
	}
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return 0
		}
		total = total*60 + n
	}
	return total
}

func parseSize(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}
