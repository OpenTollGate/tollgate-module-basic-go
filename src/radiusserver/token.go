// Cashu token compaction for the RADIUS credential field.
//
// ────────────────────────────────────────────────────────────────────────
// Attribution: derived from tollgate-auth by Amperstrand (MIT License,
// Copyright (c) 2025 Amperstrand), https://github.com/Amperstrand/tollgate-auth
//
// What is derived: the size analysis in docs/radius-token-size.md (a V4 token
// carrying NUT-12 DLEQ proofs is ~378 octets and cannot fit the 253-octet
// RADIUS attribute limit; dropping the DLEQ proofs brings a single-proof
// token to ~230 octets, because DLEQ is a client-side mint-honesty check and
// is not needed to check state or redeem), the 200/178 split convention for
// tokens that still do not fit, and the V4 token field layout in
// internal/cashu/token.go. The DLEQ removal itself mirrors cashu-ts'
// getEncodedToken(..., { removeDleq: true }).
//
// What is NOT derived: the CBOR codec (cbor.go) is written here, because this
// module has a zero-external-dependency constraint and tollgate-auth uses
// github.com/fxamacker/cbor. The compaction is implemented as a surgical key
// delete on the decoded tree rather than a re-typed struct so unknown future
// fields survive.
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
// Security note: this file parses but never redeems, and never logs a token.
// Mint allowlisting (the test-mint pattern) is the caller's job in the auth
// handler, not this layer's.
package radiusserver

import (
	"encoding/base64"
	"fmt"
	"math"
	"strings"
)

// Token string conventions (NUT-00).
const (
	// TokenV4Prefix marks a CBOR-encoded V4 token.
	TokenV4Prefix = "cashuB"
	// TokenV3Prefix marks the legacy JSON-encoded V3 token.
	TokenV3Prefix = "cashuA"

	// TokenSplitLen is the octet offset at which an over-long token is split
	// across User-Password (head) and User-Name (tail): a 378-octet DLEQ
	// token becomes 200 + 178. Derived from tollgate-auth's
	// docs/radius-token-size.md; EAP-TTLS implementations enforce the same
	// 253-octet per-attribute cap inside the tunnel, which is why splitting
	// exists at all.
	TokenSplitLen = 200

	// MaxTokenInputLen bounds what the decoder will look at. Tokens arriving
	// over RADIUS are at most two 253-octet attributes; the larger budget
	// covers operator-supplied tokens while keeping decode work bounded.
	MaxTokenInputLen = 1 << 16
)

// TokenSummary is what the auth handler needs to decide about a token
// without redeeming it. It deliberately contains no proof secrets.
type TokenSummary struct {
	Mint   string
	Unit   string
	Memo   string
	Amount uint64
	// Proofs counts the proofs across every keyset entry.
	Proofs int
	// HasDLEQ reports whether any proof still carries a NUT-12 DLEQ block.
	HasDLEQ bool
}

// FitsAttribute reports whether the token fits a single RADIUS attribute
// value (User-Password or User-Name), per RFC 2865's one-octet Length field.
func FitsAttribute(token string) bool {
	return len(token) <= MaxAttributeLen
}

// DecodeToken parses a V4 (cashuB) token and summarizes it. V3 (cashuA)
// tokens are refused with an explicit error: they are legacy JSON, and
// silently accepting a second envelope format here would widen the auth
// handler's input surface for no operational benefit.
func DecodeToken(token string) (*TokenSummary, error) {
	_, summary, err := parseToken(token)
	return summary, err
}

// CompactToken returns the same token with every NUT-12 DLEQ block removed,
// so a single-proof token fits one RADIUS attribute. The result is always
// re-encoded unpadded base64url with the cashuB prefix, which makes the
// function idempotent: compacting an already-compact token returns an equal
// string.
//
// Compaction cannot shrink the mint URL, the keyset IDs, or the proof
// secrets, so a token with a long mint URL may still exceed the limit; use
// FitsAttribute on the result, or SplitToken.
func CompactToken(token string) (string, error) {
	root, _, err := parseToken(token)
	if err != nil {
		return "", err
	}
	entries, _ := root.mapGet("t")
	for _, entry := range entries.array {
		proofs, ok := entry.mapGet("p")
		if !ok || proofs.major != cborMajorArray {
			continue
		}
		for _, proof := range proofs.array {
			proof.mapDelete("d")
		}
	}
	encoded := root.appendTo(make([]byte, 0, 512))
	return TokenV4Prefix + base64.RawURLEncoding.EncodeToString(encoded), nil
}

// SplitToken splits an over-long token into the User-Password head and the
// User-Name tail. Splitting a token that already fits is an error: a NAS that
// receives an unnecessary split would present a truncated credential.
func SplitToken(token string) (head, tail string, err error) {
	if FitsAttribute(token) {
		return "", "", fmt.Errorf("radius: token is %d octets and already fits a single attribute", len(token))
	}
	return token[:TokenSplitLen], token[TokenSplitLen:], nil
}

// JoinSplitToken reassembles what SplitToken produced. The head must be
// exactly TokenSplitLen octets and carry the V4 prefix; the tail must be
// non-empty base64url. Those checks are what distinguish a genuine split
// from an ordinary ~230-octet token sitting in the password field next to a
// base64url-looking username.
func JoinSplitToken(head, tail string) (string, error) {
	if len(head) != TokenSplitLen {
		return "", fmt.Errorf("radius: split head is %d octets, want exactly %d", len(head), TokenSplitLen)
	}
	if !strings.HasPrefix(head, TokenV4Prefix) {
		return "", fmt.Errorf("radius: split head does not carry the %s prefix", TokenV4Prefix)
	}
	if tail == "" || !isBase64URL(tail) {
		return "", fmt.Errorf("radius: split tail is not non-empty base64url")
	}
	return head + tail, nil
}

func isBase64URL(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '=':
		default:
			return false
		}
	}
	return true
}

// parseToken decodes the envelope and validates it well enough that a caller
// never acts on a token with no mint, no proofs, or no value.
func parseToken(token string) (*cborValue, *TokenSummary, error) {
	if len(token) == 0 {
		return nil, nil, fmt.Errorf("radius: empty token")
	}
	if len(token) > MaxTokenInputLen {
		return nil, nil, fmt.Errorf("radius: token is %d octets (maximum %d)", len(token), MaxTokenInputLen)
	}
	if strings.HasPrefix(token, TokenV3Prefix) {
		return nil, nil, fmt.Errorf("radius: legacy V3 (cashuA) tokens are not supported; present a V4 (cashuB) token")
	}
	if !strings.HasPrefix(token, TokenV4Prefix) {
		return nil, nil, fmt.Errorf("radius: not a Cashu token (missing %s prefix)", TokenV4Prefix)
	}
	// Both padded and unpadded base64url occur in the wild (cdk emits padded
	// tokens, cashu-ts unpadded), so normalize before decoding.
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(token[len(TokenV4Prefix):], "="))
	if err != nil {
		return nil, nil, fmt.Errorf("radius: token payload is not valid base64url: %w", err)
	}
	root, err := decodeCBOR(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("radius: token payload is not valid CBOR: %w", err)
	}
	summary, err := summarizeToken(root)
	if err != nil {
		return nil, nil, err
	}
	return root, summary, nil
}

func summarizeToken(root *cborValue) (*TokenSummary, error) {
	if root.major != cborMajorMap {
		return nil, fmt.Errorf("radius: token envelope is not a CBOR map")
	}
	mint, ok := root.mapGet("m")
	if !ok || mint.major != cborMajorText || mint.text == "" {
		return nil, fmt.Errorf("radius: token has no mint URL")
	}
	summary := &TokenSummary{Mint: mint.text}
	if unit, ok := root.mapGet("u"); ok && unit.major == cborMajorText {
		summary.Unit = unit.text
	}
	if memo, ok := root.mapGet("d"); ok && memo.major == cborMajorText {
		summary.Memo = memo.text
	}

	entries, ok := root.mapGet("t")
	if !ok || entries.major != cborMajorArray {
		return nil, fmt.Errorf("radius: token has no proof entry list")
	}
	for _, entry := range entries.array {
		proofs, ok := entry.mapGet("p")
		if !ok || proofs.major != cborMajorArray {
			continue
		}
		for _, proof := range proofs.array {
			amount, ok := proof.mapGet("a")
			if !ok || amount.major != cborMajorUint {
				return nil, fmt.Errorf("radius: proof has no unsigned amount")
			}
			if math.MaxUint64-summary.Amount < amount.uint {
				return nil, fmt.Errorf("radius: token amount overflows uint64")
			}
			summary.Amount += amount.uint
			summary.Proofs++
			if _, hasDLEQ := proof.mapGet("d"); hasDLEQ {
				summary.HasDLEQ = true
			}
		}
	}
	if summary.Proofs == 0 {
		return nil, fmt.Errorf("radius: token carries no proofs")
	}
	if summary.Amount == 0 {
		return nil, fmt.Errorf("radius: token has zero value")
	}
	return summary, nil
}
