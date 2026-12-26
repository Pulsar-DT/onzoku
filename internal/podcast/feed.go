// Package podcast implements the podcast RSS stack: feed fetching/parsing and the sequential download worker.
package podcast

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	fetchTimeout = 15 * time.Second
	maxFeedSize  = 5 << 20
	maxEpisodes  = 100
)

// allowPrivateURLs is an internal test hook allowing loopback/private IPs in unit tests.
var allowPrivateURLs = false

var (
	blockedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("::ffff:0:0:0/96"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("fec0::/10"),
		netip.MustParsePrefix("ff00::/8"),
	}

	feedHTTPClientOnce sync.Once
	feedHTTPClient     *http.Client
)

func isPrivateOrBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.WithZone("").Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsUnspecified() || addr.IsMulticast() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func isPrivateOrBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isPrivateOrBlockedAddr(addr)
}

func safeDialContext(dialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if allowPrivateURLs {
			return dialer.DialContext(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("ssrf: invalid address %q: %w", addr, err)
		}
		if ipAddr, err := netip.ParseAddr(host); err == nil {
			if isPrivateOrBlockedAddr(ipAddr) {
				return nil, fmt.Errorf("ssrf: blocked private/local IP %s", ipAddr)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("ssrf: host %q resolved to no addresses", host)
		}
		for _, ipAddr := range ips {
			if isPrivateOrBlockedIP(ipAddr.IP) {
				return nil, fmt.Errorf("ssrf: host %q resolved to blocked IP %s", host, ipAddr.IP)
			}
		}
		var lastErr error
		for _, ipAddr := range ips {
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
}

func safeCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return fmt.Errorf("ssrf: disallowed redirect scheme %q", req.URL.Scheme)
	}
	if !allowPrivateURLs {
		host := req.URL.Hostname()
		if ipAddr, err := netip.ParseAddr(host); err == nil && isPrivateOrBlockedAddr(ipAddr) {
			return fmt.Errorf("ssrf: blocked redirect to private IP %s", ipAddr)
		}
	}
	return nil
}

func newSafeHTTPClient(timeout, responseHeaderTimeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: safeCheckRedirect,
		Transport: &http.Transport{
			// Proxy disabled so HTTP_PROXY/HTTPS_PROXY cannot bypass safeDialContext SSRF checks.
			Proxy:                 nil,
			DialContext:           safeDialContext(&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}),
			ResponseHeaderTimeout: responseHeaderTimeout,
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

func getFeedHTTPClient() *http.Client {
	feedHTTPClientOnce.Do(func() {
		feedHTTPClient = newSafeHTTPClient(fetchTimeout, fetchTimeout)
	})
	return feedHTTPClient
}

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

// ValidateFeedURL validates that rawURL is a well-formed http(s) URL whose host
// does not resolve to a private, loopback, link-local, or otherwise SSRF-blocked IP.
func ValidateFeedURL(ctx context.Context, rawURL string) error {
	rawURL = strings.TrimSpace(rawURL)
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("feed url must be http(s): %q", rawURL)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("feed url missing host: %q", rawURL)
	}
	if allowPrivateURLs {
		return nil
	}
	lowerHost := strings.ToLower(host)
	if lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") {
		return fmt.Errorf("ssrf: blocked localhost %q", host)
	}
	if ipAddr, err := netip.ParseAddr(host); err == nil {
		if isPrivateOrBlockedAddr(ipAddr) {
			return fmt.Errorf("ssrf: blocked private/local IP %s", ipAddr)
		}
		return nil
	}
	lookupCtx := ctx
	if lookupCtx == nil {
		lookupCtx = context.Background()
	}
	ips, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err != nil {
		return fmt.Errorf("ssrf: resolve host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("ssrf: host %q resolved to no addresses", host)
	}
	for _, ipAddr := range ips {
		if isPrivateOrBlockedIP(ipAddr.IP) {
			return fmt.Errorf("ssrf: host %q resolved to blocked IP %s", host, ipAddr.IP)
		}
	}
	return nil
}

// Fetch downloads and parses the feed at feedURL.
func Fetch(ctx context.Context, feedURL string) (*Feed, error) {
	u, err := url.Parse(feedURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("feed url must be http(s): %q", feedURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := getFeedHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch feed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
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
