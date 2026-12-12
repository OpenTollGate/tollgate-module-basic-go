package mptcp_bonding

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Session is one paid bond session. Credential is deliberately not serialised:
// it is a runtime secret, not accounting data.
type Session struct {
	PeerID     string    `json:"peer_id"`
	Mint       string    `json:"mint"`
	PaymentURL string    `json:"-"`
	Endpoint   string    `json:"endpoint,omitempty"`
	Method     string    `json:"method,omitempty"`
	Credential string    `json:"-"`
	Allotment  uint64    `json:"allotment"`
	Metric     string    `json:"metric"`
	Spent      uint64    `json:"spent"`
	PaidAt     time.Time `json:"paid_at"`
	ExpiresAt  time.Time `json:"expires_at,omitempty"`
}

// TokenCreator buys a Cashu token for a mint and amount. The host supplies it
// so the leaf module carries no wallet dependency.
type TokenCreator func(ctx context.Context, mint string, amount uint64) (string, error)

// TokenRecoverer returns a token whose POST failed to the wallet (or records it
// for manual recovery). It is called only when the failure is definitive: a
// transport error or a non-2xx response. A 2xx with a malformed body is
// ambiguous and is NOT auto-redeemed, because the server may already have spent
// the token.
type TokenRecoverer func(token, mint string, cause error)

// SessionCredentialSource buys a Cashu session from the peer's payment
// endpoint and returns the ephemeral Shadowsocks password it grants.
//
// The password is cached until shortly before the session expires. Every switch
// therefore gets a fresh per-session credential, and nothing long-lived is
// written to the config or the state file.
type SessionCredentialSource struct {
	CreateToken  TokenCreator
	RecoverToken TokenRecoverer
	Client       *http.Client
	Now          func() time.Time
	Logger       Logger

	// Steps is the purchase size in steps. Zero means one step (or the peer's
	// min_steps, whichever is larger).
	Steps uint64

	mu       sync.Mutex
	sessions map[string]Session
}

func (s *SessionCredentialSource) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *SessionCredentialSource) logger() Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return DefaultLogger()
}

func (s *SessionCredentialSource) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Credential returns a live session credential, buying one if needed.
func (s *SessionCredentialSource) Credential(ctx context.Context, peer Peer) (string, error) {
	now := s.now()

	s.mu.Lock()
	if sess, ok := s.sessions[peer.ID]; ok {
		sameTarget := sess.Mint == peer.Mint && sess.PaymentURL == peer.PaymentURL()
		if sameTarget && sess.Credential != "" && (sess.ExpiresAt.IsZero() || sess.ExpiresAt.After(now.Add(60*time.Second))) {
			cred := sess.Credential
			s.mu.Unlock()
			return cred, nil
		}
	}
	s.mu.Unlock()

	credential, sess, err := s.pay(ctx, peer, now)
	if err != nil {
		s.mu.Lock()
		delete(s.sessions, peer.ID)
		s.mu.Unlock()
		return "", err
	}
	s.mu.Lock()
	if s.sessions == nil {
		s.sessions = make(map[string]Session)
	}
	s.sessions[peer.ID] = sess
	s.mu.Unlock()
	return credential, nil
}

func (s *SessionCredentialSource) pay(ctx context.Context, peer Peer, now time.Time) (string, Session, error) {
	if s.CreateToken == nil {
		return "", Session{}, fmt.Errorf("mptcp_bonding: peer %q needs a paid session but no token creator is configured", peer.ID)
	}
	if strings.TrimSpace(peer.Mint) == "" {
		return "", Session{}, fmt.Errorf("mptcp_bonding: peer %q has no mint", peer.ID)
	}
	if peer.PricePerStep == 0 || peer.StepSize == 0 {
		return "", Session{}, fmt.Errorf("mptcp_bonding: peer %q has no price/step_size", peer.ID)
	}
	url := peer.PaymentURL()
	if url == "" {
		return "", Session{}, fmt.Errorf("mptcp_bonding: peer %q has no payment endpoint", peer.ID)
	}

	steps := s.Steps
	if steps == 0 {
		steps = 1
	}
	if peer.MinSteps > steps {
		steps = peer.MinSteps
	}
	if peer.PricePerStep > math.MaxUint64/steps {
		return "", Session{}, fmt.Errorf("mptcp_bonding: peer %q amount overflows", peer.ID)
	}
	amount := peer.PricePerStep * steps

	token, err := s.CreateToken(ctx, peer.Mint, amount)
	if err != nil {
		return "", Session{}, fmt.Errorf("mptcp_bonding: create token for %q: %w", peer.ID, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBufferString(token))
	if err != nil {
		s.recoverToken(token, peer.Mint, err)
		return "", Session{}, fmt.Errorf("mptcp_bonding: build payment request: %w", err)
	}
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Accept", "application/json")
	req.Close = true

	resp, err := s.client().Do(req)
	if err != nil {
		// No response: the server may or may not have seen it. This is the
		// definitive-failure case where returning the token to the wallet is
		// the safe recovery.
		s.recoverToken(token, peer.Mint, err)
		return "", Session{}, fmt.Errorf("mptcp_bonding: POST %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return "", Session{}, fmt.Errorf("mptcp_bonding: read payment response: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		cause := fmt.Errorf("payment endpoint %s returned %s: %s", url, resp.Status, strings.TrimSpace(string(body)))
		s.recoverToken(token, peer.Mint, cause)
		return "", Session{}, cause
	}

	var parsed struct {
		Allotment  uint64 `json:"allotment"`
		Metric     string `json:"metric"`
		Credential string `json:"credential"`
		Endpoint   string `json:"endpoint"`
		Method     string `json:"method"`
		ExpiresAt  string `json:"expires_at"`
		Transport  string `json:"transport"`
		Error      string `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		// 2xx but unparseable: ambiguous. Do not auto-redeem; the server may
		// already have spent the token.
		return "", Session{}, fmt.Errorf("mptcp_bonding: payment endpoint %s returned 2xx without a JSON session; token not auto-recovered", url)
	}
	if strings.TrimSpace(parsed.Error) != "" {
		cause := fmt.Errorf("payment rejected by %s: %s", url, parsed.Error)
		s.recoverToken(token, peer.Mint, cause)
		return "", Session{}, cause
	}
	if strings.TrimSpace(parsed.Credential) == "" {
		return "", Session{}, fmt.Errorf("mptcp_bonding: payment endpoint %s returned no per-session credential; token not auto-recovered", url)
	}

	var expires time.Time
	if parsed.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339, parsed.ExpiresAt); err == nil {
			expires = t
		}
	}
	sess := Session{
		PeerID:     peer.ID,
		Mint:       peer.Mint,
		PaymentURL: url,
		Endpoint:   parsed.Endpoint,
		Method:     parsed.Method,
		Credential: parsed.Credential,
		Allotment:  parsed.Allotment,
		Metric:     parsed.Metric,
		Spent:      amount,
		PaidAt:     now,
		ExpiresAt:  expires,
	}
	s.logger().Infof("bond: paid %d sats for peer %q (allotment %d %s)", amount, peer.ID, parsed.Allotment, parsed.Metric)
	return parsed.Credential, sess, nil
}

func (s *SessionCredentialSource) recoverToken(token, mint string, cause error) {
	if s.RecoverToken == nil {
		return
	}
	s.RecoverToken(token, mint, cause)
}

// Sessions returns a copy of the accounting state, sorted by peer ID.
func (s *SessionCredentialSource) Sessions() []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		out = append(out, sess)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PeerID < out[j].PeerID })
	return out
}

// Session returns one peer's accounting state.
func (s *SessionCredentialSource) Session(peerID string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[peerID]
	return sess, ok
}

// Invalidate drops a cached session so the next call buys a new one.
func (s *SessionCredentialSource) Invalidate(peerID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, peerID)
}
