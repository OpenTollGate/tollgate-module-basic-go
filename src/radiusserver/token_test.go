package radiusserver

import (
	"encoding/base64"
	"strings"
	"testing"
)

// Real tokens produced by CDK (not by this package's encoder), taken from
// tollgate-auth's integration tests. Decoding these is the interop anchor:
// a self-built fixture would only prove the codec agrees with itself.
const (
	cdkV4SingleProof = "cashuBpGF0gaJhaUgArSaMTR9YJmFwgaNhYQFhc3hAOWE2ZGJiODQ3YmQyMzJiYTc2ZGIwZGYxOTcyMTZiMjlkM2I4Y2MxNDU1M2NkMjc4MjdmYzFjYzk0MmZlZGI0ZWFjWCEDhhhUP_trhpXfStS6vN6So0qWvc2X3O4NfM-Y1HISZ5JhZGlUaGFuayB5b3VhbXVodHRwOi8vbG9jYWxob3N0OjMzMzhhdWNzYXQ="
	cdkV4MultiKeyset = "cashuBo2F0gqJhaUgA_9SLj17PgGFwgaNhYQFhc3hAYWNjMTI0MzVlN2I4NDg0YzNjZjE4NTAxNDkyMThhZjkwZjcxNmE1MmJmNGE1ZWQzNDdlNDhlY2MxM2Y3NzM4OGFjWCECRFODGd5IXVW-07KaZCvuWHk3WrnnpiDhHki6SCQh88-iYWlIAK0mjE0fWCZhcIKjYWECYXN4QDEzMjNkM2Q0NzA3YTU4YWQyZTIzYWRhNGU5ZjFmNDlmNWE1YjRhYzdiNzA4ZWIwZDYxZjczOGY0ODMwN2U4ZWVhY1ghAjRWqhENhLSsdHrr2Cw7AFrKUL9Ffr1XN6RBT6w659lNo2FhAWFzeEA1NmJjYmNiYjdjYzY0MDZiM2ZhNWQ1N2QyMTc0ZjRlZmY4YjQ0MDJiMTc2OTI2ZDNhNTdkM2MzZGNiYjU5ZDU3YWNYIQJzEpxXGeWZN5qXSmJjY8MzxWyvwObQGr5G1YCCgHicY2FtdWh0dHA6Ly9sb2NhbGhvc3Q6MzMzOGF1Y3NhdA=="
)

// cdk-like fixture with the 31-octet mint URL the reference size analysis uses.
const referenceMint = "https://testnut.cashu.exchange"

func TestDecodeRealCDKToken(t *testing.T) {
	s, err := DecodeToken(cdkV4SingleProof)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	if s.Mint != "http://localhost:3338" || s.Unit != "sat" || s.Memo != "Thank you" {
		t.Fatalf("envelope mismatch: %+v", s)
	}
	if s.Amount != 1 || s.Proofs != 1 || s.HasDLEQ {
		t.Fatalf("proof summary mismatch: %+v", s)
	}
}

func TestDecodeRealCDKMultiKeysetToken(t *testing.T) {
	s, err := DecodeToken(cdkV4MultiKeyset)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	// Two keyset entries, three proofs: 1 + 1 + 2 sats.
	if s.Amount != 4 || s.Proofs != 3 {
		t.Fatalf("amount/proofs = %d/%d, want 4/3", s.Amount, s.Proofs)
	}
	if s.Mint != "http://localhost:3338" || s.Unit != "sat" || s.Memo != "" {
		t.Fatalf("envelope mismatch: %+v", s)
	}
}

// TestReencodeMatchesCDKBytes is the strongest offline interop check: a token
// with nothing to strip must re-encode to exactly the octets CDK produced.
func TestReencodeMatchesCDKBytes(t *testing.T) {
	compacted, err := CompactToken(cdkV4SingleProof)
	if err != nil {
		t.Fatalf("CompactToken: %v", err)
	}
	original, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(cdkV4SingleProof[6:], "="))
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	reencoded, err := base64.RawURLEncoding.DecodeString(compacted[6:])
	if err != nil {
		t.Fatalf("decode compacted: %v", err)
	}
	if string(original) != string(reencoded) {
		t.Fatal("re-encoded CBOR differs from CDK's own encoding")
	}
}

func TestCompactRemovesDLEQAndFitsAttribute(t *testing.T) {
	withDLEQ := buildTestToken(t, referenceMint, "sat", "", []testProof{
		{amount: 8, secret: strings.Repeat("s", 32), dleq: true},
	})
	s, err := DecodeToken(withDLEQ)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	if !s.HasDLEQ || s.Amount != 8 {
		t.Fatalf("fixture should carry DLEQ: %+v", s)
	}
	if FitsAttribute(withDLEQ) {
		t.Fatalf("fixture is only %d octets; the DLEQ size problem would not be exercised", len(withDLEQ))
	}

	compacted, err := CompactToken(withDLEQ)
	if err != nil {
		t.Fatalf("CompactToken: %v", err)
	}
	cs, err := DecodeToken(compacted)
	if err != nil {
		t.Fatalf("DecodeToken(compacted): %v", err)
	}
	if cs.HasDLEQ {
		t.Fatal("compacted token still carries DLEQ")
	}
	if cs.Amount != s.Amount || cs.Proofs != s.Proofs || cs.Mint != s.Mint || cs.Unit != s.Unit {
		t.Fatalf("compaction changed the payment: before %+v after %+v", s, cs)
	}
	if !FitsAttribute(compacted) {
		t.Fatalf("compacted token is %d octets, want <= %d", len(compacted), MaxAttributeLen)
	}
	t.Logf("DLEQ token %d octets -> compacted %d octets", len(withDLEQ), len(compacted))

	again, err := CompactToken(compacted)
	if err != nil {
		t.Fatalf("CompactToken(compacted): %v", err)
	}
	if again != compacted {
		t.Fatal("compaction is not idempotent")
	}
}

func TestCompactMultiProofTokenKeepsEveryProof(t *testing.T) {
	token := buildTestToken(t, referenceMint, "sat", "memo", []testProof{
		{amount: 1, secret: "a", dleq: true},
		{amount: 2, secret: "b", dleq: false},
		{amount: 4, secret: "c", dleq: true},
	})
	compacted, err := CompactToken(token)
	if err != nil {
		t.Fatalf("CompactToken: %v", err)
	}
	s, err := DecodeToken(compacted)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	if s.Amount != 7 || s.Proofs != 3 || s.HasDLEQ || s.Memo != "memo" {
		t.Fatalf("unexpected summary after compaction: %+v", s)
	}
}

func TestUnknownFieldsSurviveCompaction(t *testing.T) {
	// A future NUT adding a field must not have it silently stripped by a
	// codec that only understands today's schema.
	root := cborMap(
		pair("m", cborText(referenceMint)),
		pair("u", cborText("sat")),
		pair("x-future", cborText("keep-me")),
		pair("t", cborArray(cborMap(
			pair("i", cborBytes([]byte{0, 1})),
			pair("p", cborArray(cborMap(
				pair("a", cborUint(8)),
				pair("s", cborText("secret")),
				pair("c", cborBytes([]byte{2})),
				pair("d", cborMap(pair("e", cborBytes([]byte{3})))),
				pair("y-future-proof", cborUint(99)),
			))),
		))),
	)
	token := encodeTestToken(root)
	compacted, err := CompactToken(token)
	if err != nil {
		t.Fatalf("CompactToken: %v", err)
	}
	decoded, err := decodeCBOR(mustB64(t, compacted))
	if err != nil {
		t.Fatalf("decodeCBOR: %v", err)
	}
	if v, ok := decoded.mapGet("x-future"); !ok || v.text != "keep-me" {
		t.Fatal("unknown envelope field was dropped")
	}
	entries, _ := decoded.mapGet("t")
	proofs, _ := entries.array[0].mapGet("p")
	if _, ok := proofs.array[0].mapGet("d"); ok {
		t.Fatal("DLEQ was not removed")
	}
	if v, ok := proofs.array[0].mapGet("y-future-proof"); !ok || v.uint != 99 {
		t.Fatal("unknown proof field was dropped")
	}
}

func TestFitsAttributeBoundary(t *testing.T) {
	if !FitsAttribute(strings.Repeat("x", MaxAttributeLen)) {
		t.Fatal("253-octet token must fit")
	}
	if FitsAttribute(strings.Repeat("x", MaxAttributeLen+1)) {
		t.Fatal("254-octet token must not fit")
	}
}

func TestSplitAndJoinRoundTrip(t *testing.T) {
	// A mint URL long enough that even a compacted token cannot fit.
	longMint := "https://" + strings.Repeat("m", 200) + ".example"
	token := buildTestToken(t, longMint, "sat", "", []testProof{
		{amount: 8, secret: strings.Repeat("s", 32), dleq: true},
	})
	compacted, err := CompactToken(token)
	if err != nil {
		t.Fatalf("CompactToken: %v", err)
	}
	if FitsAttribute(compacted) {
		t.Fatalf("fixture unexpectedly fits: %d octets", len(compacted))
	}

	head, tail, err := SplitToken(compacted)
	if err != nil {
		t.Fatalf("SplitToken: %v", err)
	}
	if len(head) != TokenSplitLen || !FitsAttribute(head) || !FitsAttribute(tail) {
		t.Fatalf("split pieces do not fit: head=%d tail=%d", len(head), len(tail))
	}
	joined, err := JoinSplitToken(head, tail)
	if err != nil {
		t.Fatalf("JoinSplitToken: %v", err)
	}
	if joined != compacted {
		t.Fatal("split/join did not reproduce the token")
	}
	s, err := DecodeToken(joined)
	if err != nil {
		t.Fatalf("DecodeToken(joined): %v", err)
	}
	if s.Amount != 8 || s.Mint != longMint {
		t.Fatalf("joined token summary: %+v", s)
	}
}

func TestSplitTokenErrors(t *testing.T) {
	if _, _, err := SplitToken(cdkV4SingleProof); err == nil {
		t.Fatal("SplitToken accepted a token that already fits")
	}
}

func TestJoinSplitTokenErrors(t *testing.T) {
	head := TokenV4Prefix + strings.Repeat("a", TokenSplitLen-len(TokenV4Prefix))
	for _, tt := range []struct{ name, head, tail string }{
		{"head too short", head[:TokenSplitLen-1], "tail"},
		{"head without prefix", strings.Repeat("a", TokenSplitLen), "tail"},
		{"empty tail", head, ""},
		{"tail not base64url", head, "not base 64!"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := JoinSplitToken(tt.head, tt.tail); err == nil {
				t.Fatal("JoinSplitToken accepted invalid input")
			}
		})
	}
}

func TestDecodeTokenErrors(t *testing.T) {
	badAmount := cborMap(
		pair("m", cborText(referenceMint)),
		pair("t", cborArray(cborMap(pair("p", cborArray(cborMap(
			pair("a", cborText("not-a-number")),
		)))))),
	)
	missingAmount := cborMap(
		pair("m", cborText(referenceMint)),
		pair("t", cborArray(cborMap(pair("p", cborArray(cborMap(
			pair("s", cborText("secret")),
		)))))),
	)
	overflow := cborMap(
		pair("m", cborText(referenceMint)),
		pair("t", cborArray(cborMap(pair("p", cborArray(
			cborMap(pair("a", cborUint(^uint64(0)))),
			cborMap(pair("a", cborUint(1))),
		))))),
	)

	for _, tt := range []struct{ name, token string }{
		{"empty", ""},
		{"over the input cap", TokenV4Prefix + strings.Repeat("a", MaxTokenInputLen)},
		{"legacy V3 refused", TokenV3Prefix + strings.Repeat("a", 40)},
		{"no cashu prefix", strings.Repeat("a", 40)},
		{"invalid base64url", TokenV4Prefix + "!!!!"},
		{"payload not CBOR", TokenV4Prefix + base64.RawURLEncoding.EncodeToString([]byte{0xff})},
		{"root not a map", TokenV4Prefix + base64.RawURLEncoding.EncodeToString([]byte{0x01})},
		{"no mint URL", encodeTestToken(cborMap(pair("u", cborText("sat"))))},
		{"mint not text", encodeTestToken(cborMap(pair("m", cborUint(7))))},
		{"empty mint URL", encodeTestToken(cborMap(pair("m", cborText(""))))},
		{"no proof entry list", encodeTestToken(cborMap(pair("m", cborText(referenceMint))))},
		{"proof entry list not an array", encodeTestToken(cborMap(
			pair("m", cborText(referenceMint)), pair("t", cborText("nope"))))},
		{"no proofs at all", encodeTestToken(cborMap(
			pair("m", cborText(referenceMint)), pair("t", cborArray())))},
		{"entry without proofs is skipped", encodeTestToken(cborMap(
			pair("m", cborText(referenceMint)),
			pair("t", cborArray(cborText("not-an-entry"), cborMap(pair("p", cborText("nope")))))))},
		{"zero value", buildTestToken(t, referenceMint, "sat", "", []testProof{{amount: 0, secret: "s"}})},
		{"amount not unsigned", encodeTestToken(badAmount)},
		{"amount missing", encodeTestToken(missingAmount)},
		{"amount overflow", encodeTestToken(overflow)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := DecodeToken(tt.token); err == nil {
				t.Fatal("DecodeToken accepted invalid input")
			}
			if _, err := CompactToken(tt.token); err == nil {
				t.Fatal("CompactToken accepted invalid input")
			}
		})
	}
}

// TestCompactSkipsEntriesWithoutProofs covers a malformed sibling entry
// alongside a valid one: compaction must still rewrite the valid entry
// instead of failing the whole token.
func TestCompactSkipsEntriesWithoutProofs(t *testing.T) {
	token := encodeTestToken(cborMap(
		pair("m", cborText(referenceMint)),
		pair("t", cborArray(
			cborText("not-an-entry"),
			cborMap(pair("p", cborText("not-a-proof-list"))),
			cborMap(pair("p", cborArray(cborMap(
				pair("a", cborUint(8)),
				pair("d", cborMap(pair("e", cborBytes([]byte{1})))),
			)))),
		)),
	))
	compacted, err := CompactToken(token)
	if err != nil {
		t.Fatalf("CompactToken: %v", err)
	}
	s, err := DecodeToken(compacted)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	if s.Amount != 8 || s.Proofs != 1 || s.HasDLEQ {
		t.Fatalf("unexpected summary: %+v", s)
	}
}

func TestNonTextUnitAndMemoAreIgnored(t *testing.T) {
	token := encodeTestToken(cborMap(
		pair("m", cborText(referenceMint)),
		pair("u", cborUint(5)),
		pair("d", cborUint(6)),
		pair("t", cborArray(cborMap(pair("p", cborArray(
			cborMap(pair("a", cborUint(3)))))))),
	))
	s, err := DecodeToken(token)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	if s.Unit != "" || s.Memo != "" || s.Amount != 3 {
		t.Fatalf("unexpected summary: %+v", s)
	}
}

// --- fixture builders (test-only) ---

type testProof struct {
	amount uint64
	secret string
	dleq   bool
}

func buildTestToken(t *testing.T, mint, unit, memo string, proofs []testProof) string {
	t.Helper()
	items := make([]*cborValue, 0, len(proofs))
	for _, p := range proofs {
		pairs := []cborPair{
			pair("a", cborUint(p.amount)),
			pair("s", cborText(p.secret)),
			pair("c", cborBytes(make([]byte, 33))),
		}
		if p.dleq {
			pairs = append(pairs, pair("d", cborMap(
				pair("e", cborBytes(make([]byte, 32))),
				pair("s", cborBytes(make([]byte, 32))),
				pair("r", cborBytes(make([]byte, 32))),
			)))
		}
		items = append(items, cborMap(pairs...))
	}
	root := cborMap(
		pair("t", cborArray(cborMap(
			pair("i", cborBytes([]byte{0, 0xde, 0xad, 0xbe, 0xef})),
			pair("p", cborArray(items...)),
		))),
		pair("m", cborText(mint)),
		pair("u", cborText(unit)),
	)
	if memo != "" {
		root.pairs = append(root.pairs, pair("d", cborText(memo)))
	}
	return encodeTestToken(root)
}

func encodeTestToken(root *cborValue) string {
	return TokenV4Prefix + base64.RawURLEncoding.EncodeToString(root.appendTo(nil))
}

func mustB64(t *testing.T, token string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(token[len(TokenV4Prefix):], "="))
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	return raw
}

func FuzzDecodeToken(f *testing.F) {
	f.Add(cdkV4SingleProof)
	f.Add("cashuB")
	f.Add("cashuAaaaa")
	f.Add("not-a-token")

	f.Fuzz(func(t *testing.T, token string) {
		// No panics, and compaction of a valid token is idempotent and does
		// not change its value.
		s, err := DecodeToken(token)
		if err != nil {
			return
		}
		compacted, err := CompactToken(token)
		if err != nil {
			t.Fatalf("token decoded but would not compact: %v", err)
		}
		cs, err := DecodeToken(compacted)
		if err != nil {
			t.Fatalf("compacted token would not decode: %v", err)
		}
		if cs.HasDLEQ || cs.Amount != s.Amount || cs.Mint != s.Mint {
			t.Fatalf("compaction changed the token: %+v vs %+v", s, cs)
		}
		again, err := CompactToken(compacted)
		if err != nil || again != compacted {
			t.Fatalf("compaction not idempotent: err=%v", err)
		}
	})
}
