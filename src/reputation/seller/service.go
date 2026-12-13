package seller

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
)

// TokenRequest is one blinded token the buyer asked to be signed.
type TokenRequest struct {
	KeyID   [32]byte
	Blinded []byte
}

// Request is a validated token request for one purchase.
type Request struct {
	KeySetID string
	Tokens   []TokenRequest
}

// Signature is one blind signature, in request order.
type Signature struct {
	KeyID     [32]byte
	Signature []byte
}

// Service owns the seller's period keys and the signatures already given.
type Service struct {
	store *Store
	now   func() time.Time
	// Headers fetches block headers for stamps; nil uses the public
	// explorers. Tests inject a fake.
	Headers exitproto.HeaderSource
	mu      sync.Mutex
}

// NewService wraps a store. now may be nil (time.Now).
func NewService(store *Store) *Service {
	return &Service{store: store, now: time.Now}
}

// CurrentPeriod is the period at the service's clock.
func (s *Service) CurrentPeriod() uint64 {
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	return exitproto.PeriodOf(uint64(now().Unix()))
}

// EnsurePeriod returns the key set for a period, generating and persisting it
// on first use. Key generation is expensive; callers run it off the payment
// path.
func (s *Service) EnsurePeriod(period uint64) (*KeySet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureLocked(period)
}

func (s *Service) loadPeriod(period uint64) (*KeySet, error) {
	set, ok, err := s.store.LoadKeySet(period)
	if err != nil || !ok {
		return nil, err
	}
	return set, nil
}

func (s *Service) ensureLocked(period uint64) (*KeySet, error) {
	if s.store == nil {
		return nil, fmt.Errorf("seller: no store")
	}
	if set, ok, err := s.store.LoadKeySet(period); err != nil {
		return nil, err
	} else if ok {
		return set, nil
	}
	set, err := GenerateKeySet(period)
	if err != nil {
		return nil, err
	}
	if err := s.store.SaveKeySet(set); err != nil {
		return nil, err
	}
	return set, nil
}

// KeySetID returns a period's key set id if its keys are already made. It
// never generates: the advertisement must not block on RSA key generation.
func (s *Service) KeySetID(period uint64) (string, bool) {
	set, err := s.loadPeriod(period)
	if err != nil || set == nil {
		return "", false
	}
	return set.KeySetID(), true
}

// CertificateTags returns a period's certificate tags, generating the keys if
// needed. The caller sets created_at to Made(period) and signs the event.
func (s *Service) CertificateTags(period uint64) ([][]string, error) {
	set, err := s.EnsurePeriod(period)
	if err != nil {
		return nil, err
	}
	return set.CertificateTags(), nil
}

// FindKeySet returns the key set for an id, looking at the current period and
// its neighbours (a purchase at a boundary may name either).
func (s *Service) FindKeySet(keyset string) (*KeySet, error) {
	current := s.CurrentPeriod()
	// The current period may be generated on first use; the neighbours are
	// only read. A seller makes the next period's keys ahead of time, and an
	// old period's keys are kept for late orders.
	for _, period := range []uint64{current, current - 1, current + 1} {
		var (
			set *KeySet
			err error
		)
		if period == current {
			set, err = s.EnsurePeriod(period)
		} else {
			set, err = s.loadPeriod(period)
		}
		if err != nil {
			return nil, err
		}
		if set != nil && set.KeySetID() == keyset {
			return set, nil
		}
	}
	return nil, fmt.Errorf("seller: key set %s is not current or adjacent", keyset)
}

// Prepare parses and validates a request against the paid amount. The
// purchase key (a token hash or order id) is the idempotency key.
func (s *Service) Prepare(purchaseKey, keyset string, headers []string, paidSats uint64) (*Request, error) {
	if purchaseKey == "" {
		return nil, fmt.Errorf("seller: empty purchase key")
	}
	keyset = strings.TrimSpace(keyset)
	if keyset == "" {
		return nil, fmt.Errorf("seller: empty key set")
	}
	set, err := s.FindKeySet(keyset)
	if err != nil {
		return nil, err
	}
	if len(headers) == 0 {
		return nil, fmt.Errorf("seller: no blinded messages")
	}
	if len(headers) > exitproto.MaxTokens {
		return nil, fmt.Errorf("seller: %d blinded messages, want at most %d", len(headers), exitproto.MaxTokens)
	}
	req := &Request{KeySetID: keyset}
	seen := make(map[string]struct{}, len(headers))
	var actual []uint64
	for _, header := range headers {
		keyID, blinded, err := parseTokenHeader(header)
		if err != nil {
			return nil, err
		}
		key := set.KeyForID(keyID)
		if key == nil {
			return nil, fmt.Errorf("seller: key %x is not in the named key set", keyID)
		}
		dup := fmt.Sprintf("%x:%x", keyID, blinded)
		if _, ok := seen[dup]; ok {
			return nil, fmt.Errorf("seller: a blinded message is shown twice")
		}
		seen[dup] = struct{}{}
		actual = append(actual, key.Sat)
		req.Tokens = append(req.Tokens, TokenRequest{KeyID: keyID, Blinded: blinded})
	}
	expected := exitproto.Split(paidSats)
	sort.Slice(actual, func(i, j int) bool { return actual[i] < actual[j] })
	sort.Slice(expected, func(i, j int) bool { return expected[i] < expected[j] })
	if len(actual) != len(expected) {
		return nil, fmt.Errorf("seller: %d tokens for %d sat, want the denominations %v", len(actual), paidSats, expected)
	}
	for i := range actual {
		if actual[i] != expected[i] {
			return nil, fmt.Errorf("seller: token denominations %v do not match the price's %v", actual, expected)
		}
	}
	blinded := make([][]byte, 0, len(req.Tokens))
	for _, token := range req.Tokens {
		blinded = append(blinded, token.Blinded)
	}
	if err := s.store.SaveRequest(purchaseKey, keyset, blinded); err != nil {
		return nil, err
	}
	return req, nil
}

// Sign signs a prepared request and persists the result. The same purchase
// key returns the same signatures: a retry gets the first answer.
func (s *Service) Sign(purchaseKey string, req *Request) ([]Signature, error) {
	if req == nil {
		return nil, fmt.Errorf("seller: nil request")
	}
	if keyset, stored, ok, err := s.store.LoadSignatures(purchaseKey); err != nil {
		return nil, err
	} else if ok && len(stored) == len(req.Tokens) {
		if keyset != req.KeySetID {
			return nil, fmt.Errorf("seller: purchase %s was signed with another key set", purchaseKey)
		}
		out := make([]Signature, 0, len(stored))
		for i, sig := range stored {
			out = append(out, Signature{KeyID: req.Tokens[i].KeyID, Signature: sig})
		}
		return out, nil
	}

	set, err := s.FindKeySet(req.KeySetID)
	if err != nil {
		return nil, err
	}
	out := make([]Signature, 0, len(req.Tokens))
	blinded := make([][]byte, 0, len(req.Tokens))
	signatures := make([][]byte, 0, len(req.Tokens))
	for _, token := range req.Tokens {
		sig, err := set.SignBlinded(token.KeyID, token.Blinded)
		if err != nil {
			return nil, err
		}
		out = append(out, Signature{KeyID: token.KeyID, Signature: sig})
		blinded = append(blinded, token.Blinded)
		signatures = append(signatures, sig)
	}
	if err := s.store.SaveSignatures(purchaseKey, req.KeySetID, blinded, signatures); err != nil {
		return nil, err
	}
	return out, nil
}

// AddTags appends the signatures to a kind-1022 event's tags. The caller
// re-signs the event afterwards (the signature covers the tags).
func AddTags(tags [][]string, signatures []Signature) [][]string {
	for _, sig := range signatures {
		tags = append(tags, []string{"token", hex.EncodeToString(sig.KeyID[:]), base64.StdEncoding.EncodeToString(sig.Signature)})
	}
	return tags
}

func parseTokenHeader(header string) ([32]byte, []byte, error) {
	parts := strings.SplitN(strings.TrimSpace(header), ":", 2)
	if len(parts) != 2 {
		return [32]byte{}, nil, fmt.Errorf("seller: token header is not <key id>:<blinded>")
	}
	rawKey, err := hex.DecodeString(parts[0])
	if err != nil || len(rawKey) != 32 || parts[0] != strings.ToLower(parts[0]) {
		return [32]byte{}, nil, fmt.Errorf("seller: token key id is not 64 lowercase hex digits")
	}
	var keyID [32]byte
	copy(keyID[:], rawKey)
	blinded, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil || base64.StdEncoding.EncodeToString(blinded) != parts[1] {
		return [32]byte{}, nil, fmt.Errorf("seller: blinded message is not one base64 spelling")
	}
	if len(blinded) != exitproto.Size {
		return [32]byte{}, nil, fmt.Errorf("seller: blinded message is %d bytes, want %d", len(blinded), exitproto.Size)
	}
	return keyID, blinded, nil
}
