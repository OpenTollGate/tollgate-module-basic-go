package radiusserver

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"testing"
)

// validRequest builds an Access-Request whose Request Authenticator is correct
// for secret (SignResponse with a zero request authenticator computes exactly
// the RFC 2865 §3 Request Authenticator digest).
func validRequest(t *testing.T, secret []byte) []byte {
	t.Helper()
	p := &Packet{Code: CodeAccessRequest, Identifier: 7}
	p.AddAttribute(AttrUserName, []byte("tollgate"))
	p.AddAttribute(AttrCallingStationID, []byte("AA-BB-CC-DD-EE-FF"))
	if err := p.SignResponse([16]byte{}, secret); err != nil {
		t.Fatalf("SignResponse: %v", err)
	}
	raw, err := p.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return raw
}

func TestDecodeRoundTrip(t *testing.T) {
	p := &Packet{Code: CodeAccessRequest, Identifier: 42}
	p.AddAttribute(AttrUserName, []byte("tollgate"))
	p.AddAttribute(AttrCallingStationID, []byte("AA-BB-CC-DD-EE-FF"))
	p.SetUint32(AttrSessionTimeout, 600)
	p.Authenticator[0] = 0xAB

	raw, err := p.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	got, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.Code != p.Code || got.Identifier != p.Identifier || got.Authenticator != p.Authenticator {
		t.Fatalf("header mismatch: got %+v", got)
	}
	if len(got.Attributes) != len(p.Attributes) {
		t.Fatalf("attribute count: got %d, want %d", len(got.Attributes), len(p.Attributes))
	}
	for i := range p.Attributes {
		if got.Attributes[i].Type != p.Attributes[i].Type ||
			!bytes.Equal(got.Attributes[i].Value, p.Attributes[i].Value) {
			t.Fatalf("attribute %d mismatch: %+v", i, got.Attributes[i])
		}
	}
}

func TestDecodeEmptyAttributeValue(t *testing.T) {
	raw := make([]byte, HeaderLen+2)
	raw[0] = CodeAccessRequest
	binary.BigEndian.PutUint16(raw[2:4], uint16(len(raw)))
	raw[HeaderLen] = AttrReplyMessage
	raw[HeaderLen+1] = 2

	p, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	v, ok := p.Attribute(AttrReplyMessage)
	if !ok || len(v) != 0 {
		t.Fatalf("empty-valued attribute: ok=%v value=%q", ok, v)
	}
}

func TestDecodeErrors(t *testing.T) {
	hdr := func(length uint16) []byte {
		raw := make([]byte, HeaderLen)
		binary.BigEndian.PutUint16(raw[2:4], length)
		return raw
	}

	tests := []struct {
		name string
		raw  []byte
	}{
		{"short packet", make([]byte, HeaderLen-1)},
		{"Length field below header", hdr(HeaderLen - 1)},
		{"Length field above maximum", hdr(MaxPacketLen + 1)},
		{"truncated: Length field exceeds datagram", hdr(HeaderLen + 10)},
		{
			"attribute header runs past the packet",
			func() []byte {
				raw := hdr(HeaderLen + 1)
				raw = append(raw, AttrUserName)
				return raw
			}(),
		},
		{
			"attribute Length below 2",
			func() []byte {
				raw := hdr(HeaderLen + 2)
				raw = append(raw, AttrUserName, 1)
				return raw
			}(),
		},
		{
			"attribute runs past the packet",
			func() []byte {
				raw := hdr(HeaderLen + 3)
				raw = append(raw, AttrUserName, 10, 'x')
				return raw
			}(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Decode(tt.raw); err == nil {
				t.Fatalf("Decode(%x) succeeded, want error", tt.raw)
			}
		})
	}
}

func TestDecodeTrailingPaddingIgnored(t *testing.T) {
	raw := make([]byte, HeaderLen)
	raw[0] = CodeAccessRequest
	binary.BigEndian.PutUint16(raw[2:4], uint16(HeaderLen))

	p, err := Decode(append(raw, 0xDE, 0xAD, 0xBE, 0xEF))
	if err != nil {
		t.Fatalf("Decode with trailing padding: %v", err)
	}
	if len(p.Attributes) != 0 {
		t.Fatalf("padding leaked into attributes: %+v", p.Attributes)
	}
}

func TestEncodeErrors(t *testing.T) {
	t.Run("attribute value over the TLV limit", func(t *testing.T) {
		p := &Packet{Code: CodeAccessAccept}
		p.AddAttribute(AttrReplyMessage, make([]byte, MaxAttributeLen+1))
		if _, err := p.Encode(); err == nil {
			t.Fatal("Encode succeeded for oversized attribute value")
		}
	})
	t.Run("packet over 4096 octets", func(t *testing.T) {
		p := &Packet{Code: CodeAccessAccept}
		for i := 0; i < 20; i++ {
			p.AddAttribute(AttrReplyMessage, make([]byte, MaxAttributeLen))
		}
		if _, err := p.Encode(); err == nil {
			t.Fatal("Encode succeeded for oversized packet")
		}
	})
}

func TestVerifyRequestAuthenticator(t *testing.T) {
	secret := []byte("s3cret")

	valid := validRequest(t, secret)
	if !VerifyRequestAuthenticator(valid, secret) {
		t.Fatal("valid Access-Request rejected")
	}

	acct := &Packet{Code: CodeAccountingRequest, Identifier: 9}
	if err := acct.SignResponse([16]byte{}, secret); err != nil {
		t.Fatalf("SignResponse: %v", err)
	}
	acctRaw, err := acct.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if !VerifyRequestAuthenticator(acctRaw, secret) {
		t.Fatal("valid Accounting-Request rejected")
	}

	if VerifyRequestAuthenticator(valid, []byte("wrong-secret")) {
		t.Fatal("wrong secret accepted")
	}

	tampered := append([]byte(nil), valid...)
	tampered[HeaderLen+2] ^= 0xFF // flip a byte in the first attribute's value
	if VerifyRequestAuthenticator(tampered, secret) {
		t.Fatal("tampered packet accepted")
	}

	accept, err := (&Packet{Code: CodeAccessAccept}).Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if VerifyRequestAuthenticator(accept, secret) {
		t.Fatal("non-request code accepted as a request")
	}

	if VerifyRequestAuthenticator(valid[:5], secret) {
		t.Fatal("undecodable packet accepted")
	}
}

func TestSignResponseDigest(t *testing.T) {
	secret := []byte("s3cret")
	var requestAuth [16]byte
	requestAuth[0] = 0x11

	p := &Packet{Code: CodeAccessAccept, Identifier: 7}
	p.SetUint32(AttrSessionTimeout, 300)

	if err := p.SignResponse(requestAuth, secret); err != nil {
		t.Fatalf("SignResponse: %v", err)
	}
	raw, err := p.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	// Independent recomputation: MD5(Code+ID+Length+RequestAuth+Attributes+Secret).
	want := md5.Sum(appendSeries(raw[:4], requestAuth[:], raw[HeaderLen:], secret))
	if p.Authenticator != want {
		t.Fatalf("Response Authenticator mismatch")
	}

	// A different request authenticator must yield a different signature.
	q := &Packet{Code: CodeAccessAccept, Identifier: 7}
	q.SetUint32(AttrSessionTimeout, 300)
	var otherAuth [16]byte
	otherAuth[0] = 0x22
	if err := q.SignResponse(otherAuth, secret); err != nil {
		t.Fatalf("SignResponse: %v", err)
	}
	if q.Authenticator == p.Authenticator {
		t.Fatal("signature does not depend on the request authenticator")
	}

	// Error path: signing an unencodable packet propagates the encode error.
	bad := &Packet{Code: CodeAccessAccept}
	bad.AddAttribute(AttrReplyMessage, make([]byte, MaxAttributeLen+1))
	if err := bad.SignResponse(requestAuth, secret); err == nil {
		t.Fatal("SignResponse succeeded on an unencodable packet")
	}
}

func TestHideRevealUserPassword(t *testing.T) {
	secret := []byte("s3cret")
	var requestAuth [16]byte
	requestAuth[0] = 0x42

	for _, password := range [][]byte{
		[]byte("cashuBshort"),
		bytes.Repeat([]byte("t"), 16), // exact block, no padding
		bytes.Repeat([]byte("x"), 40), // multi-block
	} {
		hidden, err := HideUserPassword(secret, requestAuth, password)
		if err != nil {
			t.Fatalf("HideUserPassword(%d octets): %v", len(password), err)
		}
		if len(hidden)%16 != 0 {
			t.Fatalf("hidden value is %d octets, want a multiple of 16", len(hidden))
		}
		revealed, err := RevealUserPassword(secret, requestAuth, hidden)
		if err != nil {
			t.Fatalf("RevealUserPassword: %v", err)
		}
		if !bytes.Equal(revealed, password) {
			t.Fatalf("round trip mismatch: got %d octets, want %d", len(revealed), len(password))
		}
	}

	hidden, err := HideUserPassword(secret, requestAuth, []byte("four"))
	if err != nil {
		t.Fatalf("HideUserPassword: %v", err)
	}
	if len(hidden) != 16 {
		t.Fatalf("hidden 4-octet password is %d octets, want 16 (zero-padded)", len(hidden))
	}
	if wrong, err := RevealUserPassword([]byte("wrong-secret"), requestAuth, hidden); err != nil {
		t.Fatalf("RevealUserPassword with wrong secret: %v", err)
	} else if bytes.Equal(wrong, []byte("four")) {
		t.Fatal("wrong secret revealed the password")
	}
}

func TestHideRevealUserPasswordErrors(t *testing.T) {
	secret := []byte("s3cret")
	var requestAuth [16]byte

	if _, err := HideUserPassword(secret, requestAuth, nil); err == nil {
		t.Fatal("HideUserPassword accepted an empty password")
	}
	if _, err := HideUserPassword(secret, requestAuth, make([]byte, MaxUserPasswordLen+1)); err == nil {
		t.Fatal("HideUserPassword accepted an over-long password")
	}

	for _, hidden := range [][]byte{
		nil,
		bytes.Repeat([]byte{1}, 15), // not a multiple of 16
		bytes.Repeat([]byte{1}, MaxUserPasswordLen+16), // multiple of 16, over the limit
	} {
		if _, err := RevealUserPassword(secret, requestAuth, hidden); err == nil {
			t.Fatalf("RevealUserPassword accepted a %d-octet hidden value", len(hidden))
		}
	}
}

func TestAttributes(t *testing.T) {
	p := &Packet{Code: CodeAccessRequest}

	if _, ok := p.Attribute(AttrUserName); ok {
		t.Fatal("Attribute found on an empty packet")
	}
	if _, ok := p.StringAttribute(AttrUserName); ok {
		t.Fatal("StringAttribute found on an empty packet")
	}
	if _, ok := p.Uint32Attribute(AttrSessionTimeout); ok {
		t.Fatal("Uint32Attribute found on an empty packet")
	}

	p.SetString(AttrUserName, "tollgate")
	p.SetString(AttrUserName, "tollgate") // replaces in place, no duplicate
	if n := len(p.Attributes); n != 1 {
		t.Fatalf("SetString duplicated the attribute: %d entries", n)
	}
	if s, ok := p.StringAttribute(AttrUserName); !ok || s != "tollgate" {
		t.Fatalf("StringAttribute: ok=%v value=%q", ok, s)
	}

	p.SetUint32(AttrSessionTimeout, 600)
	if v, ok := p.Uint32Attribute(AttrSessionTimeout); !ok || v != 600 {
		t.Fatalf("Uint32Attribute: ok=%v value=%d", ok, v)
	}
	p.SetUint32(AttrSessionTimeout, 900)
	if v, _ := p.Uint32Attribute(AttrSessionTimeout); v != 900 {
		t.Fatalf("SetUint32 did not replace in place: %d", v)
	}

	// A value shorter than four octets does not decode as uint32.
	p.AddAttribute(AttrNASPort, []byte{1, 2})
	if _, ok := p.Uint32Attribute(AttrNASPort); ok {
		t.Fatal("Uint32Attribute accepted a two-octet value")
	}

	p.AddAttribute(AttrReplyMessage, []byte("first"))
	p.AddAttribute(AttrReplyMessage, []byte("second"))
	if n := len(p.Attributes); n != 5 {
		t.Fatalf("AddAttribute count: %d entries, want 5", n)
	}
	if v, _ := p.Attribute(AttrReplyMessage); string(v) != "first" {
		t.Fatalf("Attribute returned %q, want the first value", v)
	}
}

func appendSeries(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte{})
	f.Add(make([]byte, HeaderLen))
	f.Add([]byte{CodeAccessRequest, 1, 0, 24, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, AttrUserName, 4, 'a', 'b'})

	f.Fuzz(func(t *testing.T, raw []byte) {
		p, err := Decode(raw)
		if err != nil {
			return
		}
		enc, err := p.Encode()
		if err != nil {
			t.Fatalf("decoded packet failed to re-encode: %v", err)
		}
		q, err := Decode(enc)
		if err != nil {
			t.Fatalf("re-encoded packet failed to decode: %v", err)
		}
		if q.Code != p.Code || q.Identifier != p.Identifier || len(q.Attributes) != len(p.Attributes) {
			t.Fatalf("round trip changed packet: %+v vs %+v", p, q)
		}
		for i := range p.Attributes {
			if q.Attributes[i].Type != p.Attributes[i].Type ||
				!bytes.Equal(q.Attributes[i].Value, p.Attributes[i].Value) {
				t.Fatalf("round trip changed attribute %d", i)
			}
		}
	})
}
