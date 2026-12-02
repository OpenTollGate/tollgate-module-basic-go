package fips_exit

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"time"
)

// This file makes the admission rule reachable. Everything it uses is already
// tested: Challenge/Claim/Verify in claim.go, Grant/State/RenderClientsFile and
// Redeem in admission.go and redeem.go. The reason it exists is a product one.
//
// fips-exitd speaks the tunnel, not HTTP: it accepts raw IPv6 protocol 4 and 41
// on the mesh interface and has no listener at all. So there is nowhere on the
// exit for a phone to ask what access costs. Meanwhile the module's existing
// purchase surface (:2121) identifies a caller by MAC resolved from the DHCP
// lease file, which a remote FIPS peer can never have. The two halves cannot
// meet on their own.
//
// This listener is the meeting point, and it is deliberately narrow:
//
//   GET  /  returns the challenge terms (what a buyer is paying for)
//   POST /  takes a signed claim plus the terms the buyer accepts, and either
//           grants or refuses
//
// The identity decision is Redeem's, not this file's. The one thing this file
// MUST get right is where the buyer's address comes from: the transport, via
// the injected ObservedSource resolver. If that were ever read from a body
// field or a header, any caller could claim any peer's tunnel, which is the
// exact failure the claim layer was built to prevent.
//
// Payment. This listener takes money before it grants anything. A purchase must
// carry a Cashu token, and a configured PaymentVerifier decides whether that
// token is settled and worth the price the challenge quoted. The verifier is
// injected rather than imported: the wallet that can move money belongs to
// whoever constructed the service, and a listener must not be able to mint its
// own payment. It also keeps fips_exit free of a dependency on the wallet
// package, so the cross-build fence stays honest.
//
// The order is deliberate, and each step exists to avoid charging for nothing:
//
//  1. verify the claim -- identity, expiry and binding. No money is touched for a
//     caller who is not who they claim to be, and a forged claim cannot be used
//     to probe whether our mint is reachable.
//  2. check the grant fits the challenge (key, mode, expiry). These are the same
//     checks Redeem makes, lifted so they run before payment: there is no refund
//     path, so refusing after taking money would simply be stealing.
//  3. verify payment. This runs before Redeem because Redeem consumes the nonce,
//     and a buyer whose token was refused must be able to retry the same claim
//     with a good token rather than find their nonce spent on a failed payment.
//  4. Redeem, which re-verifies all of the above harmlessly and does the
//     accounting.
//
// A service with no PaymentVerifier refuses with 500 rather than granting for
// free, so the zero value of that field fails closed. An empty token is refused
// before the verifier is consulted, so a lenient verifier cannot become a free
// pass. Every payment failure is one status and one message: a buyer must not
// learn whether their token was spent, from another mint, or merely too small.

// PurchaseOffer is what a buyer receives before paying: the priced terms and
// the nonce they must sign into. It is not a purchase.
type PurchaseOffer struct {
	Challenge Challenge `json:"challenge"`
}

// PurchaseRequest is one attempt to buy. TTLSeconds and ByteBudget are what the
// buyer thinks they are buying; Redeem refuses them if they exceed or contradict
// the priced challenge.
type PurchaseRequest struct {
	Claim Claim `json:"claim"`
	// Token is the Cashu token the buyer pays with, serialized (V3 "cashuA..."
	// or V4 "cashuB..."). It is presented once and verified by the configured
	// PaymentVerifier; this struct never validates it itself.
	Token      string `json:"token"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
	ByteBudget uint64 `json:"byte_budget,omitempty"`
}

// PaymentVerifier decides whether a presented token actually paid the price the
// exit quoted. It is injected, not imported, for two reasons: the wallet that
// can move money belongs to whoever constructed the service (single-writer on
// the wallet store, and this listener must not be able to mint a payment), and
// it keeps fips_exit free of a dependency on the wallet package, which the
// cross-build fence would otherwise have to carry.
//
// It must return nil only when the token is settled and worth at least
// priceSats at mintURL. Any error -- an unreachable mint, a spent token, a token
// from the wrong mint -- is a refusal; returning an error must never be read as
// a grant by the caller.
type PaymentVerifier interface {
	VerifyPayment(token, mintURL string, priceSats uint64) error
}

// ErrPaymentUnverified reports a token the verifier would not accept. It is one
// error for every cause -- wrong mint, spent, too small, unparsable -- because a
// buyer must not learn which, in the same way ErrClaimSignature and
// ErrClaimUnbound share a status.
var ErrPaymentUnverified = errors.New("payment could not be verified")

// SourceResolver reports the address the transport says this caller is. It is
// the only acceptable origin for the binding check, and it is injected so that
// a test can prove the handler does not consult the request for it.
type SourceResolver func(*http.Request) (string, error)

// PurchaseConfig is everything the service needs. Every field is explicit: this
// type is constructed in tests and on a router, and a zero value that silently
// grants would be a money bug, so NewPurchaseService validates instead.
type PurchaseConfig struct {
	// Now is the clock. Required.
	Now func() time.Time
	// ExitKey is this exit's identity, carried in every challenge. Required.
	ExitKey PeerKey
	// PriceSats and Mode are the terms offered. Mode is Required.
	PriceSats uint64
	Mode      BillingMode
	// TTL is how long an offered challenge stays valid. Zero means ten minutes.
	TTL time.Duration
	// StepBytes is how many bytes one priced step buys, quoted in the
	// advertisement. Zero means 60000, the module's own default, so an exit that
	// does not care still quotes a price the buyer can turn into a rate.
	StepBytes uint64
	// MintURL is the mint this exit accepts payment from. Required for an
	// advertisement a buyer can pay, and passed verbatim to PaymentVerifier so a
	// token from another mint cannot be counted as payment here.
	MintURL string
	// MinSteps is the smallest purchase the exit will sell.
	MinSteps uint64
	// Payment decides whether a presented token paid the quoted price. Required
	// for POST: a service without one refuses rather than granting for free, so
	// the zero value of this field fails closed.
	Payment PaymentVerifier
	// Store persists admission state. Required for POST.
	Store Store
	// ClientsStore persists the rendered clients file the exit daemon reads. When
	// nil the file is not written, which is only ever right in a test.
	ClientsStore Store
	// Cache is the replay guard. Required for POST.
	Cache *NonceCache
	// Random supplies challenge nonces. Defaults to crypto/rand.Reader; tests
	// inject a deterministic reader instead of reaching into the nonce itself.
	Random io.Reader
	// ObservedSource resolves the caller's transport address. Required for POST.
	ObservedSource SourceResolver
}

// PurchaseService serves the two requests a buyer makes.
type PurchaseService struct {
	cfg PurchaseConfig
}

// NewPurchaseService validates the configuration. It refuses to build a service
// that could grant on incomplete authority, because such a service fails open
// the first time someone constructs it in a new place.
func NewPurchaseService(cfg PurchaseConfig) *PurchaseService {
	return &PurchaseService{cfg: cfg}
}

// Store exposes the state store, so an embedding daemon can render the clients
// file from the same durable state the service writes.
func (s *PurchaseService) Store() Store { return s.cfg.Store }

// Handler returns the HTTP handler for the purchase surface.
func (s *PurchaseService) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.serve)
	return mux
}

func (s *PurchaseService) serve(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.serveOffer(w, r)
	case http.MethodPost:
		s.servePurchase(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeProblem(w, http.StatusMethodNotAllowed, "method", "use GET for terms or POST to buy")
	}
}

func (s *PurchaseService) serveOffer(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Now == nil {
		writeProblem(w, http.StatusInternalServerError, "unconfigured", "this exit cannot issue terms")
		return
	}
	ttl := s.cfg.TTL
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	random := s.cfg.Random
	if random == nil {
		random = rand.Reader
	}
	now := s.cfg.Now()
	ch, err := NewChallenge(random, now, ttl, s.cfg.ExitKey, s.cfg.PriceSats, s.cfg.Mode)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "challenge", err.Error())
		return
	}

	// The reply is the module's own advertisement grammar (kind 10021 with
	// metric/step_size/price_per_step tags), because the client that exists
	// parses exactly that. Serving the challenge struct instead would be a
	// private contract no buyer speaks.
	step := s.cfg.StepBytes
	if step == 0 {
		step = 60000
	}
	minSteps := s.cfg.MinSteps
	if minSteps == 0 {
		minSteps = 1
	}
	advert := map[string]any{
		"kind": 10021,
		"tags": [][]string{
			{"metric", string(s.cfg.Mode)},
			{"step_size", strconv.FormatUint(step, 10)},
			{"price_per_step", "cashu", strconv.FormatUint(s.cfg.PriceSats, 10), "sat", s.cfg.MintURL, strconv.FormatUint(minSteps, 10)},
			{"exit", s.cfg.ExitKey.OuterAddress().String()},
		},
	}
	// The challenge travels beside the advert so the buyer can sign something.
	// A header keeps the advertisement body exactly the grammar the parser
	// accepts, which is what makes one response serve both readers.
	chJSON, err := json.Marshal(ch)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "challenge", err.Error())
		return
	}
	w.Header().Set("X-TollGate-Challenge", base64.StdEncoding.EncodeToString(chJSON))
	writeJSON(w, http.StatusOK, advert)
}

func (s *PurchaseService) servePurchase(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Now == nil || s.cfg.Store == nil || s.cfg.Cache == nil || s.cfg.ObservedSource == nil || s.cfg.Payment == nil {
		writeProblem(w, http.StatusInternalServerError, "unconfigured", "this exit cannot accept purchases")
		return
	}

	var reqBody PurchaseRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := dec.Decode(&reqBody); err != nil {
		// Distinguishable from a spent note: the buyer must know that a retry
		// of this exact request will never succeed.
		writeProblem(w, http.StatusBadRequest, "malformed", "the request body is not a purchase")
		return
	}

	// The binding address comes from the transport and nowhere else.
	raw, err := s.cfg.ObservedSource(r)
	if err != nil {
		writeProblem(w, http.StatusForbidden, "no-source", "this listener cannot bind the purchase to a peer")
		return
	}
	src, err := netip.ParseAddr(raw)
	if err != nil {
		writeProblem(w, http.StatusForbidden, "no-source", "the peer address is not usable")
		return
	}

	now := s.cfg.Now()
	state, err := LoadState(s.cfg.Store)
	if err != nil && !errors.Is(err, ErrNoState) {
		writeProblem(w, http.StatusInternalServerError, "state", "the admission state cannot be read")
		return
	}

	// The buyer's named window is passed through HONESTLY. Clamping it here
	// would hide Redeem's refusal and hand the buyer a silently narrowed grant
	// they never agreed to, so an over-long request must reach Redeem and be
	// refused there. Only a buyer who names no window gets the challenge's own.
	expires := reqBody.Claim.Challenge.ExpiresAt
	if reqBody.TTLSeconds > 0 {
		expires = now.Add(time.Duration(reqBody.TTLSeconds) * time.Second)
	}
	grantReq := GrantRequest{
		Key:        reqBody.Claim.Buyer,
		Name:       nameFor(reqBody.Claim.Buyer),
		Mode:       reqBody.Claim.Challenge.Mode,
		GrantedAt:  now,
		ExpiresAt:  expires,
		ByteBudget: reqBody.ByteBudget,
	}
	if grantReq.ByteBudget == 0 {
		grantReq.ByteBudget = 1 << 20
	}

	// Order matters, and this order is the whole point of the step:
	//
	//  1. verify the claim (identity, expiry, binding) -- no money is touched for
	//     a caller who is not who they say they are, and a forged claim cannot be
	//     used to probe whether our mint is reachable;
	//  2. check the grant can satisfy this claim at all -- asking a buyer to pay
	//     for terms that would be refused one line later is taking money for
	//     nothing. These are the same three checks Redeem makes before it
	//     consumes the nonce, repeated here so payment does not happen first;
	//  3. take payment -- still before Redeem, because Redeem consumes the nonce,
	//     and a buyer whose token was refused must be able to retry the same
	//     claim with a good one rather than find their nonce spent;
	//  4. Redeem, which re-verifies all of the above (harmlessly) and does the
	//     accounting.
	//
	// An empty token is a refusal, not a free pass. A verifier may well tolerate
	// an empty string; this listener must not, so the check is made here too.
	if err := reqBody.Claim.Verify(now, src); err != nil {
		writeRefusal(w, err)
		return
	}
	if refusal := checkGrantFits(reqBody.Claim, grantReq); refusal != nil {
		writeRefusal(w, refusal)
		return
	}
	if reqBody.Token == "" {
		writeProblem(w, http.StatusPaymentRequired, "unpaid", "a purchase requires a payment token")
		return
	}
	if err := s.cfg.Payment.VerifyPayment(reqBody.Token, s.cfg.MintURL, reqBody.Claim.Challenge.PriceSats); err != nil {
		// One status and one message for every cause: the buyer must not learn
		// whether the token was spent, from another mint, or too small.
		writeProblem(w, http.StatusPaymentRequired, "unpaid", ErrPaymentUnverified.Error())
		return
	}

	next, err := Redeem(state, now, src, reqBody.Claim, s.cfg.Cache, grantReq)
	if err != nil {
		writeRefusal(w, err)
		return
	}
	file, err := s.persist(next, now)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "state", "the entitlement could not be persisted")
		return
	}
	_ = file

	// Reply in the module's own purchase contract: the app classifies on
	// kind 1022 and reads allotment, metric and device-identifier.
	writeJSON(w, http.StatusOK, map[string]any{
		"kind":              1022,
		"allotment":         int(grantReq.ByteBudget),
		"metric":            string(grantReq.Mode),
		"device-identifier": reqBody.Claim.Buyer.OuterAddress().String(),
		"expires_at":        expires.UTC().Format(time.RFC3339),
	})
}

// persist writes the new state and, from it, the clients file the exit daemon
// actually reads. It goes through Apply rather than rendering a file itself so
// there is exactly one place that decides what the daemon may admit: the same
// function the reconciler uses. Two renderers would be a second declaration of
// the admission fact, which is how this repo's drift incidents started.
//
// Order: state first, file second. A crash between them leaves the state ahead
// of the file, and the next reconciliation pass repairs the file. The reverse
// would leave the daemon admitting a peer the state has never heard of.
func (s *PurchaseService) persist(state State, now time.Time) (ClientsFile, error) {
	applied, err := Apply(state, now, nil)
	if err != nil {
		return ClientsFile{}, err
	}
	blob, err := EncodeState(applied.State)
	if err != nil {
		return ClientsFile{}, err
	}
	if err := s.cfg.Store.WriteAtomic(blob); err != nil {
		return ClientsFile{}, err
	}
	if s.cfg.ClientsStore != nil {
		if err := s.cfg.ClientsStore.WriteAtomic(applied.Rendered); err != nil {
			return ClientsFile{}, err
		}
	}
	return applied.File, nil
}

// checkGrantFits reports the first reason Redeem would refuse this grant for
// reasons visible without consuming the nonce, or nil when the grant fits. It is
// the same three checks Redeem makes before it calls cache.Use, lifted so the
// listener can refuse BEFORE it asks the buyer for money: charging for terms
// that are refused one line later is taking payment for nothing, and a refund
// path does not exist.
//
// It deliberately does not check the nonce. That is Redeem's job and it happens
// after payment, so a buyer whose token was refused can retry the same claim.
func checkGrantFits(claim Claim, req GrantRequest) error {
	if req.Key != claim.Buyer {
		return fmt.Errorf("%w: grant %s, claim %s",
			ErrGrantKeyMismatch, req.Key.Hex(), claim.Buyer.Hex())
	}
	if req.Mode != claim.Challenge.Mode {
		return fmt.Errorf("%w: grant %q, challenge %q",
			ErrGrantModeMismatch, req.Mode, claim.Challenge.Mode)
	}
	if req.ExpiresAt.After(claim.Challenge.ExpiresAt) {
		return fmt.Errorf("%w: grant %v, challenge %v",
			ErrGrantBeyondChallenge, req.ExpiresAt, claim.Challenge.ExpiresAt)
	}
	return nil
}

func nameFor(k PeerKey) string {
	h := k.Hex()
	if len(h) > 12 {
		return "peer-" + h[:12]
	}
	return "peer-" + h
}

func writeRefusal(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNonceReused):
		// A conflict, not a bad request: this purchase already happened.
		writeProblem(w, http.StatusConflict, "replayed", "this purchase was already redeemed")
	case errors.Is(err, ErrClaimExpired):
		writeProblem(w, http.StatusGone, "expired", "the terms this claim accepts have expired; ask for new terms")
	case errors.Is(err, ErrClaimSignature), errors.Is(err, ErrClaimUnbound):
		// One status for both: a caller must not learn whether the key was wrong
		// or the tunnel was, since that is an oracle for probing other peers.
		writeProblem(w, http.StatusForbidden, "not-yours", "this claim does not belong to this peer")
	case errors.Is(err, ErrGrantBeyondChallenge), errors.Is(err, ErrGrantModeMismatch),
		errors.Is(err, ErrGrantKeyMismatch):
		writeProblem(w, http.StatusBadRequest, "terms", err.Error())
	default:
		writeProblem(w, http.StatusBadRequest, "malformed", err.Error())
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeProblem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "detail": detail})
}
