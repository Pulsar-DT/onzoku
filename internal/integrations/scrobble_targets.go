package integrations

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const scrobbleTokenEncPrefix = "enc:v1:"

// ErrScrobbleTargetSSRFBlocked is returned when a scrobble target URL points to a
// disallowed private, loopback, or link-local address.
var ErrScrobbleTargetSSRFBlocked = errors.New("scrobble target address is blocked (private/loopback/link-local)")

// ErrLBFeedbackUnsupported is returned when a ListenBrainz-compatible endpoint
// does not implement /1/feedback/recording-feedback (HTTP 404/405/501).
var ErrLBFeedbackUnsupported = errors.New("listenbrainz: recording feedback endpoint not supported")

var scrobbleSSRFBlockedPrefixes = func() []netip.Prefix {
	cidrs := []string{
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"172.16.0.0/12",
		"192.0.0.0/24",
		"192.0.2.0/24",
		"192.168.0.0/16",
		"198.18.0.0/15",
		"198.51.100.0/24",
		"203.0.113.0/24",
		"224.0.0.0/4",
		"240.0.0.0/4",
		"::/128",
		"::1/128",
		"::/96",
		"::ffff:0:0:0/96",
		"64:ff9b::/96",
		"64:ff9b:1::/48",
		"100::/64",
		"2001::/32",
		"2001:db8::/32",
		"2002::/16",
		"fc00::/7",
		"fe80::/10",
		"fec0::/10",
		"ff00::/8",
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}()

func isBlockedScrobbleAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.WithZone("").Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range scrobbleSSRFBlockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func isBlockedScrobbleIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedScrobbleAddr(addr)
}

func isBlockedScrobbleHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "" ||
		h == "localhost" ||
		strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".internal")
}

// ValidateScrobbleTargetURL validates and normalizes a ListenBrainz-compatible base URL
// (e.g. "https://api.listenbrainz.org", "https://maloja.example.com/apis/listenbrainz",
// "https://koito.example.com/apis/listenbrainz"). When allowPrivate is false, loopback,
// private, link-local, and internal hostnames/IPs are rejected.
func ValidateScrobbleTargetURL(rawURL string, allowPrivate bool) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", errors.New("scrobble target baseUrl is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid scrobble target baseUrl: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("scrobble target baseUrl scheme must be http or https, got %q", u.Scheme)
	}
	if u.User != nil {
		return "", errors.New("scrobble target baseUrl must not contain userinfo")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("scrobble target baseUrl must not contain query parameters or fragments")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return "", errors.New("scrobble target baseUrl must include a host")
	}
	if !allowPrivate {
		if isBlockedScrobbleHost(host) {
			return "", fmt.Errorf("%w: host %q", ErrScrobbleTargetSSRFBlocked, host)
		}
		if addr, err := netip.ParseAddr(host); err == nil {
			if isBlockedScrobbleAddr(addr) {
				return "", fmt.Errorf("%w: ip %s", ErrScrobbleTargetSSRFBlocked, addr.String())
			}
		}
	}
	u.Scheme = scheme
	u.Path = strings.TrimRight(u.Path, "/")
	return strings.TrimRight(u.String(), "/"), nil
}

// NewScrobbleTargetHTTPClient returns an HTTP client for custom ListenBrainz-compatible
// scrobble targets with DNS-rebinding-safe SSRF enforcement when allowPrivate is false.
func NewScrobbleTargetHTTPClient(timeout time.Duration, allowPrivate bool) *http.Client {
	if timeout <= 0 {
		timeout = lbHTTPTimeout
	}
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 nil, // Never allow HTTP_PROXY/HTTPS_PROXY to bypass SSRF checks.
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: timeout,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if allowPrivate {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("ssrf: invalid address %q: %w", addr, err)
			}
			if isBlockedScrobbleHost(host) {
				return nil, fmt.Errorf("%w: host %q", ErrScrobbleTargetSSRFBlocked, host)
			}
			if ipAddr, err := netip.ParseAddr(host); err == nil {
				if isBlockedScrobbleAddr(ipAddr) {
					return nil, fmt.Errorf("%w: ip %s", ErrScrobbleTargetSSRFBlocked, ipAddr.String())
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
				if isBlockedScrobbleIP(ipAddr.IP) {
					return nil, fmt.Errorf("%w: %s resolved to %s", ErrScrobbleTargetSSRFBlocked, host, ipAddr.IP.String())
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
		},
	}

	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("stopped after 3 redirects")
			}
			// Strip query/fragment only for validation; allow redirect target path checks.
			u := *req.URL
			u.RawQuery = ""
			u.Fragment = ""
			_, err := ValidateScrobbleTargetURL(u.String(), allowPrivate)
			return err
		},
	}
}

// EncryptScrobbleToken encrypts a user's ListenBrainz-compatible API token using Onzoku's master key.
func EncryptScrobbleToken(plaintext string) (string, error) {
	tok := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(plaintext), "Token "))
	if tok == "" {
		return "", errors.New("scrobble target token is required")
	}
	enc, err := subsonic.EncryptPassword(tok)
	if err != nil {
		return "", fmt.Errorf("encrypt scrobble target token: %w", err)
	}
	return scrobbleTokenEncPrefix + enc, nil
}

// DecryptScrobbleToken decrypts an encrypted scrobble target token from storage.
func DecryptScrobbleToken(stored string) (string, error) {
	stored = strings.TrimSpace(stored)
	if stored == "" {
		return "", errors.New("empty stored scrobble target token")
	}
	raw := strings.TrimPrefix(stored, scrobbleTokenEncPrefix)
	dec, err := subsonic.DecryptPassword(raw)
	if err != nil {
		return "", fmt.Errorf("decrypt scrobble target token: %w", err)
	}
	dec = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(dec), "Token "))
	if dec == "" {
		return "", errors.New("decrypted scrobble target token is empty")
	}
	return dec, nil
}

// ScrobbleTargetTestResult is returned by TestScrobbleTarget.
type ScrobbleTargetTestResult struct {
	Username  string
	LatencyMS int64
}

// TestScrobbleTarget validates baseURL (including SSRF checks) and verifies token against
// the target's ListenBrainz-compatible /1/validate-token endpoint.
func TestScrobbleTarget(ctx context.Context, baseURL, token string, allowPrivate bool) (ScrobbleTargetTestResult, error) {
	normalized, err := ValidateScrobbleTargetURL(baseURL, allowPrivate)
	if err != nil {
		return ScrobbleTargetTestResult{}, err
	}
	tok := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Token "))
	if tok == "" {
		return ScrobbleTargetTestResult{}, errors.New("scrobble target token is required")
	}
	client := NewListenBrainzClientWithHTTP(normalized, NewScrobbleTargetHTTPClient(lbHTTPTimeout, allowPrivate))
	start := time.Now()
	username, err := client.VerifyTargetToken(ctx, tok)
	if err != nil {
		return ScrobbleTargetTestResult{}, err
	}
	return ScrobbleTargetTestResult{
		Username:  username,
		LatencyMS: time.Since(start).Milliseconds(),
	}, nil
}
