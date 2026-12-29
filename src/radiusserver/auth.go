// RADIUS Access-Request handling: Cashu ecash presented as the credential.
//
// ────────────────────────────────────────────────────────────────────────
// Attribution: derived from tollgate-auth by Amperstrand (MIT License,
// Copyright (c) 2025 Amperstrand), https://github.com/Amperstrand/tollgate-auth
//
// What is derived: the credential-extraction order and split detection in
// internal/radiusauth/payment.go, the test-mint-only allowlist posture from
// internal/auth/auth.go (their #25: the pattern was once `.*`, which accepted
// every mint), and the reject-on-replay acceptance boundary.
//
// What is deliberately NOT copied: tollgate-auth's own session store, ledger
// and operator classes. Sessions here are granted exclusively through the
// merchant seam (Granter), which is the same code path a portal purchase
// takes — see docs/architecture/radius-ledger-seam-decision.md (plan item A1).
//
// # MIT License
//
// # Copyright (c) 2025 Amperstrand
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.
//
// The combined work is distributed under this repository's GPLv3 license.
// See NOTICE and docs/radius-attribution.md (plan item A0).
// ────────────────────────────────────────────────────────────────────────
//
// Security posture, in one place:
//   - Nothing here logs. Tokens and shared secrets must never reach a log
//     line; the only identifier that may be journaled is the token
//     fingerprint the caller supplies as GrantRequest.Reference.
//   - No cache-accept. A retransmitted request is redeemed again and the
//     wallet's spent-token rejection decides, exactly as the plan's security
//     notes require. Replay protection is NOT this layer's job.
//   - Mint validation is an allowlist that cannot be widened to match
//     everything; NewMintPolicy refuses a pattern that would.
//   - This package never touches the valve/firewall. Gates open only inside
//     the merchant grant seam.
package radiusserver

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ErrTokenSpent is the redemption outcome for a token that was already used.
// The wallet is the source of truth for it; the handler maps it to a plain
// Access-Reject rather than an error so a replay never looks like a fault.
var ErrTokenSpent = errors.New("radius: token already spent")

// Redeemer is the tollwallet Receive seam, narrowed to what auth needs.
type Redeemer interface {
	// Receive redeems token and returns the amount in the token's own unit.
	// It returns ErrTokenSpent for an already-redeemed token.
	Receive(token string) (uint64, error)
}

// GrantRequest is everything the merchant seam needs to turn a redeemed
// token into a session. Reference is a fingerprint for the owed-grant
// journal, never the token itself.
type GrantRequest struct {
	MAC       string
	MintURL   string
	Unit      string
	Amount    uint64
	Reference string
}

// GrantResult reports the granted session's horizon. Metric is the merchant's
// configured metric ("milliseconds" or "bytes"); PaidThroughUnix is the
// session's paid-through watermark, NOT the raw allotment, so top-ups and the
// NAS's re-authorization clock agree on one instant.
type GrantResult struct {
	Metric          string
	PaidThroughUnix int64
}

// Granter is the merchant session-grant seam (Merchant.GrantRadiusCredit).
// A failed grant after a successful redemption is journaled as an owed grant
// by the implementation, not by this package.
type Granter interface {
	GrantRadiusCredit(req GrantRequest) (GrantResult, error)
}

// Authenticator answers PAP Access-Requests. Every dependency is an
// interface, so the whole decision path is testable without a wallet, a
// firewall, or a network.
type Authenticator struct {
	Redeemer Redeemer
	Granter  Granter
	Mints    *MintPolicy
	// Now supplies the clock for Session-Timeout. Nil means time.Now.
	Now func() time.Time
	// Fingerprint maps a token to the reference the owed-grant journal keys
	// on. Production wiring injects utils.TokenFingerprint (a salted HMAC);
	// it is injected rather than called directly so this package performs no
	// file I/O. Nil records no reference, which the merchant logs loudly as
	// an unreconcilable payment instead of dropping silently.
	Fingerprint func(token string) string
}

// DefaultTestMintPattern is the reference allowlist: the two public test
// mints. It is the default precisely because it matches almost nothing.
const DefaultTestMintPattern = `^https://testnut\.cashu\.(space|exchange)/?$`

// mintWideningProbe is a mint no test-only policy may accept. If a candidate
// pattern matches it, the pattern has been widened beyond the test-mint
// posture and is refused instead of being compiled into the server.
const mintWideningProbe = "https://mint.example.com/"

// MintPolicy decides which mints' tokens may be redeemed.
type MintPolicy struct {
	pattern *regexp.Regexp
}

// NewMintPolicy compiles an allowlist pattern. An empty pattern selects
// DefaultTestMintPattern. An invalid pattern, or one that would also accept a
// non-test mint, is an error: a misconfigured allowlist must stop the server
// from starting, never silently open redemption to arbitrary mints.
func NewMintPolicy(pattern string) (*MintPolicy, error) {
	if pattern == "" {
		pattern = DefaultTestMintPattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("radius: invalid mint pattern: %w", err)
	}
	if re.MatchString(mintWideningProbe) {
		return nil, fmt.Errorf("radius: mint pattern %q accepts non-test mints; refusing to widen redemption beyond the test-mint allowlist", pattern)
	}
	return &MintPolicy{pattern: re}, nil
}

// Allow reports whether a token from mintURL may be redeemed. It fails
// closed: a nil policy, an unparseable URL, a non-HTTP(S) scheme, and a
// private or local address literal are all refusals.
func (p *MintPolicy) Allow(mintURL string) bool {
	if p == nil || p.pattern == nil {
		return false
	}
	u, err := url.Parse(mintURL)
	if err != nil {
		return false
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return false
	}
	if isLocalMintHost(u.Hostname()) {
		return false
	}
	return p.pattern.MatchString(mintURL)
}

// isLocalMintHost blocks the SSRF targets that matter before any DNS lookup:
// address literals in private/loopback/link-local/unspecified space, and the
// obvious local hostnames. Hostname resolution happens in the wallet's dial
// path, not in this pure layer.
func isLocalMintHost(host string) bool {
	if host == "" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsUnspecified()
	}
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	return lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal")
}

// NormalizeMAC converts a Calling-Station-Id to the canonical
// "aa:bb:cc:dd:ee:ff" form the session ledger keys on. Colons, dashes, dots
// and bare hex are accepted; anything else — including path separators and
// whitespace — is rejected so the value can never become a filename or a log
// injection.
func NormalizeMAC(stationID string) (string, bool) {
	var hexDigits []byte
	for i := 0; i < len(stationID); i++ {
		c := stationID[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
			hexDigits = append(hexDigits, c)
		case c >= 'A' && c <= 'F':
			hexDigits = append(hexDigits, c+('a'-'A'))
		case c == ':' || c == '-' || c == '.':
		default:
			return "", false
		}
	}
	if len(hexDigits) != 12 {
		return "", false
	}
	return fmt.Sprintf("%s:%s:%s:%s:%s:%s",
		hexDigits[0:2], hexDigits[2:4], hexDigits[4:6],
		hexDigits[6:8], hexDigits[8:10], hexDigits[10:12]), true
}

// ExtractToken finds the Cashu credential in the PAP fields. Order mirrors
// the reference implementation: a whole token in User-Name, then a whole
// token in User-Password, then the 200/178 split reassembly. The split is
// only attempted when the password is exactly TokenSplitLen octets, so an
// ordinary compact token beside a base64url-looking username is never
// misread as a fragment.
func ExtractToken(username, password string) (string, error) {
	if strings.HasPrefix(username, TokenV4Prefix) {
		return username, nil
	}
	if strings.HasPrefix(password, TokenV4Prefix) && len(password) != TokenSplitLen {
		return password, nil
	}
	if len(password) == TokenSplitLen && strings.HasPrefix(password, TokenV4Prefix) {
		return JoinSplitToken(password, username)
	}
	return "", fmt.Errorf("radius: no Cashu token in the PAP credential fields")
}

// HandleAccessRequest answers one Access-Request with a signed
// Access-Accept or Access-Reject. secret is the per-NAS shared secret the
// listener resolved; the request's User-Password is revealed with it and the
// response is signed with it.
//
// A malformed or unauthenticatable request yields Access-Reject, never an
// error: from the NAS's point of view both mean "this device does not get
// on". Errors are reserved for a misconfigured server (nil request, missing
// dependency, wrong code), which the listener should log and drop.
func (a *Authenticator) HandleAccessRequest(req *Packet, secret []byte) (*Packet, error) {
	if req == nil {
		return nil, fmt.Errorf("radius: nil Access-Request")
	}
	if req.Code != CodeAccessRequest {
		return nil, fmt.Errorf("radius: HandleAccessRequest called for code %d", req.Code)
	}
	if a.Redeemer == nil || a.Granter == nil {
		return nil, fmt.Errorf("radius: authenticator is not wired (redeemer and granter are required)")
	}

	reject := func(reason string) (*Packet, error) {
		return a.respond(req, CodeAccessReject, secret, reason, nil)
	}

	hidden, ok := req.Attribute(AttrUserPassword)
	if !ok {
		return reject("missing User-Password")
	}
	// The request authenticator is the PAP hiding key, so a packet that
	// fails verification cannot reveal a usable password anyway.
	password, err := RevealUserPassword(secret, req.Authenticator, hidden)
	if err != nil {
		return reject("undecodable User-Password")
	}
	username, _ := req.StringAttribute(AttrUserName)

	stationID, ok := req.StringAttribute(AttrCallingStationID)
	if !ok {
		return reject("missing Calling-Station-Id")
	}
	mac, ok := NormalizeMAC(stationID)
	if !ok {
		return reject("invalid Calling-Station-Id")
	}

	token, err := ExtractToken(username, string(password))
	if err != nil {
		return reject("no Cashu credential presented")
	}
	summary, err := DecodeToken(token)
	if err != nil {
		return reject("unusable Cashu credential")
	}
	if !a.Mints.Allow(summary.Mint) {
		return reject("mint not accepted")
	}

	amount, err := a.Redeemer.Receive(token)
	if err != nil {
		// A replay and a transient redemption failure are both a Reject; the
		// difference is only interesting to the operator's logs, and this
		// layer does not log. Money has not moved, so no owed grant exists.
		return reject("redemption refused")
	}
	if amount == 0 {
		return reject("zero-value redemption")
	}

	grant, err := a.Granter.GrantRadiusCredit(GrantRequest{
		MAC:       mac,
		MintURL:   summary.Mint,
		Unit:      summary.Unit,
		Amount:    amount,
		Reference: a.fingerprint(token),
	})
	if err != nil {
		// The token IS redeemed at this point. The granter has already
		// journaled the owed grant; answering Accept here would tell the NAS
		// to let a device onto a session that does not exist.
		return reject("session grant failed")
	}

	return a.respond(req, CodeAccessAccept, secret, "", &grant)
}

// fingerprint is nil-safe: an unwired fingerprint means "no reference", which
// is a supported (if undesirable) state, not a panic.
func (a *Authenticator) fingerprint(token string) string {
	if a.Fingerprint == nil {
		return ""
	}
	return a.Fingerprint(token)
}

// respond builds and signs the reply. For an Accept on a time-metered
// session, Session-Timeout is the remaining paid-through horizon in seconds,
// clamped at zero; a byte-metered session has no time horizon to advertise,
// so the attribute is omitted and the NAS keeps the session until accounting
// says otherwise.
func (a *Authenticator) respond(req *Packet, code byte, secret []byte, replyMessage string, grant *GrantResult) (*Packet, error) {
	resp := &Packet{Code: code, Identifier: req.Identifier}
	if replyMessage != "" {
		resp.SetString(AttrReplyMessage, replyMessage)
	}
	if grant != nil && grant.Metric == "milliseconds" {
		now := time.Now()
		if a.Now != nil {
			now = a.Now()
		}
		remaining := grant.PaidThroughUnix - now.Unix()
		if remaining < 0 {
			remaining = 0
		}
		resp.SetUint32(AttrSessionTimeout, uint32(remaining))
	}
	if err := resp.SignResponse(req.Authenticator, secret); err != nil {
		return nil, err
	}
	return resp, nil
}
