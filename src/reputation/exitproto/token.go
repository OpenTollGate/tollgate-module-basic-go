// Package exitproto reads the fips-exit reputation prologue: token keys,
// certificates, buyers' reports, and OpenTimestamps proofs. It is held to the
// vectors in fr34aky/fips-exit (see testdata/PROVENANCE.md).
package exitproto

import (
	"bytes"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"

	"github.com/cloudflare/circl/blindsign/blindrsa"
)

// Denominations are the amounts a token key exists for, in sat, in the order
// a key set and a certificate list them.
var Denominations = []uint64{1, 10, 100, 1000, 10000}

const (
	// MaxTokens is the most one purchase, channel step, or report carries.
	MaxTokens = 50
	// KeyBits is a token key's size.
	KeyBits = 2048
	// Size is a blinded message, blind signature, and token's size in bytes.
	Size = KeyBits / 8
	// Period is 30 days in seconds; period n begins at n*Period.
	Period = 2_592_000
	// Ahead is how long before a period its keys are made and its
	// certificate dated.
	Ahead = 7 * 86_400
	// TTag is the certificate's t tag and the beginning of its d tag.
	TTag = "fips-exit-tokens"
	// None is the key set of a period without keys.
	None = "none"
)

// MessagePrefix is what a token's message begins with.
var MessagePrefix = []byte("fips-exit-token-v1")

// MessageLen is a token message's length: 18 + 32 + 32 + 32.
const MessageLen = 114

var (
	oidRSASSAPSS = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 10}
	oidSHA384    = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 2}
	oidMGF1      = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 8}
)

// Key is one token key, as a certificate carries it.
type Key struct {
	Sat    uint64
	DER    []byte
	ID     [32]byte
	Public *rsa.PublicKey
}

// PeriodOf is the period a unix time is in.
func PeriodOf(unix uint64) uint64 { return unix / Period }

// Begins is when a period begins.
func Begins(period uint64) uint64 { return period * Period }

// Made is when a period's keys are made and its certificate dated.
func Made(period uint64) uint64 {
	if period == 0 {
		return 0
	}
	return Begins(period) - Ahead
}

// Message is what a token signs: the exit's key, the report key, and one
// nonce, each 32 bytes.
func Message(exit, report, nonce [32]byte) []byte {
	message := make([]byte, MessageLen)
	copy(message[:18], MessagePrefix)
	copy(message[18:50], exit[:])
	copy(message[50:82], report[:])
	copy(message[82:], nonce[:])
	return message
}

// Split returns the denominations that sum to sat, as few as possible, from
// 10000 down, capped at MaxTokens.
func Split(sat uint64) []uint64 {
	left := sat
	tokens := make([]uint64, 0, MaxTokens)
	for i := len(Denominations) - 1; i >= 0; i-- {
		d := Denominations[i]
		for left >= d && len(tokens) < MaxTokens {
			tokens = append(tokens, d)
			left -= d
		}
	}
	return tokens
}

// KeyID is the SHA-256 of a key's DER.
func KeyID(der []byte) [32]byte { return sha256.Sum256(der) }

// KeySetID is the SHA-256 of the five key ids in denomination order, in hex;
// None where there are no keys.
func KeySetID(keys []*Key) string {
	if len(keys) == 0 {
		return None
	}
	h := sha256.New()
	for _, key := range keys {
		id := key.ID
		h.Write(id[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ParseKey reads a token key from its SubjectPublicKeyInfo. It accepts only a
// 2048-bit RSASSA-PSS key with SHA-384, MGF1-SHA-384, a 48-byte salt, and
// exponent 65537, one way of writing a key so that the key has one id.
func ParseKey(der []byte, sat uint64) (*Key, error) {
	var spki struct {
		Algorithm pkix.AlgorithmIdentifier
		PublicKey asn1.BitString
	}
	if rest, err := asn1.Unmarshal(der, &spki); err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("token key: not a SubjectPublicKeyInfo")
	}
	if !spki.Algorithm.Algorithm.Equal(oidRSASSAPSS) {
		return nil, fmt.Errorf("token key: algorithm is not id-RSASSA-PSS")
	}
	var params struct {
		Hash    asn1.RawValue `asn1:"optional,explicit,tag:0"`
		MGF     asn1.RawValue `asn1:"optional,explicit,tag:1"`
		Salt    int           `asn1:"optional,explicit,tag:2,default:20"`
		Trailer int           `asn1:"optional,explicit,tag:3,default:1"`
	}
	if rest, err := asn1.Unmarshal(spki.Algorithm.Parameters.FullBytes, &params); err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("token key: unreadable RSASSA-PSS parameters")
	}
	var hashAlgorithm struct {
		Algorithm asn1.ObjectIdentifier
	}
	if rest, err := asn1.Unmarshal(params.Hash.Bytes, &hashAlgorithm); err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("token key: no hash algorithm")
	}
	if !hashAlgorithm.Algorithm.Equal(oidSHA384) {
		return nil, fmt.Errorf("token key: hash is not SHA-384")
	}
	if params.Salt != 48 {
		return nil, fmt.Errorf("token key: salt is %d bytes, want 48", params.Salt)
	}
	if !bytes.Contains(params.MGF.FullBytes, []byte{0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x08}) ||
		!bytes.Contains(params.MGF.FullBytes, []byte{0x60, 0x86, 0x48, 0x01, 0x65, 0x03, 0x04, 0x02, 0x02}) {
		return nil, fmt.Errorf("token key: mask generation is not MGF1-SHA-384")
	}

	var pub struct {
		N *big.Int
		E int
	}
	if rest, err := asn1.Unmarshal(spki.PublicKey.Bytes, &pub); err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("token key: unreadable RSA public key")
	}
	if pub.N == nil || pub.N.BitLen() != KeyBits || pub.N.Bit(0) != 1 {
		return nil, fmt.Errorf("token key: modulus is not a 2048-bit odd number")
	}
	if pub.E != 65537 {
		return nil, fmt.Errorf("token key: exponent is %d, want 65537", pub.E)
	}
	return &Key{
		Sat:    sat,
		DER:    append([]byte(nil), der...),
		ID:     KeyID(der),
		Public: &rsa.PublicKey{N: pub.N, E: pub.E},
	}, nil
}

// Token is a token as a report shows it: the key that signed it, its nonce,
// and the signature.
type Token struct {
	Key       [32]byte
	Nonce     [32]byte
	Signature []byte
}

// ParseToken reads a report's token tag fields strictly.
func ParseToken(keyHex, nonceHex, signatureBase64 string) (Token, error) {
	key, err := hex32(keyHex)
	if err != nil {
		return Token{}, fmt.Errorf("token key: %w", err)
	}
	nonce, err := hex32(nonceHex)
	if err != nil {
		return Token{}, fmt.Errorf("token nonce: %w", err)
	}
	signature, err := fromBase64(signatureBase64)
	if err != nil {
		return Token{}, fmt.Errorf("token signature: %w", err)
	}
	if len(signature) != Size {
		return Token{}, fmt.Errorf("token signature is %d bytes, want %d", len(signature), Size)
	}
	return Token{Key: key, Nonce: nonce, Signature: signature}, nil
}

// VerifyToken reports whether token is key's signature of the message for
// this exit and report key.
func VerifyToken(exit, report [32]byte, key *Key, token Token) bool {
	return VerifyMessage(key, Message(exit, report, token.Nonce), token.Signature)
}

// VerifyMessage reports whether signature is key's RSABSSA-SHA384-PSS-
// Deterministic signature of message.
func VerifyMessage(key *Key, message, signature []byte) bool {
	if key == nil || len(signature) != Size {
		return false
	}
	verifier, err := blindrsa.NewVerifier(blindrsa.SHA384PSSDeterministic, key.Public)
	if err != nil {
		return false
	}
	return verifier.Verify(message, signature) == nil
}

// parseNumber reads a decimal tag value strictly: digits only, no leading
// zero, at most maxLen digits. The Rust reader refuses "0100" and the wire
// has one spelling.
func parseNumber(s string, maxLen int) (uint64, error) {
	if len(s) == 0 || len(s) > maxLen || (len(s) > 1 && s[0] == '0') {
		return 0, fmt.Errorf("not a decimal number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("not a decimal number")
		}
	}
	var v uint64
	for i := 0; i < len(s); i++ {
		v = v*10 + uint64(s[i]-'0')
	}
	return v, nil
}

func hex32(s string) ([32]byte, error) {
	var out [32]byte
	if len(s) != 64 || s != toLowerHex(s) {
		return out, fmt.Errorf("want 64 lowercase hex digits")
	}
	raw, err := hex.DecodeString(s)
	if err != nil {
		return out, err
	}
	copy(out[:], raw)
	return out, nil
}

func toLowerHex(s string) string {
	out := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'F' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return string(out)
}

func fromBase64(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	if base64.StdEncoding.EncodeToString(raw) != s {
		return nil, fmt.Errorf("not the one base64 spelling")
	}
	return raw, nil
}

func b64(bytes []byte) string { return base64.StdEncoding.EncodeToString(bytes) }
