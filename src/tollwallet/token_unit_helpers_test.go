package tollwallet

import (
	"encoding/base64"
	"encoding/hex"
	"testing"

	"github.com/OpenTollGate/gonuts-tollgate/cashu"
	"github.com/fxamacker/cbor/v2"
)

// mustEncodeV4Token builds a real v4 token through the library constructor, so
// the satoshi case exercises the same encoder the module uses in production.
func mustEncodeV4Token(t *testing.T, mint string, unit cashu.Unit, amount uint64) cashu.Token {
	t.Helper()
	proofs := cashu.Proofs{{
		Amount: amount,
		Id:     "00ad268c4d1f5826",
		Secret: "test-secret",
		C:      "02" + hex.EncodeToString(make([]byte, 32)),
	}}
	tok, err := cashu.NewTokenV4(proofs, mint, unit, false)
	if err != nil {
		t.Fatalf("NewTokenV4: %v", err)
	}
	return tok
}

// encodeV4TokenWithRawUnit writes a v4 token carrying an arbitrary unit
// string.
//
// cashu.NewTokenV4 refuses any unit but Sat, so a hashpool token cannot be
// produced through it. The wire format has no such restriction — TokenV4.Unit
// is a plain string — so this marshals the same structure directly. That is
// also precisely how such a token reaches the module in production: as bytes
// from a customer's wallet, never through our constructor.
func encodeV4TokenWithRawUnit(t *testing.T, mint, unit string, amount uint64) string {
	t.Helper()
	keysetID, err := hex.DecodeString("00ad268c4d1f5826")
	if err != nil {
		t.Fatalf("keyset id: %v", err)
	}
	c, err := hex.DecodeString("02" + hex.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatalf("C: %v", err)
	}
	token := cashu.TokenV4{
		TokenProofs: []cashu.TokenV4Proof{{
			Id: keysetID,
			Proofs: []cashu.ProofV4{{
				Amount: amount,
				Secret: "test-secret",
				C:      c,
			}},
		}},
		MintURL: mint,
		Unit:    unit,
	}
	raw, err := cbor.Marshal(token)
	if err != nil {
		t.Fatalf("cbor.Marshal: %v", err)
	}
	return "cashuB" + base64.URLEncoding.EncodeToString(raw)
}

// encodeV3TokenWithUnit writes a v3 token carrying an arbitrary unit string.
// v3 is JSON, so the unit is just a field; the legacy path is what the ESP32
// firmware reads, which is why it is pinned separately.
func encodeV3TokenWithUnit(t *testing.T, mint, unit string, amount uint64) string {
	t.Helper()
	token := cashu.TokenV3{
		Token: []cashu.TokenV3Proof{{
			Mint: mint,
			Proofs: cashu.Proofs{{
				Amount: amount,
				Id:     "00ad268c4d1f5826",
				Secret: "test-secret",
				C:      "02" + hex.EncodeToString(make([]byte, 32)),
			}},
		}},
		Unit: unit,
	}
	return mustSerializeV3(t, token)
}

func mustSerializeV3(t *testing.T, token cashu.TokenV3) string {
	t.Helper()
	s, err := token.Serialize()
	if err != nil {
		t.Fatalf("TokenV3.Serialize: %v", err)
	}
	return s
}
