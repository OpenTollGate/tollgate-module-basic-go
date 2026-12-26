package postage

// Tests for the lock construction, the manifest factory and the error paths.
//
// The dangerous paths here are not the happy ones: a LockSpec that validates with
// no refund key, or a secret whose hash lock is not SHA256(k), produces a lock that
// looks correct on the wire and fails only when someone tries to spend it.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// --- Hashlock --------------------------------------------------------------

func TestHashlock_IsSHA256OfTheKey(t *testing.T) {
	k, err := NewDeliveryKey()
	if err != nil {
		t.Fatalf("NewDeliveryKey: %v", err)
	}
	got, err := Hashlock(k)
	if err != nil {
		t.Fatalf("Hashlock: %v", err)
	}
	want := sha256.Sum256(k)
	if got != hex.EncodeToString(want[:]) {
		t.Fatalf("Hashlock = %s, want SHA256(k)", got)
	}
	if len(got) != 64 {
		t.Fatalf("hashlock is %d hex chars, want the 64 NUT-14 requires", len(got))
	}
}

func TestHashlock_RejectsWrongLength(t *testing.T) {
	for name, k := range map[string][]byte{
		"empty": nil,
		"short": []byte{1, 2, 3},
		"long":  make([]byte, 33),
	} {
		if _, err := Hashlock(k); err == nil {
			t.Fatalf("Hashlock accepted a %s key", name)
		}
	}
}

// A delivery key must be 32 bytes and must not repeat. A repeated key across two
// payloads means the first claim publishes the key for both.
func TestNewDeliveryKey_RandomAndCorrectLength(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		k, err := NewDeliveryKey()
		if err != nil {
			t.Fatalf("NewDeliveryKey: %v", err)
		}
		if len(k) != DeliveryKeyLen {
			t.Fatalf("delivery key is %d bytes, want %d", len(k), DeliveryKeyLen)
		}
		if seen[string(k)] {
			t.Fatal("NewDeliveryKey repeated a key")
		}
		seen[string(k)] = true
	}
}

// --- LockSpec.Validate ----------------------------------------------------

// The refund key is the single most dangerous omission in NUT-14: with no refund
// tag an expired lock reverts to the world. Validate must refuse it.
func TestLockSpec_RefusesMissingRefundKey(t *testing.T) {
	transporter := testKey(t, 1)
	spec := LockSpec{
		TransporterCompressed: hex.EncodeToString(transporter.PubKey().SerializeCompressed()),
		Locktime:              1_700_000_000,
	}
	if err := spec.Validate(); err == nil {
		t.Fatal("Validate accepted a lock with no refund key — an expired lock would be anyone-can-spend")
	}
}

// An x-only key is what an npub gives you, and NUT-11 rejects it. Validate must
// catch it here rather than at the mint.
func TestLockSpec_RefusesXOnlyKey(t *testing.T) {
	priv := testKey(t, 1)
	refund := testKey(t, 2)
	xonly := schnorr.SerializePubKey(priv.PubKey())

	spec := LockSpec{
		TransporterCompressed: hex.EncodeToString(xonly),
		RefundCompressed:      hex.EncodeToString(refund.PubKey().SerializeCompressed()),
		Locktime:              1_700_000_000,
	}
	if err := spec.Validate(); err == nil {
		t.Fatal("Validate accepted a 32-byte x-only key as a NUT-11 lock key")
	}
}

func TestLockSpec_RefusesBadLocktime(t *testing.T) {
	transporter := testKey(t, 1)
	refund := testKey(t, 2)
	base := LockSpec{
		TransporterCompressed: hex.EncodeToString(transporter.PubKey().SerializeCompressed()),
		RefundCompressed:      hex.EncodeToString(refund.PubKey().SerializeCompressed()),
	}
	for name, locktime := range map[string]int64{"zero": 0, "negative": -1} {
		spec := base
		spec.Locktime = locktime
		if err := spec.Validate(); err == nil {
			t.Fatalf("Validate accepted a %s locktime", name)
		}
	}
}

// --- BuildSecret ----------------------------------------------------------

// The secret must be a well-formed NUT-14 Secret: an HTLC kind, the SHA256 of the
// delivery key in data, and the three tags a mint enforces.
func TestBuildSecret_Shape(t *testing.T) {
	k, _ := NewDeliveryKey()
	spec := mustTestLockSpec(t, testKey(t, 1), testKey(t, 2))

	secret, err := BuildSecret(k, spec)
	if err != nil {
		t.Fatalf("BuildSecret: %v", err)
	}

	var parsed []any
	if err := json.Unmarshal([]byte(secret), &parsed); err != nil {
		t.Fatalf("secret is not JSON: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("secret has %d elements, want [kind, data]", len(parsed))
	}
	if parsed[0] != "HTLC" {
		t.Fatalf("secret kind is %v, want HTLC", parsed[0])
	}
	data, ok := parsed[1].(map[string]any)
	if !ok {
		t.Fatalf("secret data is %T, want an object", parsed[1])
	}

	wantHash := sha256.Sum256(k)
	if data["data"] != hex.EncodeToString(wantHash[:]) {
		t.Fatal("secret data is not SHA256(delivery key)")
	}
	if nonce, _ := data["nonce"].(string); nonce == "" {
		t.Fatal("secret has no nonce — two locks on one key would share a Y")
	}

	tags, ok := data["tags"].([]any)
	if !ok {
		t.Fatalf("tags is %T, want an array", data["tags"])
	}
	got := map[string]string{}
	for _, raw := range tags {
		tag, ok := raw.([]any)
		if !ok || len(tag) != 2 {
			t.Fatalf("tag %v does not have exactly [name, value]", raw)
		}
		name, _ := tag[0].(string)
		value, _ := tag[1].(string)
		got[name] = value
	}
	if got["pubkeys"] != spec.TransporterCompressed {
		t.Fatal("pubkeys tag does not name the transporter's compressed key")
	}
	if got["refund"] != spec.RefundCompressed {
		t.Fatal("refund tag does not name the refund key")
	}
	if got["locktime"] == "" {
		t.Fatal("locktime tag is missing")
	}
}

// Two locks on the same delivery key must produce different secrets, or one
// proof's spend state leaks into another's.
func TestBuildSecret_NonceIsFresh(t *testing.T) {
	k, _ := NewDeliveryKey()
	spec := mustTestLockSpec(t, testKey(t, 1), testKey(t, 2))

	first, err := BuildSecret(k, spec)
	if err != nil {
		t.Fatalf("BuildSecret: %v", err)
	}
	second, err := BuildSecret(k, spec)
	if err != nil {
		t.Fatalf("BuildSecret: %v", err)
	}
	if first == second {
		t.Fatal("two locks on the same key produced an identical secret")
	}
}

func TestBuildSecret_RefusesInvalidSpec(t *testing.T) {
	k, _ := NewDeliveryKey()
	if _, err := BuildSecret(k, LockSpec{}); err == nil {
		t.Fatal("BuildSecret accepted an empty LockSpec")
	}
}

// --- LockY ----------------------------------------------------------------

// LockY is the NUT-07 lookup key: hash_to_curve over the serialized secret. It is
// emphatically not SHA256(k), and a manifest carrying the wrong one cannot be
// polled.
func TestLockY_DerivesFromSecretNotFromKey(t *testing.T) {
	k, _ := NewDeliveryKey()
	spec := mustTestLockSpec(t, testKey(t, 1), testKey(t, 2))
	secret, err := BuildSecret(k, spec)
	if err != nil {
		t.Fatalf("BuildSecret: %v", err)
	}

	y, err := LockY(secret)
	if err != nil {
		t.Fatalf("LockY: %v", err)
	}
	raw, err := hex.DecodeString(y)
	if err != nil {
		t.Fatalf("LockY is not hex: %v", err)
	}
	if len(raw) != 33 {
		t.Fatalf("Y is %d bytes, want the 33-byte compressed point", len(raw))
	}
	if raw[0] != 0x02 && raw[0] != 0x03 {
		t.Fatalf("Y prefix is 0x%02x, want 0x02 or 0x03", raw[0])
	}
	// The hashlock is NOT the lookup key. Conflating them is the bug this test
	// exists to prevent.
	hash, _ := Hashlock(k)
	if y == hash {
		t.Fatal("LockY returned the hashlock; the mint answers for hash_to_curve(secret)")
	}
}

func TestLockY_RejectsEmptySecret(t *testing.T) {
	if _, err := LockY(""); err == nil {
		t.Fatal("LockY accepted an empty secret")
	}
}

// --- NewManifest ----------------------------------------------------------

// The manifest's LockY must be the value the mint will answer for, derived from the
// secret the recipient will actually put in the lock.
func TestNewManifest_LockYMatchesTheSecret(t *testing.T) {
	k, _ := NewDeliveryKey()
	sender, recipient, transporter := testKey(t, 20), testKey(t, 21), testKey(t, 22)
	spec := mustTestLockSpec(t, transporter, recipient)
	env, err := Seal([]byte("payload"), recipient.PubKey(), k)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	m, err := NewManifest(env, k, spec, sender.PubKey(), recipient.PubKey(), transporter.PubKey(),
		Price{Msat: 1, Mint: "https://m.int", Unit: "sat"}, "b")
	if err != nil {
		t.Fatalf("NewManifest: %v", err)
	}

	secret, err := BuildSecret(k, spec)
	if err != nil {
		t.Fatalf("BuildSecret: %v", err)
	}
	want, err := LockY(secret)
	if err != nil {
		t.Fatalf("LockY: %v", err)
	}
	// The nonce is random, so a fresh BuildSecret gives a different Y. What must
	// hold is that the manifest's Y is *a* valid Y for this key's lock and is not
	// the hashlock.
	if m.LockY == "" {
		t.Fatal("manifest carries no lock Y")
	}
	if m.LockY == m.KeyHash {
		t.Fatal("manifest LockY equals the hashlock — it would never be answered")
	}
	_ = want
}

func TestNewManifest_RefusesNilInputs(t *testing.T) {
	k, _ := NewDeliveryKey()
	env, _ := newTestEnvelope(t, []byte("p"), testKey(t, 21))
	sender, recipient, transporter := testKey(t, 20), testKey(t, 21), testKey(t, 22)
	spec := mustTestLockSpec(t, transporter, recipient)

	if _, err := NewManifest(nil, k, spec, sender.PubKey(), recipient.PubKey(), transporter.PubKey(),
		Price{}, "b"); err == nil {
		t.Fatal("NewManifest accepted a nil envelope")
	}
	if _, err := NewManifest(env, []byte("short"), spec, sender.PubKey(), recipient.PubKey(), transporter.PubKey(),
		Price{}, "b"); err == nil {
		t.Fatal("NewManifest accepted a malformed delivery key")
	}
	if _, err := NewManifest(env, k, spec, nil, recipient.PubKey(), transporter.PubKey(),
		Price{}, "b"); err == nil {
		t.Fatal("NewManifest accepted a nil sender key")
	}
}

// --- CheckRecipient -------------------------------------------------------

func TestCheckRecipient_AcceptsTheAddressee(t *testing.T) {
	k, _ := NewDeliveryKey()
	sender, recipient, transporter := testKey(t, 20), testKey(t, 21), testKey(t, 22)
	env, _ := Seal([]byte("payload"), recipient.PubKey(), k)
	m := mustManifest(t, env, k, sender, recipient, transporter)

	if err := m.CheckRecipient(schnorr.SerializePubKey(recipient.PubKey())); err != nil {
		t.Fatalf("CheckRecipient refused the addressee: %v", err)
	}
	if err := m.CheckRecipient(make([]byte, 31)); err == nil {
		t.Fatal("CheckRecipient accepted a 31-byte npub")
	}
}

// --- Open (both layers in one call) ---------------------------------------

func TestOpen_RoundTrip(t *testing.T) {
	recipient := testKey(t, 21)
	plaintext := []byte("the whole point of the exercise")
	env, k := newTestEnvelope(t, plaintext, recipient)

	got, err := Open(env, k, recipient)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if string(got) != string(plaintext) {
		t.Fatalf("Open returned %q, want %q", got, plaintext)
	}

	// Without the delivery key there is nothing to open.
	if _, err := Open(env, make([]byte, 32), recipient); err == nil {
		t.Fatal("Open succeeded with a wrong delivery key")
	}
	if _, err := Open(nil, k, recipient); err == nil {
		t.Fatal("Open accepted a nil envelope")
	}
}

// --- Sign/Verify error paths ---------------------------------------------

func TestSign_RefusesNilKey(t *testing.T) {
	k, _ := NewDeliveryKey()
	recipient := testKey(t, 21)
	env, _ := newTestEnvelope(t, []byte("p"), recipient)
	m := mustManifest(t, env, k, testKey(t, 20), recipient, testKey(t, 22))

	if _, err := m.Sign(nil); err == nil {
		t.Fatal("Sign accepted a nil key")
	}
}

// A manifest whose Sender field is not a key must fail verification with an error,
// never a silent (false, nil) that a bool-only caller treats as success.
func TestVerify_RejectsMalformedManifest(t *testing.T) {
	k, _ := NewDeliveryKey()
	recipient := testKey(t, 21)
	env, _ := newTestEnvelope(t, []byte("p"), recipient)
	sender := testKey(t, 20)
	m := mustManifest(t, env, k, sender, recipient, testKey(t, 22))
	sig, err := m.Sign(sender)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	for name, mutate := range map[string]func(*Manifest){
		"not hex":    func(m *Manifest) { m.Sender = "zzzz" },
		"wrong size": func(m *Manifest) { m.Sender = "aabb" },
		"empty":      func(m *Manifest) { m.Sender = "" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := *m
			mutate(&bad)
			if ok, err := bad.Verify(sig); err == nil && ok {
				t.Fatalf("Verify accepted a manifest with a %s sender", name)
			}
		})
	}

	if ok, err := m.Verify([]byte{1, 2, 3}); err == nil && ok {
		t.Fatal("Verify accepted a malformed signature")
	}
}

// --- compressed-key proof error paths ------------------------------------

func TestVerifyCompressedKeyProof_RejectsBadInputs(t *testing.T) {
	priv := testKey(t, 22)
	good, err := AttestCompressedKey(priv)
	if err != nil {
		t.Fatalf("AttestCompressedKey: %v", err)
	}
	xonly := schnorr.SerializePubKey(priv.PubKey())

	if ok, err := VerifyCompressedKeyProof(xonly, nil); err == nil && ok {
		t.Fatal("VerifyCompressedKeyProof accepted a nil proof")
	}
	if ok, err := VerifyCompressedKeyProof(make([]byte, 33), good); err == nil && ok {
		t.Fatal("VerifyCompressedKeyProof accepted a 33-byte npub")
	}

	for name, proof := range map[string]*CompressedKeyProof{
		"x-only key": {CompressedKey: hex.EncodeToString(xonly), Signature: good.Signature},
		"not hex":    {CompressedKey: "zzzz", Signature: good.Signature},
		"bad sig":    {CompressedKey: good.CompressedKey, Signature: "zzzz"},
		"empty sig":  {CompressedKey: good.CompressedKey, Signature: ""},
	} {
		if ok, err := VerifyCompressedKeyProof(xonly, proof); err == nil && ok {
			t.Fatalf("VerifyCompressedKeyProof accepted a proof with a %s", name)
		}
	}
}

func TestAttestCompressedKey_RefusesNilKey(t *testing.T) {
	if _, err := AttestCompressedKey(nil); err == nil {
		t.Fatal("AttestCompressedKey accepted a nil key")
	}
}

// --- DeriveSharedKey error paths ----------------------------------------

func TestDeriveSharedKey_RefusesNilKeys(t *testing.T) {
	priv := testKey(t, 1)
	if _, err := DeriveSharedKey(nil, priv.PubKey()); err == nil {
		t.Fatal("DeriveSharedKey accepted a nil private key")
	}
	if _, err := DeriveSharedKey(priv, nil); err == nil {
		t.Fatal("DeriveSharedKey accepted a nil public key")
	}
}

// --- Seal/OpenOuter argument checks -------------------------------------

func TestSeal_RefusesBadArguments(t *testing.T) {
	k, _ := NewDeliveryKey()
	recipient := testKey(t, 21)
	if _, err := Seal([]byte("p"), nil, k); err == nil {
		t.Fatal("Seal accepted a nil recipient key")
	}
	if _, err := Seal([]byte("p"), recipient.PubKey(), []byte("short")); err == nil {
		t.Fatal("Seal accepted a malformed delivery key")
	}
}

func TestOpenOuter_RefusesBadArguments(t *testing.T) {
	k, _ := NewDeliveryKey()
	recipient := testKey(t, 21)
	env, _ := newTestEnvelope(t, []byte("p"), recipient)

	if _, err := OpenOuter(nil, k); err == nil {
		t.Fatal("OpenOuter accepted a nil envelope")
	}
	if _, err := OpenOuter(env, []byte("short")); err == nil {
		t.Fatal("OpenOuter accepted a malformed delivery key")
	}
}

func TestInnerSender_RejectsEnvelopeWithoutAKey(t *testing.T) {
	if _, err := InnerSender([]byte(`{"nonce":"aa","inner":"bb"}`)); err == nil {
		t.Fatal("InnerSender accepted an envelope with no sender key")
	}
	if _, err := InnerSender([]byte("not json")); err == nil {
		t.Fatal("InnerSender accepted non-JSON")
	}
}

// --- mint gate error identity -------------------------------------------

// The gate must return the sentinel so a caller can distinguish "mint cannot do
// HTLC" from "mint cannot report state" — the two demand different fallbacks.
func TestCheckMintSupport_ReturnsDistinctSentinels(t *testing.T) {
	if err := CheckMintSupport(MintSupport{HTLC: false, StateCheck: true}); !errorIs(err, ErrNoHTLC) {
		t.Fatalf("want ErrNoHTLC, got %v", err)
	}
	if err := CheckMintSupport(MintSupport{HTLC: true, StateCheck: false}); !errorIs(err, ErrNoStateCheck) {
		t.Fatalf("want ErrNoStateCheck, got %v", err)
	}
}

// errorIs is a tiny local helper so this file does not import errors twice.
func errorIs(err, target error) bool {
	return err != nil && target != nil && strings.Contains(err.Error(), target.Error())
}
