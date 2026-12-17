package fipspurchase

// Turning a token's proof secrets into the Y values a NUT-07 query asks about.
//
// This lives here rather than in the caller because the binding it creates is the
// point: the Y values asked about MUST come from the token whose purchase is being
// reconciled. A caller that derived them from something else would be asking the mint
// about proofs nobody paid with, and "every proof is spent" would then be a true answer
// to the wrong question.
//
// The derivation is the one the Cashu protocol specifies (NUT-00): SHA-256 over the
// domain separator and the secret, then a counter is appended until the hash parses as
// a point on secp256k1. It is pure Go (decred/dcrec), so the cgo-free build is unaffected.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

// hashToCurveDomainSeparator is NUT-00's separator. Its exact value is part of the
// protocol; changing it would produce Y values no mint recognises.
const hashToCurveDomainSeparator = "Secp256k1_HashToCurve_Cashu_"

// ErrTokenProofs is returned when a token carries nothing to derive from.
var ErrTokenProofs = fmt.Errorf("fipspurchase: token carries no proof secrets")

// YsForProofSecrets derives the NUT-07 Y values for a token's proof secrets, in the
// order the secrets were given.
//
// Duplicate secrets are refused rather than de-duplicated: two identical secrets in one
// token is a malformed token, and silently collapsing them would make the "one answer
// per Y" rule meaningless later.
func YsForProofSecrets(secrets []string) ([]string, error) {
	if len(secrets) == 0 {
		return nil, ErrTokenProofs
	}
	ys := make([]string, 0, len(secrets))
	seen := make(map[string]bool, len(secrets))
	for i, secret := range secrets {
		if secret == "" {
			return nil, fmt.Errorf("%w: proof %d has an empty secret", ErrTokenProofs, i)
		}
		if seen[secret] {
			return nil, fmt.Errorf("%w: proof %d repeats an earlier secret", ErrTokenProofs, i)
		}
		seen[secret] = true
		point, err := hashToCurve([]byte(secret))
		if err != nil {
			return nil, fmt.Errorf("fipspurchase: proof %d: %w", i, err)
		}
		ys = append(ys, hex.EncodeToString(point.SerializeCompressed()))
	}
	return ys, nil
}

// hashToCurve implements NUT-00's hash-to-curve for secp256k1.
//
// Y = PublicKey('02' || SHA256(SHA256(DOMAIN_SEPARATOR || x) || counter_le)), retried
// with an incrementing counter until the hash is a valid compressed point. Roughly half
// of hashes are, so this terminates almost immediately; the bound exists so it cannot
// spin forever on a corrupt secret.
func hashToCurve(message []byte) (*secp256k1.PublicKey, error) {
	preimage := sha256.Sum256(append([]byte(hashToCurveDomainSeparator), message...))
	for counter := uint32(0); counter < 1<<16; counter++ {
		var c [4]byte
		binary.LittleEndian.PutUint32(c[:], counter)
		hash := sha256.Sum256(append(preimage[:], c[:]...))
		candidate := append([]byte{0x02}, hash[:]...)
		point, err := secp256k1.ParsePubKey(candidate)
		if err != nil {
			continue
		}
		if point.IsOnCurve() {
			return point, nil
		}
	}
	return nil, fmt.Errorf("fipspurchase: hash-to-curve produced no point (corrupt secret)")
}
