// Package radiusserver implements the opt-in RADIUS responder: Cashu ecash
// presented as a RADIUS credential.
//
// This file is the pure, testable core of the wire layer: RFC 2865 packet
// encoding and decoding, Request/Response Authenticator computation, and the
// PAP User-Password hiding transform. It performs no I/O, so it can be
// unit-tested anywhere — including on a workstation with no router attached.
//
// The package answers PAP only. EAP is not implemented, which is why there is
// no Message-Authenticator (RFC 3579) handling here.
package radiusserver

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"
)

// RADIUS packet codes (RFC 2865 §3, §4).
const (
	CodeAccessRequest      = 1
	CodeAccessAccept       = 2
	CodeAccessReject       = 3
	CodeAccountingRequest  = 4
	CodeAccountingResponse = 5
	CodeAccessChallenge    = 11
)

// Attribute types this layer reads or writes (RFC 2865 §5).
const (
	AttrUserName           = 1
	AttrUserPassword       = 2
	AttrNASIPAddress       = 4
	AttrNASPort            = 5
	AttrServiceType        = 6
	AttrReplyMessage       = 18
	AttrSessionTimeout     = 27
	AttrCallingStationID   = 31
	AttrNASIdentifier      = 32
	AttrAcctStatusType     = 40
	AttrAcctInputOctets    = 42
	AttrAcctOutputOctets   = 43
	AttrAcctSessionID      = 44
	AttrAcctSessionTime    = 46
	AttrAcctTerminateCause = 49
)

// Wire-format limits.
const (
	// HeaderLen is the fixed packet header: code(1) + identifier(1) +
	// length(2) + authenticator(16).
	HeaderLen = 20
	// MaxPacketLen is the RFC 2865 §3 cap: minimum size of an IP packet
	// containing a RADIUS packet (4096 octets).
	MaxPacketLen = 4096
	// MaxUserPasswordLen caps the hidden User-Password value. RFC 2865 §5.2
	// specifies 128 octets, but this server exists to carry a Cashu token in
	// that field, and a compact token is ~230 octets — the 128-octet reading
	// would reject the very credential the feature is for, as well as the
	// 200-octet head of a split token. Deployed RADIUS servers (FreeRADIUS,
	// radclient) accept up to the 253-octet attribute cap, so the limit here
	// is 240: the largest whole number of 16-octet blocks that still fits a
	// single attribute value.
	MaxUserPasswordLen = 240
	// MaxAttributeLen is the largest attribute value whose TLV fits the
	// one-octet Length field (255 total − 2 header).
	MaxAttributeLen = 253
)

// Packet is a decoded RADIUS packet. Attributes keep their wire order, which
// is significant for authenticator computation.
type Packet struct {
	Code          byte
	Identifier    byte
	Authenticator [16]byte
	Attributes    []Attribute
}

// Attribute is one TLV: a type, its value, and nothing else.
type Attribute struct {
	Type  byte
	Value []byte
}

// Decode parses a RADIUS packet. A Length field smaller than the datagram is
// tolerated (trailing octets are padding and ignored, per RFC 2865 §3); a
// Length that disagrees the other way — a packet longer than its Length, or
// shorter than its declared Length — is an error.
func Decode(raw []byte) (*Packet, error) {
	if len(raw) < HeaderLen {
		return nil, fmt.Errorf("radius: packet too short: %d octets (minimum %d)", len(raw), HeaderLen)
	}
	length := int(binary.BigEndian.Uint16(raw[2:4]))
	if length < HeaderLen || length > MaxPacketLen {
		return nil, fmt.Errorf("radius: invalid Length field: %d", length)
	}
	if length > len(raw) {
		return nil, fmt.Errorf("radius: truncated packet: Length field %d, datagram %d octets", length, len(raw))
	}
	raw = raw[:length]

	p := &Packet{Code: raw[0], Identifier: raw[1]}
	copy(p.Authenticator[:], raw[4:HeaderLen])

	attrs, err := decodeAttributes(raw[HeaderLen:])
	if err != nil {
		return nil, err
	}
	p.Attributes = attrs
	return p, nil
}

// decodeAttributes walks the TLV list. Every attribute must have Length ≥ 2
// and stay inside the packet.
func decodeAttributes(buf []byte) ([]Attribute, error) {
	var attrs []Attribute
	for off := 0; off < len(buf); {
		if off+2 > len(buf) {
			return nil, fmt.Errorf("radius: attribute header at offset %d runs past the packet", off)
		}
		typ := buf[off]
		n := int(buf[off+1])
		if n < 2 {
			return nil, fmt.Errorf("radius: attribute %d has invalid Length %d (minimum 2)", typ, n)
		}
		if off+n > len(buf) {
			return nil, fmt.Errorf("radius: attribute %d (length %d) runs past the packet", typ, n)
		}
		attrs = append(attrs, Attribute{Type: typ, Value: buf[off+2 : off+n]})
		off += n
	}
	return attrs, nil
}

// Encode serializes the packet, recomputing the Length field. It refuses
// attribute values over MaxAttributeLen and packets over MaxPacketLen, both
// of which would corrupt the wire format.
func (p *Packet) Encode() ([]byte, error) {
	buf := make([]byte, HeaderLen, HeaderLen+len(p.Attributes)*8)
	buf[0] = p.Code
	buf[1] = p.Identifier
	copy(buf[4:HeaderLen], p.Authenticator[:])

	for _, a := range p.Attributes {
		if len(a.Value) > MaxAttributeLen {
			return nil, fmt.Errorf("radius: attribute %d value is %d octets (maximum %d)", a.Type, len(a.Value), MaxAttributeLen)
		}
		buf = append(buf, a.Type, byte(len(a.Value)+2))
		buf = append(buf, a.Value...)
		if len(buf) > MaxPacketLen {
			return nil, fmt.Errorf("radius: packet exceeds %d octets", MaxPacketLen)
		}
	}
	binary.BigEndian.PutUint16(buf[2:4], uint16(len(buf)))
	return buf, nil
}

// VerifyRequestAuthenticator reports whether raw's Request Authenticator is
// valid for secret, per RFC 2865 §3: the authenticator is
// MD5(Code+Identifier+Length+16 zero octets+Attributes+Secret).
//
// Only Access-Request and Accounting-Request carry a Request Authenticator;
// other codes (and malformed packets) fail closed.
func VerifyRequestAuthenticator(raw []byte, secret []byte) bool {
	p, err := Decode(raw)
	if err != nil {
		return false
	}
	if p.Code != CodeAccessRequest && p.Code != CodeAccountingRequest {
		return false
	}
	// The digest covers the packet as received, up to its declared
	// Length, with the Authenticator field substituted by zeros.
	length := int(binary.BigEndian.Uint16(raw[2:4]))
	h := md5.New()
	h.Write(raw[:4])
	h.Write(make([]byte, HeaderLen-4))
	h.Write(raw[HeaderLen:length])
	h.Write(secret)
	var sum [16]byte
	copy(sum[:], h.Sum(nil))
	return sum == p.Authenticator
}

// SignResponse fills p.Authenticator with the Response Authenticator,
// MD5(Code+Identifier+Length+RequestAuth+Attributes+Secret) (RFC 2865 §3),
// computed against the request's authenticator. The packet is ready to
// Encode after this.
func (p *Packet) SignResponse(requestAuth [16]byte, secret []byte) error {
	// Encode with the request authenticator as the placeholder: that is
	// exactly the byte sequence the digest is defined over.
	p.Authenticator = requestAuth
	raw, err := p.Encode()
	if err != nil {
		return err
	}
	h := md5.New()
	h.Write(raw)
	h.Write(secret)
	var sum [16]byte
	copy(sum[:], h.Sum(nil))
	p.Authenticator = sum
	return nil
}

// signedResponse builds a reply carrying attrs and signs it against the
// request's authenticator. It is the one place a reply is signed, so every
// responder (auth and accounting) surfaces an unencodable reply the same way
// instead of silently returning an unsigned packet.
func signedResponse(code, identifier byte, requestAuth [16]byte, secret []byte, attrs []Attribute) (*Packet, error) {
	resp := &Packet{Code: code, Identifier: identifier, Attributes: attrs}
	if err := resp.SignResponse(requestAuth, secret); err != nil {
		return nil, err
	}
	return resp, nil
}

// HideUserPassword hides a PAP password per RFC 2865 §5.2:
//
//	b1 = MD5(Secret + RequestAuth); c1 = p1 XOR b1
//	b2 = MD5(Secret + c1);          c2 = p2 XOR b2 ...
//
// The password is zero-padded to a 16-octet multiple first; empty and
// over-long (> MaxUserPasswordLen) values are errors.
func HideUserPassword(secret []byte, requestAuth [16]byte, password []byte) ([]byte, error) {
	if len(password) == 0 {
		return nil, fmt.Errorf("radius: empty User-Password")
	}
	if len(password) > MaxUserPasswordLen {
		return nil, fmt.Errorf("radius: User-Password is %d octets (maximum %d)", len(password), MaxUserPasswordLen)
	}
	padded := make([]byte, (len(password)+15)/16*16)
	copy(padded, password)

	out := make([]byte, len(padded))
	last := requestAuth[:]
	for off := 0; off < len(padded); off += 16 {
		h := md5.New()
		h.Write(secret)
		h.Write(last)
		b := h.Sum(nil)
		for i := 0; i < 16; i++ {
			out[off+i] = padded[off+i] ^ b[i]
		}
		last = out[off : off+16]
	}
	return out, nil
}

// RevealUserPassword is the inverse of HideUserPassword: it XORs the hidden
// value back with the same MD5 chain and strips the RFC 2865 §5.2 trailing
// zero padding. Hidden values that are empty, over-long, or not a multiple
// of 16 octets are errors.
func RevealUserPassword(secret []byte, requestAuth [16]byte, hidden []byte) ([]byte, error) {
	if len(hidden) == 0 || len(hidden)%16 != 0 || len(hidden) > MaxUserPasswordLen {
		return nil, fmt.Errorf("radius: invalid User-Password length %d", len(hidden))
	}
	out := make([]byte, len(hidden))
	last := requestAuth[:]
	for off := 0; off < len(hidden); off += 16 {
		h := md5.New()
		h.Write(secret)
		h.Write(last)
		b := h.Sum(nil)
		for i := 0; i < 16; i++ {
			out[off+i] = hidden[off+i] ^ b[i]
		}
		last = hidden[off : off+16]
	}
	for len(out) > 0 && out[len(out)-1] == 0 {
		out = out[:len(out)-1]
	}
	return out, nil
}

// Attribute returns the value of the first attribute of the given type.
func (p *Packet) Attribute(typ byte) ([]byte, bool) {
	for _, a := range p.Attributes {
		if a.Type == typ {
			return a.Value, true
		}
	}
	return nil, false
}

// StringAttribute returns the first attribute of the given type as a string.
func (p *Packet) StringAttribute(typ byte) (string, bool) {
	v, ok := p.Attribute(typ)
	if !ok {
		return "", false
	}
	return string(v), true
}

// Uint32Attribute returns the first attribute of the given type as a
// big-endian uint32 (Session-Timeout, NAS-Port, ...). Attributes shorter
// than four octets do not decode and report false.
func (p *Packet) Uint32Attribute(typ byte) (uint32, bool) {
	v, ok := p.Attribute(typ)
	if !ok || len(v) < 4 {
		return 0, false
	}
	return binary.BigEndian.Uint32(v), true
}

// SetAttribute replaces the first attribute of the given type in place, or
// appends it when the packet has none.
func (p *Packet) SetAttribute(typ byte, value []byte) {
	for i := range p.Attributes {
		if p.Attributes[i].Type == typ {
			p.Attributes[i].Value = value
			return
		}
	}
	p.Attributes = append(p.Attributes, Attribute{Type: typ, Value: value})
}

// SetString is SetAttribute for a string value.
func (p *Packet) SetString(typ byte, s string) {
	p.SetAttribute(typ, []byte(s))
}

// SetUint32 is SetAttribute for a big-endian uint32 value.
func (p *Packet) SetUint32(typ byte, v uint32) {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	p.SetAttribute(typ, b)
}

// AddAttribute appends an attribute without touching existing ones of the
// same type.
func (p *Packet) AddAttribute(typ byte, value []byte) {
	p.Attributes = append(p.Attributes, Attribute{Type: typ, Value: value})
}
