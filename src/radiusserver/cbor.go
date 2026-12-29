// Minimal CBOR (RFC 8949) codec for the Cashu V4 token envelope.
//
// The module has a hard zero-external-dependency constraint (OpenWRT image
// size, and the FIPS story), so the general-purpose CBOR libraries the
// reference implementation uses are not available. Only the subset a NUT-00
// V4 token can contain is implemented: unsigned integers, byte strings, text
// strings, arrays, and maps with text keys, all in definite-length form.
//
// Maps keep their original key order. That matters because compaction is a
// *surgical* edit (drop one key per proof), not a re-serialization of a
// re-typed struct: everything the decoder did not understand is preserved
// byte-for-byte in meaning, so a future NUT adding a field does not silently
// strip it here.
//
// Deliberately rejected: indefinite lengths, tags, floats/simple values,
// negative integers, and nesting deeper than maxCBORDepth. A RADIUS-facing
// decoder has no reason to accept any of them, and refusing them keeps the
// parser total over untrusted input.
package radiusserver

import (
	"encoding/binary"
	"fmt"
)

// maxCBORDepth bounds recursion. A V4 token is four levels deep
// (map → array → map → array → map); eight leaves generous headroom without
// letting a hostile token exhaust the stack.
const maxCBORDepth = 8

// CBOR major types (RFC 8949 §3.1).
const (
	cborMajorUint  = 0
	cborMajorBytes = 2
	cborMajorText  = 3
	cborMajorArray = 4
	cborMajorMap   = 5
)

// cborValue is one decoded CBOR data item. Exactly one field is meaningful,
// selected by major.
type cborValue struct {
	major byte
	uint  uint64
	bytes []byte
	text  string
	array []*cborValue
	pairs []cborPair
}

// cborPair is one map entry, in wire order.
type cborPair struct {
	key *cborValue
	val *cborValue
}

type cborParser struct {
	buf []byte
	off int
}

func decodeCBOR(buf []byte) (*cborValue, error) {
	p := &cborParser{buf: buf}
	v, err := p.parseValue(0)
	if err != nil {
		return nil, err
	}
	if p.off != len(buf) {
		return nil, fmt.Errorf("cbor: %d trailing octets after the data item", len(buf)-p.off)
	}
	return v, nil
}

// readHead reads the initial byte and its argument, rejecting indefinite
// lengths and reserved additional-information values.
func (p *cborParser) readHead() (major byte, arg uint64, err error) {
	if p.off >= len(p.buf) {
		return 0, 0, fmt.Errorf("cbor: truncated head at offset %d", p.off)
	}
	initial := p.buf[p.off]
	p.off++
	major = initial >> 5
	ai := initial & 0x1f
	switch {
	case ai < 24:
		return major, uint64(ai), nil
	case ai == 24:
		arg, err = p.readUint(1)
	case ai == 25:
		arg, err = p.readUint(2)
	case ai == 26:
		arg, err = p.readUint(4)
	case ai == 27:
		arg, err = p.readUint(8)
	case ai == 31:
		return 0, 0, fmt.Errorf("cbor: indefinite-length items are not supported")
	default:
		return 0, 0, fmt.Errorf("cbor: reserved additional information %d", ai)
	}
	if err != nil {
		return 0, 0, err
	}
	return major, arg, nil
}

func (p *cborParser) readUint(n int) (uint64, error) {
	if p.off+n > len(p.buf) {
		return 0, fmt.Errorf("cbor: truncated %d-octet argument at offset %d", n, p.off)
	}
	b := p.buf[p.off : p.off+n]
	p.off += n
	switch n {
	case 1:
		return uint64(b[0]), nil
	case 2:
		return uint64(binary.BigEndian.Uint16(b)), nil
	case 4:
		return uint64(binary.BigEndian.Uint32(b)), nil
	default:
		return binary.BigEndian.Uint64(b), nil
	}
}

func (p *cborParser) readBytes(n uint64) ([]byte, error) {
	// The int conversion is guarded: n comes from an 8-octet argument and can
	// exceed the addressable buffer, so compare before converting.
	if n > uint64(len(p.buf)-p.off) {
		return nil, fmt.Errorf("cbor: declared length %d exceeds the %d remaining octets", n, len(p.buf)-p.off)
	}
	b := p.buf[p.off : p.off+int(n)]
	p.off += int(n)
	return b, nil
}

func (p *cborParser) parseValue(depth int) (*cborValue, error) {
	if depth > maxCBORDepth {
		return nil, fmt.Errorf("cbor: nesting deeper than %d levels", maxCBORDepth)
	}
	major, arg, err := p.readHead()
	if err != nil {
		return nil, err
	}
	switch major {
	case cborMajorUint:
		return &cborValue{major: major, uint: arg}, nil
	case cborMajorBytes:
		b, err := p.readBytes(arg)
		if err != nil {
			return nil, err
		}
		return &cborValue{major: major, bytes: b}, nil
	case cborMajorText:
		b, err := p.readBytes(arg)
		if err != nil {
			return nil, err
		}
		return &cborValue{major: major, text: string(b)}, nil
	case cborMajorArray:
		// Each element needs at least one octet, so a declared count larger
		// than the remaining input is malformed. Checking before allocating
		// also stops a forged 2^64-element header from exhausting memory.
		if arg > uint64(len(p.buf)-p.off) {
			return nil, fmt.Errorf("cbor: declared array length %d exceeds the %d remaining octets", arg, len(p.buf)-p.off)
		}
		items := make([]*cborValue, 0, arg)
		for i := uint64(0); i < arg; i++ {
			item, err := p.parseValue(depth + 1)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		return &cborValue{major: major, array: items}, nil
	case cborMajorMap:
		// Same guard as for arrays, with two octets per entry (key + value).
		if arg > uint64(len(p.buf)-p.off)/2 {
			return nil, fmt.Errorf("cbor: declared map length %d exceeds the %d remaining octets", arg, len(p.buf)-p.off)
		}
		pairs := make([]cborPair, 0, arg)
		for i := uint64(0); i < arg; i++ {
			key, err := p.parseValue(depth + 1)
			if err != nil {
				return nil, err
			}
			val, err := p.parseValue(depth + 1)
			if err != nil {
				return nil, err
			}
			pairs = append(pairs, cborPair{key: key, val: val})
		}
		return &cborValue{major: major, pairs: pairs}, nil
	default:
		return nil, fmt.Errorf("cbor: unsupported major type %d", major)
	}
}

// mapGet returns the value stored under a text key.
func (v *cborValue) mapGet(key string) (*cborValue, bool) {
	if v == nil || v.major != cborMajorMap {
		return nil, false
	}
	for _, pair := range v.pairs {
		if pair.key.major == cborMajorText && pair.key.text == key {
			return pair.val, true
		}
	}
	return nil, false
}

// mapDelete removes every entry under a text key, preserving the order of
// the remaining entries. It reports whether anything was removed.
func (v *cborValue) mapDelete(key string) bool {
	if v == nil || v.major != cborMajorMap {
		return false
	}
	kept := v.pairs[:0]
	removed := false
	for _, pair := range v.pairs {
		if pair.key.major == cborMajorText && pair.key.text == key {
			removed = true
			continue
		}
		kept = append(kept, pair)
	}
	v.pairs = kept
	return removed
}

// appendTo serializes the value, using the shortest head encoding for every
// argument. Map key order is preserved as decoded.
func (v *cborValue) appendTo(buf []byte) []byte {
	switch v.major {
	case cborMajorUint:
		return appendCBORHead(buf, cborMajorUint, v.uint)
	case cborMajorBytes:
		buf = appendCBORHead(buf, cborMajorBytes, uint64(len(v.bytes)))
		return append(buf, v.bytes...)
	case cborMajorText:
		buf = appendCBORHead(buf, cborMajorText, uint64(len(v.text)))
		return append(buf, v.text...)
	case cborMajorArray:
		buf = appendCBORHead(buf, cborMajorArray, uint64(len(v.array)))
		for _, item := range v.array {
			buf = item.appendTo(buf)
		}
		return buf
	default:
		buf = appendCBORHead(buf, cborMajorMap, uint64(len(v.pairs)))
		for _, pair := range v.pairs {
			buf = pair.key.appendTo(buf)
			buf = pair.val.appendTo(buf)
		}
		return buf
	}
}

func appendCBORHead(buf []byte, major byte, arg uint64) []byte {
	switch {
	case arg < 24:
		return append(buf, major<<5|byte(arg))
	case arg <= 0xff:
		return append(buf, major<<5|24, byte(arg))
	case arg <= 0xffff:
		buf = append(buf, major<<5|25, 0, 0)
		binary.BigEndian.PutUint16(buf[len(buf)-2:], uint16(arg))
		return buf
	case arg <= 0xffffffff:
		buf = append(buf, major<<5|26, 0, 0, 0, 0)
		binary.BigEndian.PutUint32(buf[len(buf)-4:], uint32(arg))
		return buf
	default:
		buf = append(buf, major<<5|27, 0, 0, 0, 0, 0, 0, 0, 0)
		binary.BigEndian.PutUint64(buf[len(buf)-8:], arg)
		return buf
	}
}
