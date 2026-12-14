package integrations

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pulsar-dt/onzoku/internal/subsonic"
)

const (
	DefaultDiscordRemoteAuthGatewayURL = "wss://remote-auth-gateway.discord.gg/?v=2"
	DefaultDiscordRemoteAuthLoginURL   = "https://discord.com/api/v9/users/@me/remote-auth/login"

	discordRemoteAuthTTL          = 2 * time.Minute
	discordRemoteAuthRetainAfter  = 1 * time.Minute
	discordRemoteAuthReadyTimeout = 15 * time.Second
	discordRemoteAuthLoginTimeout = 10 * time.Second

	DiscordQRStatusPending   = "pending"
	DiscordQRStatusScanned   = "scanned"
	DiscordQRStatusCompleted = "completed"
	DiscordQRStatusExpired   = "expired"
	DiscordQRStatusCancelled = "cancelled"
	DiscordQRStatusError     = "error"
)

// DiscordQRSessionSnapshot is the public status of a Discord Remote Auth v2 QR login session.
type DiscordQRSessionSnapshot struct {
	SessionID string `json:"sessionId"`
	QRURL     string `json:"qrUrl,omitempty"`
	Status    string `json:"status"`
	Username  string `json:"username,omitempty"`
	Error     string `json:"error,omitempty"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
}

type discordQRSession struct {
	id         string
	userID     string
	privKey    *rsa.PrivateKey
	pubKeyB64  string
	expiresAt  time.Time
	cancelCh   chan struct{}
	cancelOnce sync.Once
	readyCh    chan error
	readyOnce  sync.Once

	writeMu sync.Mutex

	mu       sync.Mutex
	qrURL    string
	status   string
	username string
	lastErr  string
	done     bool
}

func (s *discordQRSession) cancel() {
	s.cancelOnce.Do(func() {
		close(s.cancelCh)
	})
}

func (s *discordQRSession) signalReady(err error) {
	s.readyOnce.Do(func() {
		s.readyCh <- err
	})
}

func (s *discordQRSession) snapshot() DiscordQRSessionSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.status
	if !s.done && (status == DiscordQRStatusPending || status == DiscordQRStatusScanned) && time.Now().After(s.expiresAt) {
		status = DiscordQRStatusExpired
	}
	return DiscordQRSessionSnapshot{
		SessionID: s.id,
		QRURL:     s.qrURL,
		Status:    status,
		Username:  s.username,
		Error:     s.lastErr,
		ExpiresAt: s.expiresAt.UnixMilli(),
	}
}

// SetRemoteAuthGatewayURL overrides the Discord Remote Auth v2 WebSocket URL (primarily for tests).
func (m *DiscordPresenceManager) SetRemoteAuthGatewayURL(u string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if trimmed := strings.TrimSpace(u); trimmed != "" {
		m.remoteAuthGatewayURL = trimmed
	}
}

// SetRemoteAuthLoginURL overrides the Discord Remote Auth v2 ticket login URL (primarily for tests).
func (m *DiscordPresenceManager) SetRemoteAuthLoginURL(u string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if trimmed := strings.TrimSpace(u); trimmed != "" {
		m.remoteAuthLoginURL = trimmed
	}
}

// StartQRSession initiates a Discord Remote Auth v2 QR login session for userID.
// At most one active QR session is allowed per user; starting a new one cancels any previous session.
func (m *DiscordPresenceManager) StartQRSession(ctx context.Context, userID string) (DiscordQRSessionSnapshot, error) {
	if m == nil || userID == "" {
		return DiscordQRSessionSnapshot{}, errors.New("invalid user")
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return DiscordQRSessionSnapshot{}, errors.New("discord presence manager closed")
	}
	gwURL := m.remoteAuthGatewayURL
	dialer := m.dialer
	m.mu.Unlock()

	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return DiscordQRSessionSnapshot{}, fmt.Errorf("generate rsa keypair: %w", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&privKey.PublicKey)
	if err != nil {
		return DiscordQRSessionSnapshot{}, fmt.Errorf("marshal public key: %w", err)
	}
	pubKeyB64 := base64.StdEncoding.EncodeToString(pubDER)

	dialCtx, dialCancel := context.WithTimeout(ctx, discordDialTimeout)
	defer dialCancel()
	headers := http.Header{
		"Origin": []string{"https://discord.com"},
	}
	conn, _, err := dialer.DialContext(dialCtx, gwURL, headers)
	if err != nil {
		return DiscordQRSessionSnapshot{}, fmt.Errorf("dial discord remote auth: %w", err)
	}

	sess := &discordQRSession{
		id:        subsonic.GenerateID(),
		userID:    userID,
		privKey:   privKey,
		pubKeyB64: pubKeyB64,
		expiresAt: time.Now().Add(discordRemoteAuthTTL),
		cancelCh:  make(chan struct{}),
		readyCh:   make(chan error, 1),
		status:    DiscordQRStatusPending,
	}

	var prev *discordQRSession
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = conn.Close()
		return DiscordQRSessionSnapshot{}, errors.New("discord presence manager closed")
	}
	m.qrMu.Lock()
	m.pruneExpiredQRSessionsLocked(time.Now())
	if prevID, ok := m.qrByUser[userID]; ok {
		prev = m.qrSessions[prevID]
	}
	m.qrSessions[sess.id] = sess
	m.qrByUser[userID] = sess.id
	m.qrMu.Unlock()
	m.wg.Add(1)
	m.mu.Unlock()

	if prev != nil {
		prev.mu.Lock()
		if !prev.done {
			prev.status = DiscordQRStatusCancelled
			prev.done = true
		}
		prev.mu.Unlock()
		prev.cancel()
	}

	go func() {
		defer m.wg.Done()
		m.runQRSession(sess, conn)
	}()

	readyTimer := time.NewTimer(discordRemoteAuthReadyTimeout)
	defer readyTimer.Stop()

	select {
	case rerr := <-sess.readyCh:
		if rerr != nil {
			sess.cancel()
			return DiscordQRSessionSnapshot{}, rerr
		}
		return sess.snapshot(), nil
	case <-ctx.Done():
		sess.cancel()
		return DiscordQRSessionSnapshot{}, ctx.Err()
	case <-readyTimer.C:
		sess.cancel()
		return DiscordQRSessionSnapshot{}, errors.New("timed out waiting for discord qr fingerprint")
	}
}

// GetQRSessionStatus returns the current status of a QR session owned by userID.
func (m *DiscordPresenceManager) GetQRSessionStatus(userID, sessionID string) (DiscordQRSessionSnapshot, bool) {
	if m == nil || userID == "" || strings.TrimSpace(sessionID) == "" {
		return DiscordQRSessionSnapshot{}, false
	}
	m.qrMu.Lock()
	m.pruneExpiredQRSessionsLocked(time.Now())
	sess := m.qrSessions[sessionID]
	m.qrMu.Unlock()

	if sess == nil || sess.userID != userID {
		return DiscordQRSessionSnapshot{}, false
	}
	return sess.snapshot(), true
}

// CancelQRSession cancels an active QR session owned by userID.
func (m *DiscordPresenceManager) CancelQRSession(userID, sessionID string) (DiscordQRSessionSnapshot, bool) {
	if m == nil || userID == "" || strings.TrimSpace(sessionID) == "" {
		return DiscordQRSessionSnapshot{}, false
	}
	m.qrMu.Lock()
	sess := m.qrSessions[sessionID]
	if sess != nil && sess.userID == userID && m.qrByUser[userID] == sessionID {
		delete(m.qrByUser, userID)
	}
	m.qrMu.Unlock()

	if sess == nil || sess.userID != userID {
		return DiscordQRSessionSnapshot{}, false
	}

	sess.mu.Lock()
	if !sess.done {
		sess.status = DiscordQRStatusCancelled
		sess.done = true
	}
	sess.mu.Unlock()
	sess.cancel()

	return sess.snapshot(), true
}

func (m *DiscordPresenceManager) cancelUserQRSessions(userID string) {
	if m == nil || userID == "" {
		return
	}
	var toCancel []*discordQRSession
	m.qrMu.Lock()
	delete(m.qrByUser, userID)
	for id, s := range m.qrSessions {
		if s.userID == userID {
			toCancel = append(toCancel, s)
			delete(m.qrSessions, id)
		}
	}
	m.qrMu.Unlock()

	for _, s := range toCancel {
		s.cancel()
	}
}

func (m *DiscordPresenceManager) cancelAllQRSessions() {
	if m == nil {
		return
	}
	var toCancel []*discordQRSession
	m.qrMu.Lock()
	for id, s := range m.qrSessions {
		toCancel = append(toCancel, s)
		delete(m.qrSessions, id)
	}
	m.qrByUser = make(map[string]string)
	m.qrMu.Unlock()

	for _, s := range toCancel {
		s.cancel()
	}
}

func (m *DiscordPresenceManager) pruneExpiredQRSessionsLocked(now time.Time) {
	for id, s := range m.qrSessions {
		if now.After(s.expiresAt.Add(discordRemoteAuthRetainAfter)) {
			delete(m.qrSessions, id)
			if m.qrByUser[s.userID] == id {
				delete(m.qrByUser, s.userID)
			}
		}
	}
}

type discordRemoteAuthMsg struct {
	Op                   string `json:"op"`
	HeartbeatInterval    int64  `json:"heartbeat_interval,omitempty"`
	EncryptedNonce       string `json:"encrypted_nonce,omitempty"`
	Fingerprint          string `json:"fingerprint,omitempty"`
	EncryptedUserPayload string `json:"encrypted_user_payload,omitempty"`
	Ticket               string `json:"ticket,omitempty"`
}

func (m *DiscordPresenceManager) runQRSession(sess *discordQRSession, conn *websocket.Conn) {
	var (
		hbStop     = make(chan struct{})
		hbStopOnce sync.Once
		hbWG       sync.WaitGroup
	)
	stopHB := func() {
		hbStopOnce.Do(func() { close(hbStop) })
	}

	writeJSON := func(v any) error {
		sess.writeMu.Lock()
		defer sess.writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(discordWriteTimeout))
		err := conn.WriteJSON(v)
		_ = conn.SetWriteDeadline(time.Time{})
		return err
	}

	// Enforce 2-minute TTL and explicit cancellation by closing the WS to unblock ReadMessage.
	ttlTimer := time.NewTimer(time.Until(sess.expiresAt))
	doneLoop := make(chan struct{})
	go func() {
		defer ttlTimer.Stop()
		select {
		case <-doneLoop:
			return
		case <-sess.cancelCh:
			_ = conn.Close()
		case <-ttlTimer.C:
			sess.mu.Lock()
			if !sess.done {
				sess.status = DiscordQRStatusExpired
				sess.done = true
			}
			sess.mu.Unlock()
			sess.signalReady(errors.New("qr session expired"))
			_ = conn.Close()
		}
	}()

	defer func() {
		close(doneLoop)
		stopHB()
		_ = conn.Close()
		hbWG.Wait()
		sess.mu.Lock()
		if !sess.done {
			sess.status = DiscordQRStatusExpired
			sess.done = true
		}
		sess.mu.Unlock()
		sess.signalReady(errors.New("remote auth closed before ready"))
	}()

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			sess.mu.Lock()
			if !sess.done {
				sess.status = DiscordQRStatusExpired
				sess.done = true
			}
			sess.mu.Unlock()
			sess.signalReady(err)
			return
		}

		var msg discordRemoteAuthMsg
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}

		switch msg.Op {
		case "hello":
			intervalMs := msg.HeartbeatInterval
			if intervalMs <= 0 {
				intervalMs = 41250
			}
			hbWG.Add(1)
			go func(interval time.Duration) {
				defer hbWG.Done()
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					select {
					case <-hbStop:
						return
					case <-sess.cancelCh:
						return
					case <-ticker.C:
						if werr := writeJSON(map[string]any{"op": "heartbeat"}); werr != nil {
							return
						}
					}
				}
			}(time.Duration(intervalMs) * time.Millisecond)

			if err := writeJSON(map[string]any{
				"op":                 "init",
				"encoded_public_key": sess.pubKeyB64,
			}); err != nil {
				sess.mu.Lock()
				sess.status = DiscordQRStatusError
				sess.lastErr = err.Error()
				sess.done = true
				sess.mu.Unlock()
				sess.signalReady(err)
				return
			}

		case "nonce_proof":
			ct, err := base64.StdEncoding.DecodeString(msg.EncryptedNonce)
			if err != nil {
				sess.mu.Lock()
				sess.status = DiscordQRStatusError
				sess.lastErr = "invalid encrypted nonce"
				sess.done = true
				sess.mu.Unlock()
				sess.signalReady(err)
				return
			}
			nonce, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, sess.privKey, ct, nil)
			if err != nil {
				sess.mu.Lock()
				sess.status = DiscordQRStatusError
				sess.lastErr = "failed to decrypt nonce"
				sess.done = true
				sess.mu.Unlock()
				sess.signalReady(err)
				return
			}
			sum := sha256.Sum256(nonce)
			proof := base64.RawURLEncoding.EncodeToString(sum[:])
			if err := writeJSON(map[string]any{
				"op":    "nonce_proof",
				"proof": proof,
			}); err != nil {
				sess.mu.Lock()
				sess.status = DiscordQRStatusError
				sess.lastErr = err.Error()
				sess.done = true
				sess.mu.Unlock()
				sess.signalReady(err)
				return
			}

		case "pending_remote_init":
			sess.mu.Lock()
			sess.qrURL = "https://discord.com/ra/" + msg.Fingerprint
			sess.status = DiscordQRStatusPending
			sess.mu.Unlock()
			sess.signalReady(nil)

		case "pending_ticket":
			ct, err := base64.StdEncoding.DecodeString(msg.EncryptedUserPayload)
			if err == nil {
				if plain, derr := rsa.DecryptOAEP(sha256.New(), rand.Reader, sess.privKey, ct, nil); derr == nil {
					parts := strings.SplitN(string(plain), ":", 4)
					username := ""
					if len(parts) == 4 {
						username = parts[3]
					}
					sess.mu.Lock()
					sess.status = DiscordQRStatusScanned
					sess.username = username
					sess.mu.Unlock()
				}
			}

		case "pending_login":
			if err := m.completeQRLogin(sess, msg.Ticket); err != nil {
				sess.mu.Lock()
				if !sess.done {
					sess.status = DiscordQRStatusError
					sess.lastErr = err.Error()
					sess.done = true
				}
				sess.mu.Unlock()
				return
			}
			sess.mu.Lock()
			if !sess.done {
				sess.status = DiscordQRStatusCompleted
				sess.done = true
			}
			sess.mu.Unlock()
			return

		case "cancel":
			sess.mu.Lock()
			sess.status = DiscordQRStatusExpired
			sess.done = true
			sess.mu.Unlock()
			sess.signalReady(errors.New("qr login cancelled by discord"))
			return

		case "heartbeat_ack":
			// No action required.
		}
	}
}

func (m *DiscordPresenceManager) completeQRLogin(sess *discordQRSession, ticket string) error {
	if strings.TrimSpace(ticket) == "" {
		return errors.New("missing login ticket")
	}

	m.mu.Lock()
	loginURL := m.remoteAuthLoginURL
	client := m.httpClient
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), discordRemoteAuthLoginTimeout)
	defer cancel()
	go func() {
		select {
		case <-sess.cancelCh:
			cancel()
		case <-ctx.Done():
		}
	}()

	body, err := json.Marshal(map[string]string{"ticket": ticket})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, loginURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("exchange remote auth ticket: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("remote auth login failed: HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		EncryptedToken string `json:"encrypted_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, discordCoverMaxBodyBytes)).Decode(&parsed); err != nil {
		return fmt.Errorf("decode remote auth login response: %w", err)
	}
	if strings.TrimSpace(parsed.EncryptedToken) == "" {
		return errors.New("empty encrypted_token in login response")
	}

	ct, err := base64.StdEncoding.DecodeString(parsed.EncryptedToken)
	if err != nil {
		return fmt.Errorf("decode encrypted_token: %w", err)
	}
	plainToken, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, sess.privKey, ct, nil)
	if err != nil {
		return fmt.Errorf("decrypt token: %w", err)
	}
	token := strings.TrimSpace(string(plainToken))
	if token == "" {
		return errors.New("decrypted discord token is empty")
	}

	select {
	case <-sess.cancelCh:
		return context.Canceled
	default:
	}
	sess.mu.Lock()
	done := sess.done
	sess.mu.Unlock()
	if done {
		return context.Canceled
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return context.Canceled
	}

	enabled := true
	if _, err := m.UpdateConfig(ctx, sess.userID, DiscordPresenceUpdateRequest{
		Token:   &token,
		Enabled: &enabled,
	}); err != nil {
		return fmt.Errorf("save discord token: %w", err)
	}
	return nil
}
