package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rapidfuge/onzoku/internal/db"
	"github.com/rapidfuge/onzoku/internal/subsonic"
)

const (
	DiscordPresencePropKey   = "discord.presence.v1"
	DefaultDiscordGatewayURL = "wss://gateway.discord.gg/?v=10&encoding=json"

	defaultDiscordMinUpdateInterval = 3 * time.Second
	defaultDiscordIdleTimeout       = 3 * time.Minute
	discordDialTimeout              = 15 * time.Second
	discordWriteTimeout             = 10 * time.Second

	discordStatusDisabled   = "disabled"
	discordStatusIdle       = "idle"
	discordStatusConnecting = "connecting"
	discordStatusConnected  = "connected"
	discordStatusAuthFailed = "auth_failed"
	discordStatusError      = "error"

	discordCloseAuthFailed = 4004
	discordAuthFailedMsg   = "Discord rejected the token (close 4004)"

	discordOpDispatch       = 0
	discordOpHeartbeat      = 1
	discordOpIdentify       = 2
	discordOpPresenceUpdate = 3
	discordOpReconnect      = 7
	discordOpInvalidSession = 9
	discordOpHello          = 10
	discordOpHeartbeatACK   = 11
)

// DiscordPresenceConfig is the public, token-redacted per-user Discord presence configuration and status.
type DiscordPresenceConfig struct {
	Enabled          bool   `json:"enabled"`
	HasToken         bool   `json:"hasToken"`
	ShowSessionParty bool   `json:"showSessionParty"`
	Status           string `json:"status"`
	LastError        string `json:"lastError,omitempty"`
	ConnectedSince   int64  `json:"connectedSince,omitempty"`
}

// DiscordPresenceUpdateRequest is the payload for updating a user's Discord presence settings.
type DiscordPresenceUpdateRequest struct {
	Enabled          *bool   `json:"enabled,omitempty"`
	Token            *string `json:"token,omitempty"`
	ShowSessionParty *bool   `json:"showSessionParty,omitempty"`
}

// DiscordPlaybackState describes the current playback state reported to Discord Gateway.
type DiscordPlaybackState struct {
	TrackTitle string
	Artist     string
	Album      string
	DurationMs int64
	PositionMs int64
	Playing    bool
	PartyID    string
	PartySize  int
}

type storedDiscordPresence struct {
	Enabled          bool   `json:"enabled"`
	EncryptedToken   string `json:"encryptedToken,omitempty"`
	ShowSessionParty bool   `json:"showSessionParty"`
	UpdatedAt        int64  `json:"updatedAt"`
}

type discordGatewayPayload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

// DiscordPresenceManager manages per-user on-demand Discord Gateway WebSocket connections.
type DiscordPresenceManager struct {
	users             *db.UserRepo
	log               *slog.Logger
	gatewayURL        string
	minUpdateInterval time.Duration
	idleTimeout       time.Duration
	dialer            *websocket.Dialer

	mu       sync.Mutex
	closed   bool
	cfgCache map[string]storedDiscordPresence
	clients  map[string]*discordUserClient
	wg       sync.WaitGroup
}

// NewDiscordPresenceManager constructs a DiscordPresenceManager backed by user_props.
func NewDiscordPresenceManager(users *db.UserRepo, log *slog.Logger) *DiscordPresenceManager {
	if log == nil {
		log = slog.Default()
	}
	return &DiscordPresenceManager{
		users:             users,
		log:               log,
		gatewayURL:        DefaultDiscordGatewayURL,
		minUpdateInterval: defaultDiscordMinUpdateInterval,
		idleTimeout:       defaultDiscordIdleTimeout,
		dialer: &websocket.Dialer{
			Proxy:            http.ProxyFromEnvironment,
			HandshakeTimeout: discordDialTimeout,
		},
		cfgCache: make(map[string]storedDiscordPresence),
		clients:  make(map[string]*discordUserClient),
	}
}

// SetGatewayURL overrides the Discord Gateway WebSocket URL (primarily for tests).
func (m *DiscordPresenceManager) SetGatewayURL(u string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(u) != "" {
		m.gatewayURL = strings.TrimSpace(u)
	}
}

// SetMinUpdateInterval overrides the minimum interval between OP 3 Presence Update frames.
func (m *DiscordPresenceManager) SetMinUpdateInterval(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d >= 0 {
		m.minUpdateInterval = d
	}
}

// SetIdleTimeout overrides the idle disconnect timeout after pause/stop.
func (m *DiscordPresenceManager) SetIdleTimeout(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d > 0 {
		m.idleTimeout = d
	}
}

func (m *DiscordPresenceManager) loadStored(ctx context.Context, userID string) (storedDiscordPresence, error) {
	m.mu.Lock()
	if cached, ok := m.cfgCache[userID]; ok {
		m.mu.Unlock()
		return cached, nil
	}
	m.mu.Unlock()

	if m.users == nil {
		return storedDiscordPresence{}, nil
	}
	raw, err := m.users.GetUserProp(ctx, userID, DiscordPresencePropKey)
	if err != nil {
		return storedDiscordPresence{}, err
	}
	var stored storedDiscordPresence
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &stored); err != nil {
			stored = storedDiscordPresence{}
		}
	}

	m.mu.Lock()
	m.cfgCache[userID] = stored
	m.mu.Unlock()
	return stored, nil
}

// IsEnabled reports whether userID has Discord presence enabled with a stored token.
func (m *DiscordPresenceManager) IsEnabled(ctx context.Context, userID string) bool {
	if m == nil || userID == "" {
		return false
	}
	stored, err := m.loadStored(ctx, userID)
	if err != nil {
		return false
	}
	return stored.Enabled && stored.EncryptedToken != ""
}

// GetConfig returns the user's current Discord presence config and connection status (never exposing the token).
func (m *DiscordPresenceManager) GetConfig(ctx context.Context, userID string) (DiscordPresenceConfig, error) {
	stored, err := m.loadStored(ctx, userID)
	if err != nil {
		return DiscordPresenceConfig{}, err
	}
	return m.buildPublicConfig(userID, stored), nil
}

// SaveConfig updates the user's Discord presence settings, encrypting any provided token with Onzoku's master key.
func (m *DiscordPresenceManager) SaveConfig(ctx context.Context, userID string, req DiscordPresenceUpdateRequest) (DiscordPresenceConfig, error) {
	if m.users == nil {
		return DiscordPresenceConfig{}, errors.New("user store not initialized")
	}
	stored, err := m.loadStored(ctx, userID)
	if err != nil {
		return DiscordPresenceConfig{}, err
	}

	tokenChanged := false
	if req.Token != nil {
		tok := strings.TrimSpace(*req.Token)
		if tok == "" {
			stored.EncryptedToken = ""
			tokenChanged = true
		} else {
			enc, err := subsonic.EncryptPassword(tok)
			if err != nil {
				return DiscordPresenceConfig{}, fmt.Errorf("encrypt discord token: %w", err)
			}
			stored.EncryptedToken = enc
			tokenChanged = true
		}
	}
	if req.Enabled != nil {
		stored.Enabled = *req.Enabled
	}
	if req.ShowSessionParty != nil {
		stored.ShowSessionParty = *req.ShowSessionParty
	}
	stored.UpdatedAt = time.Now().UnixMilli()

	encoded, err := json.Marshal(stored)
	if err != nil {
		return DiscordPresenceConfig{}, err
	}
	if err := m.users.SetUserProp(ctx, userID, DiscordPresencePropKey, string(encoded)); err != nil {
		return DiscordPresenceConfig{}, err
	}

	var stopClient *discordUserClient
	m.mu.Lock()
	m.cfgCache[userID] = stored
	if client, ok := m.clients[userID]; ok {
		if !stored.Enabled || stored.EncryptedToken == "" || tokenChanged {
			delete(m.clients, userID)
			stopClient = client
		} else {
			client.setShowSessionParty(stored.ShowSessionParty)
		}
	}
	m.mu.Unlock()

	if stopClient != nil {
		stopClient.stop()
	}

	return m.buildPublicConfig(userID, stored), nil
}

// DeleteConfig removes the user's Discord presence configuration and closes any active Gateway connection.
func (m *DiscordPresenceManager) DeleteConfig(ctx context.Context, userID string) (DiscordPresenceConfig, error) {
	if m.users == nil {
		return DiscordPresenceConfig{}, errors.New("user store not initialized")
	}
	if err := m.users.DeleteUserProp(ctx, userID, DiscordPresencePropKey); err != nil {
		return DiscordPresenceConfig{}, err
	}

	var stopClient *discordUserClient
	m.mu.Lock()
	m.cfgCache[userID] = storedDiscordPresence{}
	if client, ok := m.clients[userID]; ok {
		delete(m.clients, userID)
		stopClient = client
	}
	m.mu.Unlock()

	if stopClient != nil {
		stopClient.stop()
	}

	return DiscordPresenceConfig{
		Enabled:          false,
		HasToken:         false,
		ShowSessionParty: false,
		Status:           discordStatusDisabled,
	}, nil
}

func (m *DiscordPresenceManager) buildPublicConfig(userID string, stored storedDiscordPresence) DiscordPresenceConfig {
	hasToken := stored.EncryptedToken != ""
	cfg := DiscordPresenceConfig{
		Enabled:          stored.Enabled,
		HasToken:         hasToken,
		ShowSessionParty: stored.ShowSessionParty,
		Status:           discordStatusDisabled,
	}
	if !stored.Enabled || !hasToken {
		return cfg
	}

	cfg.Status = discordStatusIdle
	m.mu.Lock()
	client := m.clients[userID]
	m.mu.Unlock()
	if client != nil {
		st, lastErr, connectedSince := client.statusSnapshot()
		if st != "" {
			cfg.Status = st
		}
		cfg.LastError = lastErr
		cfg.ConnectedSince = connectedSince
	}
	return cfg
}

// RemoveUser stops any active Discord Gateway client for userID and evicts their cached config.
func (m *DiscordPresenceManager) RemoveUser(userID string) {
	if m == nil || userID == "" {
		return
	}
	var stopClient *discordUserClient
	m.mu.Lock()
	delete(m.cfgCache, userID)
	if client, ok := m.clients[userID]; ok {
		delete(m.clients, userID)
		stopClient = client
	}
	m.mu.Unlock()

	if stopClient != nil {
		stopClient.stop()
	}
}

// UpdatePlayback pushes a playback state update for userID.
// Returns immediately with zero network activity if the user has not enabled Discord presence.
func (m *DiscordPresenceManager) UpdatePlayback(userID string, state DiscordPlaybackState) {
	if m == nil || userID == "" {
		return
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	stored, err := m.loadStored(context.Background(), userID)
	if err != nil || !stored.Enabled || stored.EncryptedToken == "" {
		return
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	cached, ok := m.cfgCache[userID]
	if !ok || !cached.Enabled || cached.EncryptedToken == "" {
		m.mu.Unlock()
		return
	}
	stored = cached
	client, ok := m.clients[userID]
	if !ok {
		if !state.Playing {
			// Not playing and no active connection: nothing to connect or clear.
			m.mu.Unlock()
			return
		}
		token, derr := subsonic.DecryptPassword(stored.EncryptedToken)
		if derr != nil || strings.TrimSpace(token) == "" {
			m.mu.Unlock()
			m.log.Warn("discord presence: decrypt token failed", "userId", userID, "err", derr)
			return
		}
		client = newDiscordUserClient(m, userID, token, stored.ShowSessionParty)
		m.clients[userID] = client
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			client.run()
		}()
	}
	m.mu.Unlock()

	client.enqueue(state)
}

// Close cleanly disconnects all active user Discord Gateway WebSockets.
func (m *DiscordPresenceManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	clients := make([]*discordUserClient, 0, len(m.clients))
	for id, c := range m.clients {
		clients = append(clients, c)
		delete(m.clients, id)
	}
	m.mu.Unlock()

	for _, c := range clients {
		c.stop()
	}
	m.wg.Wait()
}

type discordUserClient struct {
	mgr      *DiscordPresenceManager
	userID   string
	stopCh   chan struct{}
	stopOnce sync.Once
	notifyCh chan struct{}

	mu               sync.Mutex
	token            string
	showSessionParty bool
	status           string
	lastError        string
	connectedSince   int64
	authFailed       bool
	hasPending       bool
	pendingState     DiscordPlaybackState
}

func newDiscordUserClient(mgr *DiscordPresenceManager, userID, token string, showSessionParty bool) *discordUserClient {
	return &discordUserClient{
		mgr:              mgr,
		userID:           userID,
		stopCh:           make(chan struct{}),
		notifyCh:         make(chan struct{}, 1),
		token:            token,
		showSessionParty: showSessionParty,
		status:           discordStatusIdle,
	}
}

func (c *discordUserClient) stop() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
	})
}

func (c *discordUserClient) setShowSessionParty(v bool) {
	c.mu.Lock()
	c.showSessionParty = v
	c.mu.Unlock()
}

func (c *discordUserClient) setStatus(status, lastErr string) {
	c.mu.Lock()
	c.status = status
	c.lastError = lastErr
	if status == discordStatusConnected {
		if c.connectedSince == 0 {
			c.connectedSince = time.Now().UnixMilli()
		}
	} else {
		c.connectedSince = 0
	}
	c.mu.Unlock()
}

func (c *discordUserClient) markAuthFailed() {
	c.mu.Lock()
	c.authFailed = true
	c.hasPending = false
	c.status = discordStatusAuthFailed
	c.lastError = discordAuthFailedMsg
	c.connectedSince = 0
	c.mu.Unlock()
}

func (c *discordUserClient) isAuthFailed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.authFailed
}

func (c *discordUserClient) statusSnapshot() (string, string, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status, c.lastError, c.connectedSince
}

func isDiscordAuthFailedErr(err error) bool {
	if err == nil {
		return false
	}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) && closeErr.Code == discordCloseAuthFailed {
		return true
	}
	return websocket.IsCloseError(err, discordCloseAuthFailed)
}

func (c *discordUserClient) enqueue(state DiscordPlaybackState) {
	c.mu.Lock()
	c.pendingState = state
	c.hasPending = true
	c.mu.Unlock()

	select {
	case c.notifyCh <- struct{}{}:
	default:
	}
}

func (c *discordUserClient) popPending() (DiscordPlaybackState, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasPending {
		return DiscordPlaybackState{}, false, false
	}
	st := c.pendingState
	showParty := c.showSessionParty
	c.hasPending = false
	return st, showParty, true
}

func (c *discordUserClient) peekPending() (DiscordPlaybackState, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasPending {
		return DiscordPlaybackState{}, false, false
	}
	return c.pendingState, c.showSessionParty, true
}

func (c *discordUserClient) run() {
	var (
		conn       *websocket.Conn
		readDone   chan error
		hbReqCh    chan struct{}
		hbTicker   *time.Ticker
		hbCh       <-chan time.Time
		seq        atomic.Int64
		hasSeq     atomic.Bool
		rateTimer  *time.Timer
		rateCh     <-chan time.Time
		idleTimer  *time.Timer
		idleCh     <-chan time.Time
		lastSentAt time.Time
	)

	stopTimer := func(t **time.Timer, ch *<-chan time.Time) {
		if *t != nil {
			if !(*t).Stop() {
				select {
				case <-(*t).C:
				default:
				}
			}
			*t = nil
			*ch = nil
		}
	}

	disconnect := func(sendClear bool) {
		stopTimer(&idleTimer, &idleCh)
		if hbTicker != nil {
			hbTicker.Stop()
			hbTicker = nil
			hbCh = nil
		}
		if conn != nil {
			if sendClear {
				_ = c.writePresence(conn, DiscordPlaybackState{Playing: false}, false)
			}
			_ = conn.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
				time.Now().Add(2*time.Second),
			)
			_ = conn.Close()
			if readDone != nil {
				if err := <-readDone; err != nil && c.mgr.log != nil {
					c.mgr.log.Debug("discord gateway reader closed on disconnect", "err", err)
				}
				readDone = nil
			}
			conn = nil
			hbReqCh = nil
		}
	}

	defer func() {
		stopTimer(&rateTimer, &rateCh)
		disconnect(true)
	}()

	connect := func() error {
		c.setStatus(discordStatusConnecting, "")

		c.mgr.mu.Lock()
		gwURL := c.mgr.gatewayURL
		dialer := c.mgr.dialer
		c.mgr.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), discordDialTimeout)
		defer cancel()
		go func() {
			select {
			case <-c.stopCh:
				cancel()
			case <-ctx.Done():
			}
		}()

		ws, _, err := dialer.DialContext(ctx, gwURL, nil)
		if err != nil {
			return fmt.Errorf("dial discord gateway: %w", err)
		}

		// Expect OP 10 Hello.
		_ = ws.SetReadDeadline(time.Now().Add(discordDialTimeout))
		_, msg, err := ws.ReadMessage()
		if err != nil {
			_ = ws.Close()
			return fmt.Errorf("read gateway hello: %w", err)
		}
		_ = ws.SetReadDeadline(time.Time{})

		var hello discordGatewayPayload
		if err := json.Unmarshal(msg, &hello); err != nil || hello.Op != discordOpHello {
			_ = ws.Close()
			return fmt.Errorf("unexpected gateway greeting (op=%d)", hello.Op)
		}
		var helloData struct {
			HeartbeatInterval int64 `json:"heartbeat_interval"`
		}
		if err := json.Unmarshal(hello.D, &helloData); err != nil || helloData.HeartbeatInterval <= 0 {
			helloData.HeartbeatInterval = 41250
		}

		c.mu.Lock()
		tok := c.token
		c.mu.Unlock()

		identify := map[string]any{
			"op": discordOpIdentify,
			"d": map[string]any{
				"token": tok,
				"properties": map[string]string{
					"os":      "linux",
					"browser": "Kikite",
					"device":  "Onzoku",
				},
				"presence": map[string]any{
					"status":     "online",
					"since":      0,
					"activities": []any{},
					"afk":        false,
				},
			},
		}
		_ = ws.SetWriteDeadline(time.Now().Add(discordWriteTimeout))
		if err := ws.WriteJSON(identify); err != nil {
			_ = ws.Close()
			return fmt.Errorf("send identify: %w", err)
		}
		_ = ws.SetWriteDeadline(time.Time{})

		conn = ws
		seq.Store(0)
		hasSeq.Store(false)
		hbTicker = time.NewTicker(time.Duration(helloData.HeartbeatInterval) * time.Millisecond)
		hbCh = hbTicker.C
		readDone = make(chan error, 1)
		hbReqCh = make(chan struct{}, 1)
		c.setStatus(discordStatusConnected, "")

		go func(w *websocket.Conn, done chan error, reqCh chan struct{}) {
			for {
				_, raw, rerr := w.ReadMessage()
				if rerr != nil {
					done <- rerr
					return
				}
				var p discordGatewayPayload
				if json.Unmarshal(raw, &p) != nil {
					continue
				}
				if p.S != nil {
					seq.Store(*p.S)
					hasSeq.Store(true)
				}
				switch p.Op {
				case discordOpHeartbeat:
					select {
					case reqCh <- struct{}{}:
					default:
					}
				case discordOpReconnect, discordOpInvalidSession:
					done <- fmt.Errorf("gateway requested disconnect (op=%d)", p.Op)
					return
				}
			}
		}(ws, readDone, hbReqCh)

		return nil
	}

	sendHeartbeat := func() {
		if conn == nil {
			return
		}
		var d any
		if hasSeq.Load() {
			d = seq.Load()
		}
		_ = conn.SetWriteDeadline(time.Now().Add(discordWriteTimeout))
		err := conn.WriteJSON(map[string]any{
			"op": discordOpHeartbeat,
			"d":  d,
		})
		_ = conn.SetWriteDeadline(time.Time{})
		if err != nil {
			c.mgr.log.Debug("discord presence: heartbeat write failed", "userId", c.userID, "err", err)
			disconnect(false)
			c.setStatus(discordStatusError, err.Error())
		}
	}

	flushPending := func() {
		if c.isAuthFailed() {
			_, _, _ = c.popPending()
			return
		}
		st, _, ok := c.peekPending()
		if !ok {
			return
		}

		c.mgr.mu.Lock()
		minInterval := c.mgr.minUpdateInterval
		idleDur := c.mgr.idleTimeout
		c.mgr.mu.Unlock()

		if !st.Playing && conn == nil {
			// Nothing connected; discard pause/stop.
			_, _, _ = c.popPending()
			c.setStatus(discordStatusIdle, "")
			return
		}

		if minInterval > 0 && !lastSentAt.IsZero() {
			if rem := minInterval - time.Since(lastSentAt); rem > 0 {
				if rateTimer == nil {
					rateTimer = time.NewTimer(rem)
					rateCh = rateTimer.C
				}
				return
			}
		}

		st, showParty, ok := c.popPending()
		if !ok {
			return
		}

		if st.Playing {
			stopTimer(&idleTimer, &idleCh)
			if conn == nil {
				if err := connect(); err != nil {
					if isDiscordAuthFailedErr(err) {
						c.markAuthFailed()
						c.mgr.log.Warn("discord presence: authentication failed (close 4004), stopping retries until config is updated", "userId", c.userID)
					} else {
						c.mgr.log.Warn("discord presence: connect failed", "userId", c.userID, "err", err)
						c.setStatus(discordStatusError, err.Error())
					}
					return
				}
			}
		}

		if conn == nil {
			return
		}
		if err := c.writePresence(conn, st, showParty); err != nil {
			c.mgr.log.Warn("discord presence: presence update failed", "userId", c.userID, "err", err)
			disconnect(false)
			c.setStatus(discordStatusError, err.Error())
			return
		}
		lastSentAt = time.Now()

		if !st.Playing {
			stopTimer(&idleTimer, &idleCh)
			idleTimer = time.NewTimer(idleDur)
			idleCh = idleTimer.C
		}
	}

	for {
		select {
		case <-c.stopCh:
			return
		case <-c.notifyCh:
			flushPending()
		case <-rateCh:
			rateTimer = nil
			rateCh = nil
			flushPending()
		case <-idleCh:
			idleTimer = nil
			idleCh = nil
			disconnect(false)
			c.setStatus(discordStatusIdle, "")
		case <-hbCh:
			sendHeartbeat()
		case <-hbReqCh:
			sendHeartbeat()
		case rerr := <-readDone:
			readDone = nil
			if hbTicker != nil {
				hbTicker.Stop()
				hbTicker = nil
				hbCh = nil
			}
			if conn != nil {
				_ = conn.Close()
				conn = nil
			}
			hbReqCh = nil
			stopTimer(&idleTimer, &idleCh)
			if isDiscordAuthFailedErr(rerr) {
				stopTimer(&rateTimer, &rateCh)
				c.markAuthFailed()
				c.mgr.log.Warn("discord presence: authentication failed (close 4004), stopping retries until config is updated", "userId", c.userID)
			} else if rerr != nil {
				c.setStatus(discordStatusError, rerr.Error())
			} else {
				c.setStatus(discordStatusIdle, "")
			}
		}
	}
}

func (c *discordUserClient) writePresence(conn *websocket.Conn, st DiscordPlaybackState, showSessionParty bool) error {
	activities := make([]map[string]any, 0, 1)
	if st.Playing && (st.TrackTitle != "" || st.Artist != "") {
		act := map[string]any{
			"name": "Kikite",
			"type": 2, // Listening
		}
		if st.TrackTitle != "" {
			act["details"] = st.TrackTitle
		}
		if st.Artist != "" {
			act["state"] = st.Artist
		}

		nowMs := time.Now().UnixMilli()
		startMs := nowMs - st.PositionMs
		if startMs < 0 {
			startMs = nowMs
		}
		timestamps := map[string]int64{
			"start": startMs,
		}
		if st.DurationMs > 0 {
			timestamps["end"] = startMs + st.DurationMs
		}
		act["timestamps"] = timestamps

		if st.Album != "" {
			act["assets"] = map[string]string{
				"large_text": st.Album,
			}
		}
		if showSessionParty && st.PartySize > 1 && st.PartyID != "" {
			act["party"] = map[string]any{
				"id":   st.PartyID,
				"size": []int{st.PartySize, st.PartySize},
			}
		}
		activities = append(activities, act)
	}

	payload := map[string]any{
		"op": discordOpPresenceUpdate,
		"d": map[string]any{
			"since":      nil,
			"activities": activities,
			"status":     "online",
			"afk":        false,
		},
	}

	_ = conn.SetWriteDeadline(time.Now().Add(discordWriteTimeout))
	err := conn.WriteJSON(payload)
	_ = conn.SetWriteDeadline(time.Time{})
	return err
}
