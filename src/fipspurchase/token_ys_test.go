package fipspurchase

import (
	"errors"
	"testing"
)

// The canonical cross-implementation vectors, taken from
// src/tollwallet/cross_vectors_test.go (the canonical set lives in the workspace as
// cashu-cross-vectors.json). The same secrets must produce byte-identical Y values in
// gonuts (btcec), cashu-core-lite (k256) and the coincurve Python port.
//
// This is the only test here worth having: a derivation that agrees with itself proves
// nothing. Y is the value NUT-07 keys on, so any divergence silently reports spent
// proofs as unspent — a seller would then refuse a customer who paid.
//
// The third vector matters especially: a valid hex string MUST be hashed as its 64
// ASCII characters verbatim. Hashing the decoded bytes instead yields a
// plausible-but-wrong Y, and that divergence has shipped in two independent
// implementations to date.
func TestYsForProofSecretsMatchesTheCrossVectors(t *testing.T) {
	vectors := []struct {
		secret string
		yHex   string
	}{
		{"test-secret-01", "0279110ffdbbaccf1f96e0641dd8794fb206e8f95eb52c0fa001487b070cb5f7b1"},
		{"a", "029794c59a5d9b910a18e50e10623c864b77c7edf4552f8652b0c85d30ac0498f0"},
		{"deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
			"0244d4bdec44e84725e2b6d9d7a2896df8bc27b482e84e0cb2144272d318375bc3"},
	}
	for _, v := range vectors {
		ys, err := YsForProofSecrets([]string{v.secret})
		if err != nil {
			t.Fatalf("YsForProofSecrets(%q): %v", v.secret, err)
		}
		if len(ys) != 1 {
			t.Fatalf("got %d Ys for one secret", len(ys))
		}
		if ys[0] != v.yHex {
			t.Errorf("Y for %q = %s, want %s (cross-implementation divergence)", v.secret, ys[0], v.yHex)
		}
	}
}

// Order must be preserved: NUT-07 says the states array matches the request order, and a
// reordered request would misalign every answer.
func TestYsPreserveProofOrder(t *testing.T) {
	ys, err := YsForProofSecrets([]string{"a", "test-secret-01"})
	if err != nil {
		t.Fatal(err)
	}
	if ys[0] != "029794c59a5d9b910a18e50e10623c864b77c7edf4552f8652b0c85d30ac0498f0" {
		t.Fatalf("first Y is not the first secret's")
	}
	if ys[1] != "0279110ffdbbaccf1f96e0641dd8794fb206e8f95eb52c0fa001487b070cb5f7b1" {
		t.Fatalf("second Y is not the second secret's")
	}
}

func TestYsRefuseEmptyAndDuplicateSecrets(t *testing.T) {
	if _, err := YsForProofSecrets(nil); !errors.Is(err, ErrTokenProofs) {
		t.Fatalf("err = %v want ErrTokenProofs", err)
	}
	if _, err := YsForProofSecrets([]string{"a", ""}); err == nil {
		t.Fatal("accepted an empty secret")
	}
	// Two identical secrets is a malformed token. Collapsing them silently would make
	// the one-answer-per-Y rule meaningless later.
	if _, err := YsForProofSecrets([]string{"a", "a"}); err == nil {
		t.Fatal("accepted a token with a repeated secret")
	}
}

// Distinct secrets must give distinct Y values; a hash collision here would merge two
// proofs into one question.
func TestDistinctSecretsGiveDistinctYs(t *testing.T) {
	ys, err := YsForProofSecrets([]string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, y := range ys {
		if seen[y] {
			t.Fatalf("two secrets produced the same Y %s", y)
		}
		seen[y] = true
	}
}
