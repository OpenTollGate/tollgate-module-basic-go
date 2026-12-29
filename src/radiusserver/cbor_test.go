package radiusserver

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

// --- test constructors for the CBOR tree ---

func cborUint(u uint64) *cborValue  { return &cborValue{major: cborMajorUint, uint: u} }
func cborBytes(b []byte) *cborValue { return &cborValue{major: cborMajorBytes, bytes: b} }
func cborText(s string) *cborValue  { return &cborValue{major: cborMajorText, text: s} }
func cborArray(items ...*cborValue) *cborValue {
	return &cborValue{major: cborMajorArray, array: items}
}
func cborMap(pairs ...cborPair) *cborValue {
	return &cborValue{major: cborMajorMap, pairs: pairs}
}
func pair(key string, val *cborValue) cborPair {
	return cborPair{key: cborText(key), val: val}
}

// roundTrip encodes and decodes a value, asserting the tree is preserved.
func roundTrip(t *testing.T, v *cborValue) *cborValue {
	t.Helper()
	encoded := v.appendTo(nil)
	decoded, err := decodeCBOR(encoded)
	if err != nil {
		t.Fatalf("decodeCBOR(%x): %v", encoded, err)
	}
	reencoded := decoded.appendTo(nil)
	if !bytes.Equal(encoded, reencoded) {
		t.Fatalf("encoding is not stable:\n first %x\nsecond %x", encoded, reencoded)
	}
	return decoded
}

func TestCBORUintHeadEncodings(t *testing.T) {
	// Every argument width: direct, 1, 2, 4 and 8 octets.
	for _, u := range []uint64{0, 1, 23, 24, 25, 0xff, 0x100, 0xffff, 0x10000, 0xffffffff, 0x100000000, ^uint64(0)} {
		v := roundTrip(t, cborUint(u))
		if v.major != cborMajorUint || v.uint != u {
			t.Fatalf("uint round trip: got %d, want %d", v.uint, u)
		}
	}
	// The shortest form must be chosen: 23 is one octet, 24 is two.
	if n := len(cborUint(23).appendTo(nil)); n != 1 {
		t.Fatalf("uint 23 encoded in %d octets, want 1", n)
	}
	if n := len(cborUint(24).appendTo(nil)); n != 2 {
		t.Fatalf("uint 24 encoded in %d octets, want 2", n)
	}
	if n := len(cborUint(0x100).appendTo(nil)); n != 3 {
		t.Fatalf("uint 256 encoded in %d octets, want 3", n)
	}
	if n := len(cborUint(0x10000).appendTo(nil)); n != 5 {
		t.Fatalf("uint 65536 encoded in %d octets, want 5", n)
	}
	if n := len(cborUint(0x100000000).appendTo(nil)); n != 9 {
		t.Fatalf("uint 2^32 encoded in %d octets, want 9", n)
	}
}

func TestCBORStringAndBytesLengths(t *testing.T) {
	for _, n := range []int{0, 1, 23, 24, 255, 256, 65536} {
		text := roundTrip(t, cborText(strings.Repeat("s", n)))
		if text.major != cborMajorText || len(text.text) != n {
			t.Fatalf("text round trip: got %d octets, want %d", len(text.text), n)
		}
		b := roundTrip(t, cborBytes(make([]byte, n)))
		if b.major != cborMajorBytes || len(b.bytes) != n {
			t.Fatalf("bytes round trip: got %d octets, want %d", len(b.bytes), n)
		}
	}
}

func TestCBORNestingAndKeyOrder(t *testing.T) {
	// Key order is deliberately NOT sorted: compaction is a surgical edit and
	// must not reshuffle what the mint signed off on.
	root := cborMap(
		pair("z-last", cborUint(1)),
		pair("a-first", cborArray(cborUint(1), cborMap(pair("k", cborText("v"))))),
	)
	decoded := roundTrip(t, root)
	if decoded.pairs[0].key.text != "z-last" || decoded.pairs[1].key.text != "a-first" {
		t.Fatal("map key order was not preserved")
	}
	nested, ok := decoded.mapGet("a-first")
	if !ok || nested.major != cborMajorArray || len(nested.array) != 2 {
		t.Fatalf("nested array mismatch: %+v", nested)
	}
	if v, ok := nested.array[1].mapGet("k"); !ok || v.text != "v" {
		t.Fatal("nested map lookup failed")
	}
	if _, ok := decoded.mapGet("absent"); ok {
		t.Fatal("mapGet found a key that was never set")
	}
}

func TestCBORMapGetAndDeleteOnNonMaps(t *testing.T) {
	var nilValue *cborValue
	if _, ok := nilValue.mapGet("m"); ok {
		t.Fatal("mapGet on a nil value found a key")
	}
	if nilValue.mapDelete("m") {
		t.Fatal("mapDelete on a nil value reported a removal")
	}
	text := cborText("not-a-map")
	if _, ok := text.mapGet("m"); ok {
		t.Fatal("mapGet on a text value found a key")
	}
	if text.mapDelete("m") {
		t.Fatal("mapDelete on a text value reported a removal")
	}

	// A map whose key is not text is ignored by both helpers, and deleting an
	// absent key reports false.
	m := cborMap(cborPair{key: cborUint(1), val: cborUint(2)})
	if _, ok := m.mapGet("1"); ok {
		t.Fatal("mapGet matched a non-text key")
	}
	if m.mapDelete("1") {
		t.Fatal("mapDelete matched a non-text key")
	}
	if m.mapDelete("absent") {
		t.Fatal("mapDelete reported removing an absent key")
	}

	// Duplicate keys are all removed.
	dup := cborMap(pair("d", cborUint(1)), pair("keep", cborUint(2)), pair("d", cborUint(3)))
	if !dup.mapDelete("d") {
		t.Fatal("mapDelete did not report a removal")
	}
	if len(dup.pairs) != 1 || dup.pairs[0].key.text != "keep" {
		t.Fatalf("mapDelete left %+v", dup.pairs)
	}
}

func TestCBORDecodeErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		raw  []byte
	}{
		{"empty input", nil},
		{"truncated 1-octet argument", []byte{0x18}},
		{"truncated 2-octet argument", []byte{0x19, 0x01}},
		{"truncated 4-octet argument", []byte{0x1a, 0x01, 0x02}},
		{"truncated 8-octet argument", []byte{0x1b, 0x01, 0x02, 0x03}},
		{"indefinite byte string", []byte{0x5f}},
		{"indefinite array", []byte{0x9f}},
		{"indefinite map", []byte{0xbf}},
		{"reserved additional info 28", []byte{0x1c}},
		{"reserved additional info 29", []byte{0x1d}},
		{"reserved additional info 30", []byte{0x1e}},
		{"negative integers unsupported", []byte{0x20}},
		{"tags unsupported", []byte{0xc0}},
		{"floats and simple values unsupported", []byte{0xf9, 0x00, 0x00}},
		{"trailing octets", []byte{0x01, 0x02}},
		{"byte string longer than input", []byte{0x44, 0x01}},
		{"text longer than input", []byte{0x64, 0x61}},
		{"huge declared byte string", []byte{0x5b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
		{"array longer than input", []byte{0x82, 0x01}},
		{"forged huge array length", []byte{0x9b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
		{"declared map length exceeds input", []byte{0xa2, 0x01}},
		{"map missing its value", []byte{0xa1, 0x61, 0x6d}},
		{"forged huge map length", []byte{0xbb, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
		{"array element malformed", []byte{0x81, 0xff}},
		{"map key malformed", []byte{0xa1, 0xff, 0x00}},
		{"map value malformed", []byte{0xa1, 0x01, 0xff}},
		{"nesting too deep", bytes.Repeat([]byte{0x81}, maxCBORDepth+2)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := decodeCBOR(tt.raw); err == nil {
				t.Fatalf("decodeCBOR(%x) succeeded, want error", tt.raw)
			}
		})
	}
}

// TestCBORNonCanonicalInputAccepted pins that decoding is liberal where the
// spec allows it: a uint encoded with a wider-than-necessary argument still
// decodes to the same value, even though our encoder always emits the
// shortest form.
func TestCBORNonCanonicalInputAccepted(t *testing.T) {
	v, err := decodeCBOR([]byte{0x1b, 0, 0, 0, 0, 0, 0, 0, 7})
	if err != nil {
		t.Fatalf("decodeCBOR: %v", err)
	}
	if v.uint != 7 {
		t.Fatalf("got %d, want 7", v.uint)
	}
	if n := len(v.appendTo(nil)); n != 1 {
		t.Fatalf("re-encoding did not minimize: %d octets", n)
	}
}

func FuzzDecodeCBOR(f *testing.F) {
	f.Add([]byte{0xa1, 0x61, 0x6d, 0x01})
	f.Add([]byte{0x9f, 0xff})
	f.Add([]byte{})
	f.Add(func() []byte {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(cdkV4SingleProof[len(TokenV4Prefix):], "="))
		if err != nil {
			panic(err)
		}
		return b
	}())

	f.Fuzz(func(t *testing.T, raw []byte) {
		v, err := decodeCBOR(raw)
		if err != nil {
			return
		}
		// Anything accepted must re-encode and decode again, stably.
		reencoded := v.appendTo(nil)
		again, err := decodeCBOR(reencoded)
		if err != nil {
			t.Fatalf("re-encoded value would not decode: %v", err)
		}
		if !bytes.Equal(reencoded, again.appendTo(nil)) {
			t.Fatal("encoding is not stable across round trips")
		}
	})
}
