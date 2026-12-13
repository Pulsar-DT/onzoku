package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const audioMuseHTTPTimeout = 20 * time.Second

// AudioMuseTrack is one /api/search_tracks hit.
type AudioMuseTrack struct {
	ItemID string `json:"item_id"`
	Title  string `json:"title"`
	Author string `json:"author"`
}

// AudioMuseSimilar is one /api/similar_tracks hit (ascending by distance, anchor excluded).
type AudioMuseSimilar struct {
	ItemID   string  `json:"item_id"`
	Title    string  `json:"title"`
	Author   string  `json:"author"`
	Distance float64 `json:"distance"`
}

// AudioMuseMapItem is one /api/map entry (full-library embedding index; mood_vector is a single top label, not a vector).
type AudioMuseMapItem struct {
	ItemID     string `json:"item_id"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	MoodVector string `json:"mood_vector"`
}

// AudioMusePathNode is one /api/find_path hop.
type AudioMusePathNode struct {
	ItemID    string    `json:"item_id"`
	Title     string    `json:"title"`
	Author    string    `json:"author"`
	Embedding []float64 `json:"embedding_vector"`
}

// AudioMusePath is the /api/find_path payload.
type AudioMusePath struct {
	Path          []AudioMusePathNode `json:"path"`
	TotalDistance float64             `json:"total_distance"`
}

// AudioMuseClient is one configured AudioMuse endpoint.
type AudioMuseClient struct {
	BaseURL  string
	APIToken string
	HTTP     *http.Client
}

// NewAudioMuseClient builds a client for baseURL (+ optional Bearer token).
func NewAudioMuseClient(baseURL, apiToken string) *AudioMuseClient {
	return &AudioMuseClient{
		BaseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIToken: apiToken,
		HTTP:     &http.Client{Timeout: audioMuseHTTPTimeout},
	}
}

// Enabled reports whether a link is configured.
func (c *AudioMuseClient) Enabled() bool {
	return c != nil && c.BaseURL != ""
}

func (c *AudioMuseClient) do(ctx context.Context, path string, query url.Values, out any) error {
	u := c.BaseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if c.APIToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIToken)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("audiomuse %s: %s: %s", path, resp.Status, strings.TrimSpace(string(body)))
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("audiomuse %s: decode: %w", path, err)
		}
	}
	return nil
}

// Health checks /api/health (link verification, admin link flow).
func (c *AudioMuseClient) Health(ctx context.Context) error {
	return c.do(ctx, "/api/health", nil, nil)
}

// SearchTracks resolves a (title, artist) to AudioMuse item_ids via /api/search_tracks (ILIKE).
func (c *AudioMuseClient) SearchTracks(ctx context.Context, title, artist string) ([]AudioMuseTrack, error) {
	q := url.Values{}
	if title != "" {
		q.Set("title", title)
	}
	if artist != "" {
		q.Set("artist", artist)
	}
	var out []AudioMuseTrack
	if err := c.do(ctx, "/api/search_tracks", q, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *AudioMuseClient) SimilarTracks(ctx context.Context, itemID string, n int) ([]AudioMuseSimilar, error) {
	q := url.Values{}
	q.Set("item_id", itemID)
	if n > 0 {
		q.Set("n", fmt.Sprintf("%d", n))
	}
	var out []AudioMuseSimilar
	if err := c.do(ctx, "/api/similar_tracks", q, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Map fetches the full-library index (/api/map).
func (c *AudioMuseClient) Map(ctx context.Context) ([]AudioMuseMapItem, error) {
	var out struct {
		Items []AudioMuseMapItem `json:"items"`
		Count int                `json:"count"`
	}
	if err := c.do(ctx, "/api/map", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// FindPath fetches the hop path between two AudioMuse tracks (/api/find_path, max_steps = count).
func (c *AudioMuseClient) FindPath(ctx context.Context, startID, endID string, maxSteps int) (*AudioMusePath, error) {
	q := url.Values{}
	q.Set("start_song_id", startID)
	q.Set("end_song_id", endID)
	if maxSteps > 0 {
		q.Set("max_steps", fmt.Sprintf("%d", maxSteps))
	}
	var out AudioMusePath
	if err := c.do(ctx, "/api/find_path", q, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CosineSimilarity returns the cosine similarity of two vectors (1 = identical direction, 0 = orthogonal).
func CosineSimilarity(a, b []float64) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
