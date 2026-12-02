package fipspurchase

// NUT-07 establishes proof state, NOT who redeemed a token or for which order.
// MintSettlement also requires authenticated purchase attribution.
//
// Two rules make this safe, and both come from an incident this repository already
// has (#834): a mint's answer is only evidence about the Y values that were ASKED
// ABOUT. An answer naming a different Y, or naming the same Y twice to pad a short
// reply, is rejected rather than counted. A mint that under-reports must not be able
// to make a purchase look settled.
//
// The Y value is derived from a proof secret by hashing to a curve point. That is
// secp256k1 work, and it is deliberately NOT done here: the caller owns the token and
// injects the derived values, so this package stays free of cryptography and the
// module's cgo-free build is unaffected.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ProofState is one proof's reported state, as NUT-07 spells it.
type ProofState string

const (
	// StateUnspent means the mint has not seen this proof spent.
	StateUnspent ProofState = "UNSPENT"
	// StateSpent means the mint accepted a redemption of this proof.
	StateSpent ProofState = "SPENT"
	// StatePending means a redemption is in flight. It is neither.
	StatePending ProofState = "PENDING"
)

// ErrMintAnswer is returned when the mint's answer cannot be trusted as evidence
// about the proofs that were asked about.
var ErrMintAnswer = errors.New("fipspurchase: the mint's answer is not evidence about these proofs")

// ErrNoProofs is returned when settlement is asked about nothing.
var ErrNoProofs = errors.New("fipspurchase: settlement needs at least one proof")

// CheckStateRequest is the NUT-07 body. It is the whole wire contract.
type CheckStateRequest struct {
	Ys []string `json:"Ys"`
}

// CheckStateResponse is the NUT-07 answer.
type CheckStateResponse struct {
	States []struct {
		Y     string `json:"Y"`
		State string `json:"state"`
	} `json:"states"`
}

// MintTransport sends one NUT-07 request and returns the HTTP status and body. It is
// the only thing this file knows about the network, so a test needs no mint.
type MintTransport interface {
	PostCheckState(ctx context.Context, mintURL string, body []byte) (status int, response []byte, err error)
}

// HTTPMintTransport talks to a mint over HTTP.
type HTTPMintTransport struct {
	Client *http.Client
	// Timeout bounds one question. A mint that does not answer must not hold a
	// purchase open indefinitely.
	Timeout time.Duration
}

// PostCheckState implements MintTransport.
func (t HTTPMintTransport) PostCheckState(ctx context.Context, mintURL string, body []byte) (int, []byte, error) {
	client := t.Client
	if client == nil {
		client = &http.Client{}
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	url := strings.TrimRight(mintURL, "/") + "/v1/checkstate"
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("fipspurchase: build checkstate request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("fipspurchase: ask the mint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	// The body is bounded: a mint is a stranger, and an unbounded read is how a
	// hostile or broken endpoint becomes a memory problem in a payment path.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("fipspurchase: read the mint's answer: %w", err)
	}
	return resp.StatusCode, raw, nil
}

// VerifySpent asks the mint whether every one of ys is spent.
//
// It returns spent=true only when EVERY asked-for Y is answered exactly once and every
// answer is SPENT. Anything else — a missing Y, a foreign Y, a duplicate, PENDING, an
// error status — returns spent=false with an error or an explicit reason, because
// "probably settled" is not a state a seller may grant access on.
func VerifySpent(ctx context.Context, transport MintTransport, mintURL string, ys []string) (spent bool, why string, err error) {
	if transport == nil {
		return false, "", fmt.Errorf("fipspurchase: no mint transport")
	}
	if mintURL == "" {
		return false, "", fmt.Errorf("fipspurchase: no mint url")
	}
	if len(ys) == 0 {
		return false, "", ErrNoProofs
	}
	// A duplicate in the request would make the one-answer-per-Y rule meaningless.
	asked := make(map[string]bool, len(ys))
	for _, y := range ys {
		if y == "" {
			return false, "", fmt.Errorf("%w: empty Y", ErrMintAnswer)
		}
		if asked[y] {
			return false, "", fmt.Errorf("%w: Y asked twice in the request", ErrMintAnswer)
		}
		asked[y] = true
	}

	body, err := json.Marshal(CheckStateRequest{Ys: ys})
	if err != nil {
		return false, "", fmt.Errorf("fipspurchase: marshal checkstate: %w", err)
	}
	status, raw, err := transport.PostCheckState(ctx, mintURL, body)
	if err != nil {
		return false, "", err
	}
	if status != http.StatusOK {
		return false, fmt.Sprintf("the mint answered %d", status), nil
	}
	var resp CheckStateResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return false, "", fmt.Errorf("%w: unreadable answer: %v", ErrMintAnswer, err)
	}

	answered := make(map[string]ProofState, len(ys))
	for _, st := range resp.States {
		if !asked[st.Y] {
			// An answer about a proof we did not ask about. Counting it would let a
			// mint pad a short reply with states we never requested.
			return false, "", fmt.Errorf("%w: answered about Y=%s, which was not asked about", ErrMintAnswer, st.Y)
		}
		if _, dup := answered[st.Y]; dup {
			return false, "", fmt.Errorf("%w: answered twice about Y=%s", ErrMintAnswer, st.Y)
		}
		answered[st.Y] = ProofState(st.State)
	}

	var pending, unspent int
	for y := range asked {
		state, ok := answered[y]
		if !ok {
			return false, fmt.Sprintf("the mint did not answer about %d of %d proofs", len(asked)-len(answered), len(asked)), nil
		}
		switch state {
		case StateSpent:
			// What we want.
		case StatePending:
			pending++
		case StateUnspent:
			unspent++
		default:
			return false, "", fmt.Errorf("%w: unknown state %q", ErrMintAnswer, state)
		}
	}
	if unspent > 0 {
		return false, fmt.Sprintf("%d of %d proofs are unspent: the exit did not redeem them", unspent, len(asked)), nil
	}
	if pending > 0 {
		return false, fmt.Sprintf("%d of %d proofs are pending: settlement is not decided yet", pending, len(asked)), nil
	}
	return true, "every proof is spent at the mint", nil
}

// PurchaseReceiptVerifier is a trusted integration boundary, not a receipt wire
// format. An implementation must authenticate a receipt from the selected exit
// and bind it to the exact durable intent/token identity, package and expected
// buyer. It must establish the token/proof binding too; caller-supplied Ys and
// CLI output (including Again and Key) are not authentication. No production
// adapter exists yet. False or an error must never authorize credit.
type PurchaseReceiptVerifier interface {
	VerifyPurchase(ctx context.Context, buyer string, req BootstrapRequest, result Result) (bool, error)
}

// MintSettlement requires BOTH complete spent-state evidence and authenticated
// purchase attribution. Buyer is the expected buyer from trusted configuration,
// never a value copied from the unauthenticated CLI response.
type MintSettlement struct {
	Transport       MintTransport
	ReceiptVerifier PurchaseReceiptVerifier
	Buyer           string
}

// Settled implements SettlementSource. It asks the mint about req.TokenYs at
// req.TokenMint. SPENT alone never authorizes settlement.
func (m MintSettlement) Settled(ctx context.Context, exitNpub string, req BootstrapRequest, result Result) (bool, error) {
	if exitNpub == "" {
		return false, fmt.Errorf("fipspurchase: settlement needs the exit that was paid")
	}
	if req.TokenMint == "" {
		return false, fmt.Errorf("fipspurchase: settlement needs the token's mint")
	}
	spent, why, err := VerifySpent(ctx, m.Transport, req.TokenMint, req.TokenYs)
	if err != nil {
		return false, err
	}
	if !spent {
		// The reason is not an error: an unspent proof is a definite answer, and the
		// caller must not grant access. It is surfaced so a human can read why.
		_ = why
		return false, nil
	}
	if m.ReceiptVerifier == nil || m.Buyer == "" {
		return false, fmt.Errorf("fipspurchase: authenticated purchase receipt verifier and expected buyer required")
	}
	if err := req.Intent.Validate(); err != nil {
		return false, err
	}
	if exitNpub != req.ExitNpub || exitNpub != req.Intent.ExitNpub ||
		req.Package != req.Intent.Package || req.TokenMint != req.Intent.MintURL {
		return false, fmt.Errorf("fipspurchase: purchase receipt binding disagrees with durable intent")
	}
	authorized, err := m.ReceiptVerifier.VerifyPurchase(ctx, m.Buyer, req, result)
	if err != nil {
		return false, err
	}
	return authorized, nil
}
