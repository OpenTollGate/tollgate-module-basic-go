// Package seller implements the TollGate side of TIP-11: the period's RSA
// token keys, the certificate that names them, and the blind signatures a
// purchase gets. The read side is package exitproto.
package seller

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/cloudflare/circl/blindsign/blindrsa"
)

var (
	oidRSASSAPSS = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 10}
	oidSHA384    = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 2}
	oidMGF1      = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 8}
)

// Key is one token key of a period.
type Key struct {
	Sat  uint64
	DER  []byte
	Priv *rsa.PrivateKey
}

// KeyID is the key's id, the SHA-256 of its DER.
func (k *Key) KeyID() [32]byte { return exitproto.KeyID(k.DER) }

// KeySet is a period's five keys, in denomination order.
type KeySet struct {
	Period uint64
	Keys   []*Key
}

// GenerateKeySet makes a new 2048-bit key for each denomination. RSA key
// generation is expensive; the caller runs it off the payment path and keeps
// the result.
func GenerateKeySet(period uint64) (*KeySet, error) {
	set := &KeySet{Period: period}
	for _, sat := range exitproto.Denominations {
		priv, err := rsa.GenerateKey(rand.Reader, exitproto.KeyBits)
		if err != nil {
			return nil, fmt.Errorf("seller: generate %d sat key: %w", sat, err)
		}
		der, err := EncodeSPKI(&priv.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("seller: encode %d sat key: %w", sat, err)
		}
		// The encoder must agree with the reader the buyers use.
		if _, err := exitproto.ParseKey(der, sat); err != nil {
			return nil, fmt.Errorf("seller: generated %d sat key is not readable: %w", sat, err)
		}
		set.Keys = append(set.Keys, &Key{Sat: sat, DER: der, Priv: priv})
	}
	return set, nil
}

// KeySetID is the SHA-256 of the five key ids, in hex.
func (s *KeySet) KeySetID() string {
	keys := make([]*exitproto.Key, 0, len(s.Keys))
	for _, k := range s.Keys {
		keys = append(keys, &exitproto.Key{Sat: k.Sat, DER: k.DER, ID: k.KeyID()})
	}
	return exitproto.KeySetID(keys)
}

// CertificateTags returns the kind-30078 certificate tags for the key set. The
// caller sets created_at to Made(period), signs the event with the merchant
// key, and publishes it.
func (s *KeySet) CertificateTags() [][]string {
	tags := [][]string{
		{"d", fmt.Sprintf("%s:%d:%s", exitproto.TTag, s.Period, s.KeySetID())},
		{"t", exitproto.TTag},
		{"period", fmt.Sprintf("%d", s.Period)},
	}
	for _, key := range s.Keys {
		tags = append(tags, []string{"key", fmt.Sprintf("%d", key.Sat), base64.StdEncoding.EncodeToString(key.DER)})
	}
	return tags
}

// KeyForID returns the key with the given id, if this set has it.
func (s *KeySet) KeyForID(id [32]byte) *Key {
	for _, key := range s.Keys {
		if key.KeyID() == id {
			return key
		}
	}
	return nil
}

// SignBlinded signs one blinded message with the key for keyID. The result is
// the blind signature the buyer unblinds into its token.
func (s *KeySet) SignBlinded(keyID [32]byte, blinded []byte) ([]byte, error) {
	key := s.KeyForID(keyID)
	if key == nil {
		return nil, fmt.Errorf("seller: no key %x in period %d", keyID, s.Period)
	}
	if len(blinded) != exitproto.Size {
		return nil, fmt.Errorf("seller: blinded message is %d bytes, want %d", len(blinded), exitproto.Size)
	}
	signature, err := blindrsa.NewSigner(key.Priv).BlindSign(blinded)
	if err != nil {
		return nil, fmt.Errorf("seller: blind sign: %w", err)
	}
	return signature, nil
}

// EncodeSPKI writes a public key as RFC 9578 writes a token key: a
// SubjectPublicKeyInfo with id-RSASSA-PSS and SHA-384 parameters.
func EncodeSPKI(pub *rsa.PublicKey) ([]byte, error) {
	hashSeq, err := asn1.Marshal(struct {
		Algorithm asn1.ObjectIdentifier
	}{oidSHA384})
	if err != nil {
		return nil, err
	}
	hashAlg, err := asn1.Marshal(struct {
		Algorithm asn1.ObjectIdentifier
	}{oidMGF1})
	if err != nil {
		return nil, err
	}
	mgfParams, err := asn1.Marshal(struct {
		Algorithm asn1.ObjectIdentifier
	}{oidSHA384})
	if err != nil {
		return nil, err
	}
	// MGF1 AlgorithmIdentifier: { mgf1, { sha384 } }
	mgfAlg, err := asn1.Marshal(struct {
		Algorithm  asn1.ObjectIdentifier
		Parameters asn1.RawValue
	}{oidMGF1, asn1.RawValue{FullBytes: mgfParams}})
	if err != nil {
		return nil, err
	}
	_ = hashAlg

	pss, err := asn1.Marshal(struct {
		Hash asn1.RawValue
		MGF  asn1.RawValue
		Salt asn1.RawValue
	}{
		Hash: explicit(0, hashSeq),
		MGF:  explicit(1, mgfAlg),
		Salt: explicit(2, mustMarshal(48)),
	})
	if err != nil {
		return nil, err
	}
	algID, err := asn1.Marshal(struct {
		Algorithm  asn1.ObjectIdentifier
		Parameters asn1.RawValue
	}{oidRSASSAPSS, asn1.RawValue{FullBytes: pss}})
	if err != nil {
		return nil, err
	}
	rsaPub, err := asn1.Marshal(struct {
		N *big.Int
		E int
	}{pub.N, pub.E})
	if err != nil {
		return nil, err
	}
	return asn1.Marshal(struct {
		Algorithm asn1.RawValue
		PublicKey asn1.BitString
	}{
		Algorithm: asn1.RawValue{FullBytes: algID},
		PublicKey: asn1.BitString{Bytes: rsaPub, BitLength: len(rsaPub) * 8},
	})
}

func explicit(tag int, inner []byte) asn1.RawValue {
	return asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: tag, IsCompound: true, Bytes: inner}
}

func mustMarshal(v any) []byte {
	b, err := asn1.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// KeyIDHex is a key id in the form the wire uses.
func KeyIDHex(id [32]byte) string { return hex.EncodeToString(id[:]) }
