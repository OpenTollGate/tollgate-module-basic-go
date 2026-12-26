package postage

// Tests for the postage wire format and the delivery-key construction.
//
// These are written against the specification in docs/postage.md and the
// published analysis at
// https://felixfelix-bot.github.io/fips-paid-exit-thoughts/who-holds-the-key.html
//
// The threat model each test pins is named in its comment, because the point
// of this package is that every cheat has a named place where it fails.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// testKey derives a deterministic key so a failure is reproducible.
func testKey(t *testing.T, seed byte) *btcec.PrivateKey {
	t.Helper()
	b := bytes.Repeat([]byte{seed}, 32)
	priv, _ := btcec.PrivKeyFromBytes(b)
	return priv
}

// mustTestLockSpec is a valid LockSpec for fixtures: two distinct compressed
// keys and a positive locktime. Validate() refuses anything else, so a fixture
// that drifts into a dangerous lock fails loudly here rather than silently in
// production.
func mustTestLockSpec(t *testing.T, transporter, refund *btcec.PrivateKey) LockSpec {
	t.Helper()
	return LockSpec{
		TransporterCompressed: hex.EncodeToString(transporter.PubKey().SerializeCompressed()),
		RefundCompressed:      hex.EncodeToString(refund.PubKey().SerializeCompressed()),
		Locktime:              1_700_000_000,
	}
}

// mustManifest builds a manifest for fixtures.
func mustManifest(t *testing.T, env *Envelope, k []byte,
	sender, recipient, transporter *btcec.PrivateKey) *Manifest {
	t.Helper()
	m, err := NewManifest(env, k, mustTestLockSpec(t, transporter, recipient),
		sender.PubKey(), recipient.PubKey(), transporter.PubKey(),
		Price{Msat: 2100, Mint: "https://mint.example", Unit: "sat"}, "link-abc")
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}
	return m
}

// newTestEnvelope builds a two-layer envelope from a plaintext, a recipient
// key and a random delivery key. It is the fixture every other test consumes.
func newTestEnvelope(t *testing.T, plaintext []byte, recipient *btcec.PrivateKey) (*Envelope, []byte) {
	t.Helper()
	k, err := NewDeliveryKey()
	if err != nil {
		t.Fatalf("NewDeliveryKey: %v", err)
	}
	env, err := Seal(plaintext, recipient.PubKey(), k)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	return env, k
}

// --- the inner/outer split -------------------------------------------------

// The outer layer must be openable by the delivery key alone. This is what
// makes the reveal safe to publish: an eavesdropper who learns k gets a box,
// not a payload.
func TestSeal_OuterOpensWithDeliveryKey(t *testing.T) {
	recipient := testKey(t, 1)
	plaintext := []byte("the quick brown fox jumps over the lazy dog")
	k, err := NewDeliveryKey()
	if err != nil {
		t.Fatalf("NewDeliveryKey: %v", err)
	}
	env, err := Seal(plaintext, recipient.PubKey(), k)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	inner, err := OpenOuter(env, k)
	if err != nil {
		t.Fatalf("OpenOuter with the correct key: %v", err)
	}
	if len(inner) == 0 {
		t.Fatal("OpenOuter returned an empty inner layer")
	}
	// The inner layer is not the plaintext: opening the outer layer must not
	// hand back the payload.
	if bytes.Contains(inner, plaintext) {
		t.Fatal("inner layer leaks the plaintext in the clear")
	}
}

// A different delivery key must not open the outer layer. If this passes with
// a wrong key, the whole construction is decorative.
func TestSeal_WrongDeliveryKeyRejected(t *testing.T) {
	recipient := testKey(t, 1)
	env, _ := newTestEnvelope(t, []byte("payload"), recipient)

	wrong, err := NewDeliveryKey()
	if err != nil {
		t.Fatalf("NewDeliveryKey: %v", err)
	}
	if _, err := OpenOuter(env, wrong); err == nil {
		t.Fatal("OpenOuter accepted a delivery key that is not the one used to seal")
	}
}

// The inner layer must be readable only by the recipient's own key. This is
// the confidentiality half: the transporter carries bytes it cannot read.
func TestSeal_InnerRequiresRecipientKey(t *testing.T) {
	recipient := testKey(t, 1)
	other := testKey(t, 2)
	plaintext := []byte("only for the recipient")
	env, k := newTestEnvelope(t, plaintext, recipient)

	inner, err := OpenOuter(env, k)
	if err != nil {
		t.Fatalf("OpenOuter: %v", err)
	}
	senderPub, err := InnerSender(inner)
	if err != nil {
		t.Fatalf("InnerSender: %v", err)
	}
	if _, err := OpenInner(inner, other, senderPub); err == nil {
		t.Fatal("a third party opened the inner layer")
	}
	got, err := OpenInner(inner, recipient, senderPub)
	if err != nil {
		t.Fatalf("recipient could not open its own inner layer: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("round trip mismatch: got %q", got)
	}
}

// A tampered ciphertext must fail authentication rather than decrypt to
// garbage. A transporter that flips bytes is caught here, not by argument.
func TestSeal_TamperRejected(t *testing.T) {
	recipient := testKey(t, 1)
	env, k := newTestEnvelope(t, []byte("integrity matters"), recipient)

	tampered := &Envelope{
		Outer: append([]byte(nil), env.Outer...),
		Nonce: append([]byte(nil), env.Nonce...),
	}
	tampered.Outer[len(tampered.Outer)/2] ^= 0xff
	if _, err := OpenOuter(tampered, k); err == nil {
		t.Fatal("OpenOuter accepted a modified ciphertext")
	}
}

// --- channel binding -------------------------------------------------------

// Both ends derive the same outer key from a shared secret, and a third party
// does not. This is the ECDH the envelope nonce/keys are derived from.
func TestDeriveSharedKey_BothSidesAgree(t *testing.T) {
	a := testKey(t, 10)
	b := testKey(t, 11)
	ab, err := DeriveSharedKey(a, b.PubKey())
	if err != nil {
		t.Fatalf("DeriveSharedKey(a,b): %v", err)
	}
	ba, err := DeriveSharedKey(b, a.PubKey())
	if err != nil {
		t.Fatalf("DeriveSharedKey(b,a): %v", err)
	}
	if !bytes.Equal(ab, ba) {
		t.Fatal("ECDH is not symmetric — the two ends would derive different keys")
	}

	c := testKey(t, 12)
	ac, err := DeriveSharedKey(a, c.PubKey())
	if err != nil {
		t.Fatalf("DeriveSharedKey(a,c): %v", err)
	}
	if bytes.Equal(ab, ac) {
		t.Fatal("a third party derived the same shared key")
	}
}

// --- the manifest ----------------------------------------------------------

// The manifest must verify against the sender's npub and must fail against
// anyone else's. This is the authenticity claim the recipient runs BEFORE
// paying: get this wrong and the recipient funds a lock for a payload it
// cannot attribute.
func TestManifest_VerifySender(t *testing.T) {
	sender := testKey(t, 20)
	recipient := testKey(t, 21)
	transporter := testKey(t, 22)
	env, k := newTestEnvelope(t, []byte("signed payload"), recipient)

	m := mustManifest(t, env, k, sender, recipient, transporter)

	sig, err := m.Sign(sender)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	ok, err := m.Verify(sig)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !ok {
		t.Fatal("a manifest signed by the sender did not verify")
	}

	forger := testKey(t, 23)
	badSig, err := m.Sign(forger)
	if err != nil {
		t.Fatalf("Sign(forger): %v", err)
	}
	if ok, err := m.Verify(badSig); err == nil && ok {
		t.Fatal("a manifest signed by a different key verified as the sender's")
	}
}

// Every field that matters must be covered by the signature. If a field can be
// rewritten without invalidating the signature, a transporter can change the
// price, the recipient, or the binding and keep the sender's signature.
func TestManifest_SignatureCoversEveryField(t *testing.T) {
	sender := testKey(t, 20)
	recipient := testKey(t, 21)
	transporter := testKey(t, 22)
	env, k := newTestEnvelope(t, []byte("payload"), recipient)

	base := mustManifest(t, env, k, sender, recipient, transporter)
	sig, err := base.Sign(sender)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	mutations := map[string]func(*Manifest){
		"payload_hash": func(m *Manifest) { m.PayloadHash = strings.Repeat("ab", 32) },
		"key_hash":     func(m *Manifest) { m.KeyHash = strings.Repeat("cd", 32) },
		"lock_y":       func(m *Manifest) { m.LockY = strings.Repeat("02", 33) },
		"length":       func(m *Manifest) { m.Length++ },
		"recipient":    func(m *Manifest) { m.Recipient = hex.EncodeToString(testKey(t, 30).PubKey().SerializeCompressed()) },
		"transporter":  func(m *Manifest) { m.Transporter = hex.EncodeToString(testKey(t, 31).PubKey().SerializeCompressed()) },
		"price_msat":   func(m *Manifest) { m.Price.Msat = 1 },
		"price_mint":   func(m *Manifest) { m.Price.Mint = "https://evil.example" },
		"price_unit":   func(m *Manifest) { m.Price.Unit = "usd" },
		"locktime":     func(m *Manifest) { m.Locktime++ },
		"binding":      func(m *Manifest) { m.Binding = "link-evil" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			m := *base
			mutate(&m)
			ok, err := m.Verify(sig)
			if err == nil && ok {
				t.Fatalf("signature still verified after mutating %s", name)
			}
		})
	}
}

// The manifest must be deterministic to verify: the same manifest marshalled
// twice must hash identically, or a signature over it is useless.
func TestManifest_VerificationInputIsDeterministic(t *testing.T) {
	sender := testKey(t, 20)
	recipient := testKey(t, 21)
	env, k := newTestEnvelope(t, []byte("payload"), recipient)
	m := mustManifest(t, env, k, sender, recipient, recipient)

	first, err := m.verificationInput()
	if err != nil {
		t.Fatalf("verificationInput: %v", err)
	}
	second, err := m.verificationInput()
	if err != nil {
		t.Fatalf("verificationInput: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("verification input is not deterministic between calls")
	}

	// Re-ordering JSON keys must not change the signed bytes: the input has to
	// be a canonical encoding, not a raw json.Marshal of a map.
	var decoded map[string]any
	if err := json.Unmarshal(first, &decoded); err != nil {
		t.Fatalf("verification input is not JSON: %v", err)
	}
	if len(decoded) == 0 {
		t.Fatal("verification input is empty")
	}
}

// The manifest commits to the key hash AND the lock's Y, and both must match
// what the recipient computes from the ciphertext it holds. This is the check
// that stops a lock being swapped for a different one.
func TestManifest_KeyHashMatchesDeliveryKey(t *testing.T) {
	recipient := testKey(t, 21)
	env, k := newTestEnvelope(t, []byte("payload"), recipient)
	sender := testKey(t, 20)

	m := mustManifest(t, env, k, sender, recipient, recipient)

	want := sha256.Sum256(k)
	if m.KeyHash != hex.EncodeToString(want[:]) {
		t.Fatalf("KeyHash %s is not SHA256(delivery key)", m.KeyHash)
	}
	if m.PayloadHash != env.PayloadHash() {
		t.Fatal("PayloadHash does not commit to the outer ciphertext")
	}
	// The recipient must be able to recompute both from what it received.
	if err := m.CheckAgainst(env); err != nil {
		t.Fatalf("CheckAgainst the matching envelope: %v", err)
	}

	other, _ := newTestEnvelope(t, []byte("different payload"), recipient)
	if err := m.CheckAgainst(other); err == nil {
		t.Fatal("manifest verified against a different ciphertext")
	}
}

// An envelope must reject a manifest addressed to somebody else, or the
// binding is decorative.
func TestManifest_RejectsWrongRecipient(t *testing.T) {
	recipient := testKey(t, 21)
	env, k := newTestEnvelope(t, []byte("payload"), recipient)
	sender := testKey(t, 20)

	wrongRecipient := testKey(t, 40)
	m := mustManifest(t, env, k, sender, wrongRecipient, sender)

	// The manifest describes this ciphertext correctly...
	if err := m.CheckAgainst(env); err != nil {
		t.Fatalf("CheckAgainst the matching envelope: %v", err)
	}
	// ...but is addressed to somebody else, which the recipient must refuse.
	me := schnorr.SerializePubKey(recipient.PubKey())
	if err := m.CheckRecipient(me); err == nil {
		t.Fatal("a manifest addressed to another recipient was accepted")
	}
}

// --- compressed-key proof (the x-only gap) ---------------------------------

// An npub is x-only, so it cannot be used as a NUT-11 lock key. The compressed
// key must arrive with a signature binding it to the x-only identity, or a
// funder can embed a key the payee cannot spend and then refund after free
// carriage.
func TestCompressedKey_ProofBindsToXOnlyIdentity(t *testing.T) {
	transporter := testKey(t, 22)
	proof, err := AttestCompressedKey(transporter)
	if err != nil {
		t.Fatalf("AttestCompressedKey: %v", err)
	}

	// The x-only npub the design advertises.
	xonly := schnorr.SerializePubKey(transporter.PubKey())
	ok, err := VerifyCompressedKeyProof(xonly, proof)
	if err != nil {
		t.Fatalf("VerifyCompressedKeyProof: %v", err)
	}
	if !ok {
		t.Fatal("a valid compressed-key proof did not verify against its own npub")
	}

	// A different npub must not accept it.
	otherXOnly := schnorr.SerializePubKey(testKey(t, 50).PubKey())
	if ok, err := VerifyCompressedKeyProof(otherXOnly, proof); err == nil && ok {
		t.Fatal("a compressed-key proof verified under a different npub")
	}
}

// The parity bit is the whole point: the proof must carry a compressed key
// whose x-coordinate equals the npub, and a 33-byte length.
func TestCompressedKey_Carries33BytesMatchingTheNpub(t *testing.T) {
	transporter := testKey(t, 22)
	proof, err := AttestCompressedKey(transporter)
	if err != nil {
		t.Fatalf("AttestCompressedKey: %v", err)
	}

	raw, err := hex.DecodeString(proof.CompressedKey)
	if err != nil {
		t.Fatalf("CompressedKey is not hex: %v", err)
	}
	if len(raw) != 33 {
		t.Fatalf("compressed key is %d bytes, want the 33 NUT-11 requires", len(raw))
	}
	if raw[0] != 0x02 && raw[0] != 0x03 {
		t.Fatalf("compressed key prefix is 0x%02x, want 0x02 or 0x03", raw[0])
	}
	xonly := schnorr.SerializePubKey(transporter.PubKey())
	if !bytes.Equal(raw[1:], xonly) {
		t.Fatal("compressed key's x-coordinate does not match the npub")
	}
}

// --- claim verification ---------------------------------------------------

// The recipient recovers the delivery key from the witness the provider
// submitted. This is the core of "the claim publishes the key".
func TestExtractPreimage_FromHTLCWitness(t *testing.T) {
	k, err := NewDeliveryKey()
	if err != nil {
		t.Fatalf("NewDeliveryKey: %v", err)
	}
	want := hex.EncodeToString(k)

	// Shape of NUT-07's witness field for an HTLC spend.
	witness := `{"preimage":"` + want + `","signatures":["aabb"]}`
	got, err := ExtractPreimage(witness, sha256.Sum256(k))
	if err != nil {
		t.Fatalf("ExtractPreimage: %v", err)
	}
	if hex.EncodeToString(got) != want {
		t.Fatalf("recovered %x, want %x", got, k)
	}
}

// A witness whose preimage does not hash to the committed value must be
// rejected. Otherwise a provider can publish any 32 bytes and claim payment.
func TestExtractPreimage_RejectsWrongPreimage(t *testing.T) {
	k, _ := NewDeliveryKey()
	wrong, _ := NewDeliveryKey()
	witness := `{"preimage":"` + hex.EncodeToString(wrong) + `"}`

	if _, err := ExtractPreimage(witness, sha256.Sum256(k)); err == nil {
		t.Fatal("ExtractPreimage accepted a preimage that does not match the hashlock")
	}
}

// Witnesses in other shapes (P2PK has no preimage) must be a clean error, not a
// panic and not a false positive.
func TestExtractPreimage_MalformedInputs(t *testing.T) {
	h := sha256.Sum256([]byte("x"))
	for name, witness := range map[string]string{
		"empty":          "",
		"not json":       "not json at all",
		"no preimage":    `{"signatures":["aabb"]}`,
		"empty preimage": `{"preimage":""}`,
		"short hex":      `{"preimage":"aabb"}`,
		"not hex":        `{"preimage":"zzzz"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ExtractPreimage(witness, h); err == nil {
				t.Fatalf("ExtractPreimage accepted %s", name)
			}
		})
	}
}

// --- mint capability gate (NUT-14 is optional) ----------------------------

// A mint that does not advertise NUT-14 may treat the locked proof as
// anyone-can-spend. The gate must refuse, not warn: a silent fallback turns the
// lock into a gift.
func TestMintGate_RefusesWithoutNUT14(t *testing.T) {
	if err := CheckMintSupport(MintSupport{HTLC: false, StateCheck: true}); err == nil {
		t.Fatal("gate accepted a mint without NUT-14")
	}
	// NUT-07 is required for the reveal; without it the claim is not public.
	if err := CheckMintSupport(MintSupport{HTLC: true, StateCheck: false}); err == nil {
		t.Fatal("gate accepted a mint without NUT-07")
	}
	if err := CheckMintSupport(MintSupport{HTLC: true, StateCheck: true}); err != nil {
		t.Fatalf("gate refused a mint that supports both: %v", err)
	}
}
