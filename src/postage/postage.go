// Package postage implements the wire format for paying a transporter on
// delivery of a payload, using a Cashu NUT-14 hashlock as the payment and the
// delivery key as the coin's preimage.
//
// # What this buys
//
// The provider is paid only by claiming the lock, and claiming requires
// revealing the delivery key. The recipient can read the payload only once that
// key exists. So the payer's money is released by an act that also makes the
// payload readable, and neither side has to trust the other's counter.
//
// # What this does NOT buy
//
// It does not make *delivery of bytes* atomic, and no tag combination can.
// Atomicity over a hashlock needs the transferred item to be recorded at a mint;
// a ciphertext handed to a recipient is not. See "The exact theorem, pinned" in
// https://felixfelix-bot.github.io/fips-paid-exit-thoughts/who-holds-the-key.html
//
// It also does not survive a provider that forwards the ciphertext and never
// claims: the payer's refund destroys the delivery, leaving the recipient with
// bytes it can never read. That failure is inherent to putting the key inside
// the lock, and it is documented rather than hidden.
//
// # Layering
//
// The payload is wrapped twice. The inner layer is sealed to the recipient's own
// key so only the recipient can ever read it. The outer layer is sealed under a
// throwaway delivery key whose hash is the hashlock. Publishing the delivery key
// therefore reveals a box, not a plaintext — which is what makes it safe for the
// key to become public when the provider claims.
package postage

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/OpenTollGate/gonuts-tollgate/crypto"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// DeliveryKeyLen is the length of a delivery key in bytes. It is also the length
// NUT-14 requires for a preimage: the spec treats the hash lock and the preimage
// as 32-byte data encoded as 64-character hex.
const DeliveryKeyLen = 32

var (
	// ErrNoHTLC reports a mint that does not advertise NUT-14.
	ErrNoHTLC = errors.New("mint does not advertise NUT-14 (HTLC); a lock built here would be anyone-can-spend")
	// ErrNoStateCheck reports a mint that does not advertise NUT-07, without
	// which the preimage is not retrievable and the claim is not public.
	ErrNoStateCheck = errors.New("mint does not advertise NUT-07 (state check); the claim would not publish the delivery key")
)

// NewDeliveryKey returns a fresh random delivery key.
//
// One key, one lock. Never reuse a delivery key across two payloads: the first
// claim would publish the key for both.
func NewDeliveryKey() ([]byte, error) {
	k := make([]byte, DeliveryKeyLen)
	if _, err := rand.Read(k); err != nil {
		return nil, fmt.Errorf("postage: generating a delivery key: %w", err)
	}
	return k, nil
}

// Hashlock returns the hex SHA-256 of the delivery key — the value that goes in
// NUT-14's Secret.data.
func Hashlock(k []byte) (string, error) {
	if len(k) != DeliveryKeyLen {
		return "", fmt.Errorf("postage: delivery key is %d bytes, want %d", len(k), DeliveryKeyLen)
	}
	sum := sha256.Sum256(k)
	return hex.EncodeToString(sum[:]), nil
}

// LockSpec is what the recipient needs to build the NUT-14 lock. It is separate
// from the delivery key because the tags are policy, not key material.
type LockSpec struct {
	// TransporterCompressed is the 33-byte compressed key allowed to claim, in
	// hex. Not an npub: NUT-11 rejects an x-only lock as a malformed compressed
	// key. Obtain it with AttestCompressedKey and check it with
	// VerifyCompressedKeyProof.
	TransporterCompressed string
	// RefundCompressed is the key that may reclaim after Locktime, in hex.
	//
	// It is NOT optional. NUT-14's sender pathway reverts the lock to the keys
	// in the refund tag; with no refund tag an expired lock is
	// anyone-can-spend, which is a gift to the first observer rather than a
	// refund to the payer.
	RefundCompressed string
	// Locktime is the unix second after which the refund pathway opens.
	Locktime int64
}

// Validate refuses a spec that would produce a dangerous lock.
func (s LockSpec) Validate() error {
	for name, key := range map[string]string{
		"transporter": s.TransporterCompressed,
		"refund":      s.RefundCompressed,
	} {
		raw, err := hex.DecodeString(key)
		if err != nil {
			return fmt.Errorf("postage: %s key is not hex: %w", name, err)
		}
		if len(raw) != 33 {
			return fmt.Errorf("postage: %s key is %d bytes, want the 33 NUT-11 requires", name, len(raw))
		}
		if raw[0] != 0x02 && raw[0] != 0x03 {
			return fmt.Errorf("postage: %s key prefix is 0x%02x, want 0x02 or 0x03", name, raw[0])
		}
	}
	if s.Locktime <= 0 {
		return errors.New("postage: locktime must be a positive unix second")
	}
	return nil
}

// BuildSecret returns the serialized NUT-14 Secret for a lock on this delivery
// key, in the shape the spec documents: a well-known kind, a random nonce, the
// hash lock in data, and the P2PK tags the mint enforces.
//
// The nonce is random so two locks on the same key hash are distinct proofs and
// the Y values differ; reusing a nonce across locks would let one proof's spend
// state leak into another's.
func BuildSecret(k []byte, spec LockSpec) (string, error) {
	if err := spec.Validate(); err != nil {
		return "", err
	}
	hash, err := Hashlock(k)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("postage: secret nonce: %w", err)
	}
	secret := []any{
		"HTLC",
		map[string]any{
			"nonce": hex.EncodeToString(nonce),
			"data":  hash,
			"tags": [][]string{
				{"pubkeys", spec.TransporterCompressed},
				{"refund", spec.RefundCompressed},
				{"locktime", fmt.Sprintf("%d", spec.Locktime)},
			},
		},
	}
	out, err := json.Marshal(secret)
	if err != nil {
		return "", fmt.Errorf("postage: encoding the secret: %w", err)
	}
	return string(out), nil
}

// LockY returns the NUT-07 lookup key for a serialized lock secret:
// hex(hash_to_curve(secret)), as the compressed 33-byte point.
//
// NUT-07 is queried by Y, and Y is derived from the *secret*, not from the
// preimage. A manifest that carried SHA256(k) here instead would give the
// recipient a value no mint would ever answer for, and the reveal would be
// unobservable. Passing the secret keeps the two from drifting.
func LockY(secret string) (string, error) {
	if secret == "" {
		return "", errors.New("postage: LockY needs a serialized secret")
	}
	y, err := crypto.HashToCurve([]byte(secret))
	if err != nil {
		return "", fmt.Errorf("postage: hash_to_curve of the lock secret: %w", err)
	}
	return hex.EncodeToString(y.SerializeCompressed()), nil
}

// Envelope is what travels over the wire: the doubly sealed payload plus the
// nonce its outer layer was sealed with. It carries no key material.
type Envelope struct {
	// Outer is the AEAD ciphertext of the inner layer.
	Outer []byte `json:"outer"`
	// Nonce is the outer layer's ChaCha20-Poly1305 nonce.
	Nonce []byte `json:"nonce"`
}

// PayloadHash returns the hex SHA-256 of the outer ciphertext, which is what the
// sender signs and the recipient recomputes. The recipient can compute it the
// instant the bytes arrive, before any key is known.
func (e *Envelope) PayloadHash() string {
	sum := sha256.Sum256(e.Outer)
	return hex.EncodeToString(sum[:])
}

// innerEnvelope is the plaintext of the outer layer: the recipient-sealed inner
// ciphertext and what is needed to open it. A struct rather than a
// length-prefixed concatenation so a future version can add a field without
// ambiguity.
type innerEnvelope struct {
	Nonce []byte `json:"nonce"`
	Inner []byte `json:"inner"`
	// SenderXOnly is the ephemeral key the inner layer was sealed from, so the
	// recipient can open it without a separate lookup.
	SenderXOnly []byte `json:"sender_xonly"`
}

// sharedKey derives an AEAD key from an ECDH shared secret and a label, so the
// outer and inner layers never share a key.
func sharedKey(shared []byte, label string) ([]byte, error) {
	r := hkdf.New(sha256.New, shared, nil, []byte("tollgate-postage/v1/"+label))
	key := make([]byte, chacha20poly1305.KeySize)
	if _, err := r.Read(key); err != nil {
		return nil, fmt.Errorf("postage: deriving the %s key: %w", label, err)
	}
	return key, nil
}

// DeriveSharedKey returns the ECDH shared secret between priv and peerPub.
//
// This is the channel-binding primitive: the sender and the recipient need a
// shared secret to seal the inner layer, and the recipient's key is already
// known before the payload is sent. Both sides derive the same value; a third
// party does not.
//
// The raw point is an input to a KDF at every call site — it is never used as a
// key directly, which is what the secp256k1 documentation requires.
func DeriveSharedKey(priv *btcec.PrivateKey, peerPub *btcec.PublicKey) ([]byte, error) {
	if priv == nil || peerPub == nil {
		return nil, errors.New("postage: DeriveSharedKey needs both keys")
	}
	return btcec.GenerateSharedSecret(priv, peerPub), nil
}

// outerKey derives the outer-layer key from the delivery key. No ECDH here: the
// recipient must be able to open the outer layer from k alone, so the secret has
// to be k itself.
func outerKey(k []byte) ([32]byte, error) {
	if len(k) != DeliveryKeyLen {
		return [32]byte{}, fmt.Errorf("postage: delivery key is %d bytes, want %d", len(k), DeliveryKeyLen)
	}
	return sha256.Sum256(append([]byte("tollgate-postage/v1/outer"), k...)), nil
}

// Seal wraps plaintext in the two layers.
//
// The inner layer is sealed to recipientPub; the outer is sealed under k, whose
// hash is the value the sender puts in the NUT-14 lock and in the manifest.
func Seal(plaintext []byte, recipientPub *btcec.PublicKey, k []byte) (*Envelope, error) {
	if recipientPub == nil {
		return nil, errors.New("postage: Seal needs a recipient public key")
	}
	key, err := outerKey(k)
	if err != nil {
		return nil, err
	}

	outerNonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(outerNonce); err != nil {
		return nil, fmt.Errorf("postage: outer nonce: %w", err)
	}
	outerAEAD, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return nil, fmt.Errorf("postage: outer AEAD: %w", err)
	}

	// Inner layer: sealed from a per-message ephemeral, so the ciphertext is not
	// linkable to a long-term key by inspection.
	eph, err := btcec.NewPrivateKey()
	if err != nil {
		return nil, fmt.Errorf("postage: ephemeral key: %w", err)
	}
	innerNonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(innerNonce); err != nil {
		return nil, fmt.Errorf("postage: inner nonce: %w", err)
	}
	shared, err := DeriveSharedKey(eph, recipientPub)
	if err != nil {
		return nil, err
	}
	innerK, err := sharedKey(shared, "inner")
	if err != nil {
		return nil, err
	}
	innerAEAD, err := chacha20poly1305.NewX(innerK)
	if err != nil {
		return nil, fmt.Errorf("postage: inner AEAD: %w", err)
	}
	innerCT := innerAEAD.Seal(nil, innerNonce, plaintext, nil)

	innerBytes, err := json.Marshal(innerEnvelope{
		Nonce:       innerNonce,
		Inner:       innerCT,
		SenderXOnly: schnorr.SerializePubKey(eph.PubKey()),
	})
	if err != nil {
		return nil, fmt.Errorf("postage: encoding the inner envelope: %w", err)
	}

	return &Envelope{
		Outer: outerAEAD.Seal(nil, outerNonce, innerBytes, nil),
		Nonce: outerNonce,
	}, nil
}

// OpenOuter removes the outer layer, returning the recipient-sealed inner layer.
// It succeeds with the delivery key and nothing else — this is the operation the
// provider performs to claim, and the operation that becomes possible for
// everybody the moment it does.
func OpenOuter(env *Envelope, k []byte) ([]byte, error) {
	if env == nil {
		return nil, errors.New("postage: OpenOuter on a nil envelope")
	}
	key, err := outerKey(k)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return nil, fmt.Errorf("postage: outer AEAD: %w", err)
	}
	inner, err := aead.Open(nil, env.Nonce, env.Outer, nil)
	if err != nil {
		return nil, fmt.Errorf("postage: opening the outer layer: %w", err)
	}
	return inner, nil
}

// OpenInner removes the inner layer with the recipient's long-term key,
// returning the plaintext.
func OpenInner(innerBytes []byte, recipientPriv *btcec.PrivateKey, senderPub *btcec.PublicKey) ([]byte, error) {
	if recipientPriv == nil || senderPub == nil {
		return nil, errors.New("postage: OpenInner needs both keys")
	}
	var inner innerEnvelope
	if err := json.Unmarshal(innerBytes, &inner); err != nil {
		return nil, fmt.Errorf("postage: decoding the inner envelope: %w", err)
	}
	shared, err := DeriveSharedKey(recipientPriv, senderPub)
	if err != nil {
		return nil, err
	}
	key, err := sharedKey(shared, "inner")
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("postage: inner AEAD: %w", err)
	}
	pt, err := aead.Open(nil, inner.Nonce, inner.Inner, nil)
	if err != nil {
		return nil, fmt.Errorf("postage: opening the inner layer: %w", err)
	}
	return pt, nil
}

// InnerSender returns the ephemeral public key carried by the inner layer, so
// the recipient can open it without a separate lookup.
func InnerSender(innerBytes []byte) (*btcec.PublicKey, error) {
	var inner innerEnvelope
	if err := json.Unmarshal(innerBytes, &inner); err != nil {
		return nil, fmt.Errorf("postage: decoding the inner envelope: %w", err)
	}
	if len(inner.SenderXOnly) == 0 {
		return nil, errors.New("postage: inner envelope carries no sender key")
	}
	return schnorr.ParsePubKey(inner.SenderXOnly)
}

// Open removes both layers in one call, for a recipient that already has the
// delivery key and its own private key.
func Open(env *Envelope, k []byte, recipientPriv *btcec.PrivateKey) ([]byte, error) {
	innerBytes, err := OpenOuter(env, k)
	if err != nil {
		return nil, err
	}
	senderPub, err := InnerSender(innerBytes)
	if err != nil {
		return nil, err
	}
	return OpenInner(innerBytes, recipientPriv, senderPub)
}

// Price is the price the recipient locks, carried in the manifest so both sides
// agree on what the payload costs before anything is paid.
type Price struct {
	Msat uint64 `json:"msat"`
	Mint string `json:"mint"`
	Unit string `json:"unit"`
}

// Manifest is the sender's signed statement about a payload. The recipient
// verifies it BEFORE funding the lock, which is what makes the ordering safe: it
// knows the bytes are the sender's, and what they should cost, before its money
// is committed.
//
// Every field below is covered by the signature. A field that is not signed can be
// rewritten in flight by the transporter.
type Manifest struct {
	PayloadHash string `json:"payload_hash"`
	KeyHash     string `json:"key_hash"`
	LockY       string `json:"lock_y"`
	Length      uint64 `json:"length"`
	Sender      string `json:"sender"`
	Recipient   string `json:"recipient"`
	Transporter string `json:"transporter"`
	Price       Price  `json:"price"`
	Locktime    int64  `json:"locktime"`
	Binding     string `json:"binding"`
}

// NewManifest builds a manifest from an envelope, the delivery key, and the lock
// the recipient is expected to fund.
//
// LockY is derived from the serialized secret in spec, because NUT-07 answers
// for hash_to_curve(secret) and nothing else.
func NewManifest(
	env *Envelope,
	k []byte,
	spec LockSpec,
	senderPub, recipientPub, transporterPub *btcec.PublicKey,
	price Price,
	binding string,
) (*Manifest, error) {
	if env == nil {
		return nil, errors.New("postage: NewManifest on a nil envelope")
	}
	keyHash, err := Hashlock(k)
	if err != nil {
		return nil, err
	}
	secret, err := BuildSecret(k, spec)
	if err != nil {
		return nil, err
	}
	y, err := LockY(secret)
	if err != nil {
		return nil, err
	}
	if senderPub == nil || recipientPub == nil || transporterPub == nil {
		return nil, errors.New("postage: NewManifest needs sender, recipient and transporter keys")
	}
	return &Manifest{
		PayloadHash: env.PayloadHash(),
		KeyHash:     keyHash,
		LockY:       y,
		Length:      uint64(len(env.Outer)),
		Sender:      hex.EncodeToString(schnorr.SerializePubKey(senderPub)),
		Recipient:   hex.EncodeToString(schnorr.SerializePubKey(recipientPub)),
		Transporter: hex.EncodeToString(schnorr.SerializePubKey(transporterPub)),
		Price:       price,
		Locktime:    spec.Locktime,
		Binding:     binding,
	}, nil
}

// verificationInput returns the canonical bytes the sender signs. It is
// deterministic: the struct's field order fixes the JSON, and every field is a
// value type, so two calls on the same manifest always agree.
func (m *Manifest) verificationInput() ([]byte, error) {
	// The domain tag makes a manifest signature unusable as a signature over
	// anything else signed with the same key.
	return json.Marshal(struct {
		Domain string `json:"domain"`
		*Manifest
	}{Domain: "tollgate-postage/v1/manifest", Manifest: m})
}

// Sign returns the sender's BIP-340 Schnorr signature over the manifest.
//
// The x-only npub signs directly: no 33-byte form is needed on this side, which is
// why the x-only gap only bites when the npub is used as a *lock* key.
func (m *Manifest) Sign(sender *btcec.PrivateKey) ([]byte, error) {
	if sender == nil {
		return nil, errors.New("postage: Sign needs a sender key")
	}
	input, err := m.verificationInput()
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(input)
	sig, err := schnorr.Sign(sender, digest[:])
	if err != nil {
		return nil, fmt.Errorf("postage: signing the manifest: %w", err)
	}
	return sig.Serialize(), nil
}

// Verify checks the signature against the manifest's own Sender field.
//
// A signature that is well-formed but wrong is an error, never (false, nil): a
// caller that only tests the bool would otherwise treat a forgery as valid.
func (m *Manifest) Verify(sig []byte) (bool, error) {
	xonly, err := hex.DecodeString(m.Sender)
	if err != nil {
		return false, fmt.Errorf("postage: manifest sender is not hex: %w", err)
	}
	pub, err := schnorr.ParsePubKey(xonly)
	if err != nil {
		return false, fmt.Errorf("postage: manifest sender is not an x-only key: %w", err)
	}
	input, err := m.verificationInput()
	if err != nil {
		return false, err
	}
	digest := sha256.Sum256(input)
	parsed, err := schnorr.ParseSignature(sig)
	if err != nil {
		return false, fmt.Errorf("postage: malformed signature: %w", err)
	}
	if !parsed.Verify(digest[:], pub) {
		return false, errors.New("postage: manifest signature does not match its sender")
	}
	return true, nil
}

// CheckAgainst verifies that the manifest describes this exact envelope. It does
// not check the signature; call Verify for that.
//
// Together the two are what the recipient runs before committing money: the bytes
// are the sender's, they are unmodified, and this is the payload the sender meant
// to send.
func (m *Manifest) CheckAgainst(env *Envelope) error {
	if env == nil {
		return errors.New("postage: CheckAgainst on a nil envelope")
	}
	if got := env.PayloadHash(); got != m.PayloadHash {
		return fmt.Errorf("postage: manifest payload hash %s does not match the ciphertext %s", m.PayloadHash, got)
	}
	if m.Length != uint64(len(env.Outer)) {
		return fmt.Errorf("postage: manifest length %d does not match the ciphertext length %d", m.Length, len(env.Outer))
	}
	return nil
}

// CheckRecipient refuses a manifest addressed to somebody else. Without this the
// binding is decorative: a transporter could hand the same payload to a different
// recipient and let it fund a lock.
func (m *Manifest) CheckRecipient(recipientXOnly []byte) error {
	if len(recipientXOnly) != 32 {
		return fmt.Errorf("postage: npub is %d bytes, want the 32 x-only bytes", len(recipientXOnly))
	}
	if m.Recipient != hex.EncodeToString(recipientXOnly) {
		return errors.New("postage: manifest is addressed to a different recipient")
	}
	return nil
}

// --- the compressed-key proof ---------------------------------------------

// CompressedKeyProof carries the 33-byte key NUT-11 requires together with a
// signature proving it is the same secret as the advertised x-only npub.
//
// This closes a real hole rather than a theoretical one: an npub is x-only and has
// no parity bit, so NUT-11 rejects it as a malformed compressed key. If the
// compressed key is accepted on trust, a sender can embed a key the transporter
// cannot spend, watch the payload carried, and then take the refund.
type CompressedKeyProof struct {
	CompressedKey string `json:"compressed_key"`
	Signature     string `json:"signature"`
}

// compressedKeyInput builds the signed message: a domain tag plus the full 33-byte
// key, so the signature commits to the parity bit — exactly the bit the npub lacks.
func compressedKeyInput(compressedHex string) ([]byte, error) {
	raw, err := hex.DecodeString(compressedHex)
	if err != nil {
		return nil, fmt.Errorf("postage: compressed key is not hex: %w", err)
	}
	if len(raw) != 33 {
		return nil, fmt.Errorf("postage: compressed key is %d bytes, want 33", len(raw))
	}
	if raw[0] != 0x02 && raw[0] != 0x03 {
		return nil, fmt.Errorf("postage: compressed key prefix is 0x%02x, want 0x02 or 0x03", raw[0])
	}
	return append([]byte("tollgate-postage/v1/compressed-key:"), raw...), nil
}

// AttestCompressedKey produces the proof for a key's owner.
func AttestCompressedKey(priv *btcec.PrivateKey) (*CompressedKeyProof, error) {
	if priv == nil {
		return nil, errors.New("postage: AttestCompressedKey needs a key")
	}
	compressed := hex.EncodeToString(priv.PubKey().SerializeCompressed())
	input, err := compressedKeyInput(compressed)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(input)
	sig, err := schnorr.Sign(priv, digest[:])
	if err != nil {
		return nil, fmt.Errorf("postage: signing the compressed key: %w", err)
	}
	return &CompressedKeyProof{
		CompressedKey: compressed,
		Signature:     hex.EncodeToString(sig.Serialize()),
	}, nil
}

// VerifyCompressedKeyProof checks the proof against the x-only npub it is supposed
// to belong to, and returns the 33-byte key to use in the lock.
func VerifyCompressedKeyProof(xonlyNpub []byte, proof *CompressedKeyProof) (bool, error) {
	if proof == nil {
		return false, errors.New("postage: nil compressed-key proof")
	}
	if len(xonlyNpub) != 32 {
		return false, fmt.Errorf("postage: npub is %d bytes, want the 32 x-only bytes", len(xonlyNpub))
	}
	input, err := compressedKeyInput(proof.CompressedKey)
	if err != nil {
		return false, err
	}
	raw, err := hex.DecodeString(proof.CompressedKey)
	if err != nil {
		return false, fmt.Errorf("postage: compressed key is not hex: %w", err)
	}
	// The x-coordinate must equal the npub — otherwise the proof binds a key that
	// is not the advertised identity at all.
	if !bytes.Equal(raw[1:], xonlyNpub) {
		return false, errors.New("postage: compressed key's x-coordinate does not match the npub")
	}
	pub, err := schnorr.ParsePubKey(xonlyNpub)
	if err != nil {
		return false, fmt.Errorf("postage: npub is not a valid x-only key: %w", err)
	}
	sigBytes, err := hex.DecodeString(proof.Signature)
	if err != nil {
		return false, fmt.Errorf("postage: signature is not hex: %w", err)
	}
	sig, err := schnorr.ParseSignature(sigBytes)
	if err != nil {
		return false, fmt.Errorf("postage: malformed signature: %w", err)
	}
	digest := sha256.Sum256(input)
	if !sig.Verify(digest[:], pub) {
		return false, errors.New("postage: compressed-key proof signature does not match the npub")
	}
	return true, nil
}

// --- recovering the key from the claim ------------------------------------

// htlcWitness is NUT-14's witness shape for a receiver-pathway spend. Only the
// fields this package needs are declared; the mint may carry others.
type htlcWitness struct {
	Preimage   string   `json:"preimage"`
	Signatures []string `json:"signatures"`
}

// ExtractPreimage reads the delivery key out of the witness NUT-07 returned for a
// spent lock, and refuses it unless it hashes to the value the lock commits to.
//
// The hash check is not a formality: without it a provider could publish any 32
// bytes as "the key" and be paid, and a caller would not notice until it failed to
// decrypt. Passing expectedHash is what makes the recovery verifiable.
func ExtractPreimage(witness string, expectedHash [32]byte) ([]byte, error) {
	if witness == "" {
		return nil, errors.New("postage: no witness data — the proof is not spent, or the mint does not return witnesses")
	}
	var w htlcWitness
	if err := json.Unmarshal([]byte(witness), &w); err != nil {
		return nil, fmt.Errorf("postage: witness is not JSON: %w", err)
	}
	if w.Preimage == "" {
		return nil, errors.New("postage: witness carries no preimage (this is not an HTLC spend)")
	}
	preimage, err := hex.DecodeString(w.Preimage)
	if err != nil {
		return nil, fmt.Errorf("postage: preimage is not hex: %w", err)
	}
	if len(preimage) != DeliveryKeyLen {
		return nil, fmt.Errorf("postage: preimage is %d bytes, want %d", len(preimage), DeliveryKeyLen)
	}
	got := sha256.Sum256(preimage)
	if !bytes.Equal(got[:], expectedHash[:]) {
		return nil, errors.New("postage: witness preimage does not hash to the lock's value")
	}
	return preimage, nil
}

// --- mint capability gate -------------------------------------------------

// MintSupport is the subset of /v1/info this package depends on.
type MintSupport struct {
	// HTLC is true when NUT-14 is advertised.
	HTLC bool
	// StateCheck is true when NUT-07 is advertised.
	StateCheck bool
}

// CheckMintSupport refuses a mint that cannot host this payment method.
//
// It returns an error rather than a warning on purpose. NUT-14's own caution is
// that an unsupporting mint may treat such a proof as anyone-can-spend — that is an
// open wallet, not a degraded mode. And without NUT-07 the claim is not observable,
// so the reveal never becomes public and the design degenerates into a promise.
func CheckMintSupport(s MintSupport) error {
	if !s.HTLC {
		return ErrNoHTLC
	}
	if !s.StateCheck {
		return ErrNoStateCheck
	}
	return nil
}
