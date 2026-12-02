package purchase

import "testing"

// The same token re-serialised must be the same token. Cashu tokens are JSON,
// and JSON object key order is not preserved by every encoder, so hashing raw
// bytes makes one token look like two and defeats the double-spend guard.
func TestDigestIgnoresJSONKeyOrder(t *testing.T) {
	a := []byte(`{"mint":"https://mint.test","proofs":[{"amount":100,"secret":"s1","C":"c1"}]}`)
	b := []byte(`{"proofs":[{"C":"c1","secret":"s1","amount":100}],"mint":"https://mint.test"}`)
	if DigestOf(a) != DigestOf(b) {
		t.Fatalf("same token hashed differently:\n a=%s\n b=%s", DigestOf(a), DigestOf(b))
	}
}

// Whitespace is not semantic either.
func TestDigestIgnoresWhitespace(t *testing.T) {
	a := []byte(`{"mint":"https://mint.test","proofs":[{"amount":100,"secret":"s1"}]}`)
	b := []byte("{\n  \"mint\": \"https://mint.test\",\n  \"proofs\": [ { \"secret\": \"s1\", \"amount\": 100 } ]\n}")
	if DigestOf(a) != DigestOf(b) {
		t.Fatalf("whitespace changed the digest")
	}
}

// Proof order is not semantic: a wallet may hand the proofs back in any order.
func TestDigestIgnoresProofOrder(t *testing.T) {
	a := []byte(`{"mint":"https://mint.test","proofs":[{"amount":100,"secret":"s1"},{"amount":200,"secret":"s2"}]}`)
	b := []byte(`{"mint":"https://mint.test","proofs":[{"amount":200,"secret":"s2"},{"amount":100,"secret":"s1"}]}`)
	if DigestOf(a) != DigestOf(b) {
		t.Fatalf("reordered proofs hashed differently")
	}
}

// Different money must still hash differently, or the guard is useless.
func TestDigestDistinguishesRealDifferences(t *testing.T) {
	base := []byte(`{"mint":"https://mint.test","proofs":[{"amount":100,"secret":"s1"}]}`)
	for _, other := range [][]byte{
		[]byte(`{"mint":"https://mint.test","proofs":[{"amount":101,"secret":"s1"}]}`),
		[]byte(`{"mint":"https://mint.test","proofs":[{"amount":100,"secret":"s9"}]}`),
		[]byte(`{"mint":"https://evil.test","proofs":[{"amount":100,"secret":"s1"}]}`),
		[]byte(`{"mint":"https://mint.test","proofs":[{"amount":100,"secret":"s1"},{"amount":100,"secret":"s1"}]}`),
	} {
		if DigestOf(base) == DigestOf(other) {
			t.Fatalf("distinct token collided: %s", other)
		}
	}
}

// A body that is not JSON at all must still produce a stable identity rather
// than panic or collapse to one shared value.
func TestDigestHandlesNonJSON(t *testing.T) {
	a := DigestOf([]byte("not a token"))
	b := DigestOf([]byte("not a token"))
	c := DigestOf([]byte("also not a token"))
	if a != b || a == c || a == "" {
		t.Fatalf("non-JSON identity unstable: %q %q %q", a, b, c)
	}
}
