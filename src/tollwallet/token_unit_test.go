package tollwallet

import (
	"testing"

	"github.com/OpenTollGate/gonuts-tollgate/cashu"
)

// Hashpool issues tokens whose unit is not "sat" but a per-epoch identifier:
//
//	hash_0219004a47ba57c5ab411ac50c223c287ff673385c09141108549da9d413213bbd_1883276439067173
//
// A TollGate gateway that cannot name a token's unit cannot decide whether it
// can price it, so the first question any ehash support has to answer is "what
// unit is this token in". Before this, the port's Token interface did not carry
// the answer at all: it exposed Mint, Amount, Secrets, Serialize and Close, and
// a caller holding a hashpool token had no way to tell it apart from a satoshi
// one except by re-parsing the serialized form itself.
const hashpoolEpochUnit = "hash_0219004a47ba57c5ab411ac50c223c287ff673385c09141108549da9d413213bbd_1883276439067173"

// A v4 token built by the gonuts constructor carries unit "sat" on the wire, so
// the decoded token must report "sat" rather than guessing or defaulting.
func TestDecodedTokenReportsSatoshiUnit(t *testing.T) {
	tok := mustEncodeV4Token(t, "https://mint.example", cashu.Sat, 8)

	serialized, err := tok.Serialize()
	if err != nil {
		t.Fatalf("Serialize: %v", err)
	}

	decoded, err := DecodeToken(serialized)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	defer decoded.Close()

	if got := decoded.Unit(); got != "sat" {
		t.Fatalf("Unit() = %q, want %q", got, "sat")
	}
}

// The unit has to survive a decode of a token the module did not construct.
// A hashpool token arrives over HTTP from the customer's wallet, so the module
// only ever sees the serialized bytes; the constructor's Sat-only check is
// neither on this path nor able to describe the token.
//
// This is built by hand rather than via cashu.NewTokenV4 because that
// constructor refuses any unit but Sat (cashu.ErrInvalidUnit). Decoding has no
// such restriction: TokenV4.Unit is a plain string and cbor.Unmarshal accepts
// whatever the token says. The asymmetry is the whole point — the module can
// read an ehash token today but cannot name its unit, so it cannot price one.
func TestDecodedTokenReportsForeignUnit(t *testing.T) {
	serialized := encodeV4TokenWithRawUnit(t, "https://mint.hashpool.dev", hashpoolEpochUnit, 8)

	decoded, err := DecodeToken(serialized)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	defer decoded.Close()

	if got := decoded.Unit(); got != hashpoolEpochUnit {
		t.Fatalf("Unit() = %q, want %q", got, hashpoolEpochUnit)
	}
}

// A v3 token carries its unit in a plain JSON field, and the legacy "cashuA"
// path is the one the ESP32 firmware can read. It must report the same way.
func TestDecodedV3TokenReportsItsUnit(t *testing.T) {
	serialized := encodeV3TokenWithUnit(t, "https://mint.hashpool.dev", hashpoolEpochUnit, 8)

	decoded, err := DecodeToken(serialized)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	defer decoded.Close()

	if got := decoded.Unit(); got != hashpoolEpochUnit {
		t.Fatalf("Unit() = %q, want %q", got, hashpoolEpochUnit)
	}
}

// An unrecognised unit must be reported verbatim, not normalised to "sat".
// Silently mapping an unknown unit onto satoshi would price an ehash token as
// if it were money, which is exactly the mispricing this interface exists to
// make impossible.
func TestUnknownUnitIsNotCoercedToSat(t *testing.T) {
	const odd = "hash_deadbeef_1"
	serialized := encodeV4TokenWithRawUnit(t, "https://mint.example", odd, 4)

	decoded, err := DecodeToken(serialized)
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	defer decoded.Close()

	if got := decoded.Unit(); got != odd {
		t.Fatalf("Unit() = %q, want the token's own %q", got, odd)
	}
}
