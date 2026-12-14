package exitproto

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/nbd-wtf/go-nostr"
)

const (
	// ProofKind is a proof's event kind (NIP-03).
	ProofKind = 1040
	// MostProof is the most an .ots file of a proof may be, in bytes.
	MostProof = 4096
	// Late is how long after its period's end a block still counts.
	Late = 86_400
)

var (
	otsHead    = []byte("\x00OpenTimestamps\x00\x00Proof\x00\xbf\x89\xe2\xe8\x84\xe8\x92\x94\x01\x08")
	bitcoinTag = []byte{0x05, 0x88, 0x96, 0x0d, 0x73, 0xd7, 0x19, 0x01}
	mostTarget = func() [32]byte { var t [32]byte; t[9] = 0x10; return t }()
)

// Attested is what an .ots file says: the digest it stamps, the message its
// path leads to, and the height of the Bitcoin block it says holds that.
type Attested struct {
	Digest  [32]byte
	Message []byte
	Height  uint32
}

// ReadOTS reads an OpenTimestamps proof as fips-exit writes one: a SHA-256
// digest, one path of SHA-256, append and prepend to one Bitcoin attestation,
// and nothing else.
func ReadOTS(data []byte) (*Attested, error) {
	if !bytes.HasPrefix(data, otsHead) || len(data) < len(otsHead)+32 {
		return nil, fmt.Errorf("ots: not an OpenTimestamps SHA-256 proof")
	}
	var digest [32]byte
	copy(digest[:], data[len(otsHead):len(otsHead)+32])
	at := len(otsHead) + 32
	message := append([]byte(nil), digest[:]...)
	for at < len(data) {
		tag := data[at]
		at++
		switch tag {
		case 0x00: // attestation
			if len(data) < at+8 || !bytes.Equal(data[at:at+8], bitcoinTag) {
				return nil, fmt.Errorf("ots: attestation is not Bitcoin's")
			}
			length, start, err := varuint(data, at+8)
			if err != nil {
				return nil, err
			}
			end := start + int(length)
			if end < start || end > len(data) || end != len(data) {
				return nil, fmt.Errorf("ots: attestation does not end the proof")
			}
			payload := data[start:end]
			height, used, err := varuint(payload, 0)
			if err != nil || used != len(payload) {
				return nil, fmt.Errorf("ots: unreadable block height")
			}
			if height > 0xffffffff {
				return nil, fmt.Errorf("ots: block height out of range")
			}
			return &Attested{Digest: digest, Message: message, Height: uint32(height)}, nil
		case 0x08: // SHA-256
			sum := sha256.Sum256(message)
			message = sum[:]
		case 0xf0, 0xf1: // append, prepend
			length, start, err := varuint(data, at)
			if err != nil {
				return nil, err
			}
			if length == 0 || length > MostProof || start+int(length) > len(data) {
				return nil, fmt.Errorf("ots: bad path argument")
			}
			argument := data[start : start+int(length)]
			if tag == 0xf0 {
				message = append(append([]byte(nil), message...), argument...)
			} else {
				message = append(append([]byte(nil), argument...), message...)
			}
			at = start + int(length)
		default:
			return nil, fmt.Errorf("ots: unsupported operation %#x", tag)
		}
		if len(message) > MostProof {
			return nil, fmt.Errorf("ots: message on the path is too long")
		}
	}
	return nil, fmt.Errorf("ots: no Bitcoin attestation")
}

func varuint(data []byte, at int) (uint64, int, error) {
	var value uint64
	for shift := 0; shift < 63; shift += 7 {
		if at >= len(data) {
			return 0, at, fmt.Errorf("ots: truncated number")
		}
		b := data[at]
		value |= uint64(b&0x7f) << shift
		at++
		if b&0x80 == 0 {
			return value, at, nil
		}
	}
	return 0, at, fmt.Errorf("ots: number too long")
}

// Proof is the proof of a certificate's stamp, as its event says it.
type Proof struct {
	Certificate [32]byte
	Attested    *Attested
}

// ReadProof checks and reads a kind-1040 proof event.
func ReadProof(ev *nostr.Event) (*Proof, error) {
	if ev == nil || ev.Kind != ProofKind {
		return nil, fmt.Errorf("proof: not a kind-1040 event")
	}
	ok, err := ev.CheckSignature()
	if err != nil || !ok {
		return nil, fmt.Errorf("proof: bad signature")
	}
	tags := make([][]string, 0, len(ev.Tags))
	for _, tag := range ev.Tags {
		tags = append(tags, tag)
	}
	return ReadProofTags(tags, ev.Content)
}

// ReadProofTags checks and reads a proof's tags and content. The caller has
// checked the kind, signature, and that the author is the certificate's.
func ReadProofTags(tags [][]string, content string) (*Proof, error) {
	var (
		id   [32]byte
		hasE bool
		hasK bool
	)
	for _, tag := range tags {
		switch {
		case len(tag) == 2 && tag[0] == "e" && !hasE:
			var err error
			id, err = hex32(tag[1])
			if err != nil {
				return nil, err
			}
			hasE = true
		case len(tag) == 2 && tag[0] == "k" && tag[1] == "30078" && !hasK:
			hasK = true
		default:
			return nil, fmt.Errorf("proof: unexpected tag %q", tag[0])
		}
	}
	if !hasE || !hasK {
		return nil, fmt.Errorf("proof: missing e or k tag")
	}
	data, err := base64.StdEncoding.DecodeString(content)
	if err != nil || base64.StdEncoding.EncodeToString(data) != content || len(data) > MostProof {
		return nil, fmt.Errorf("proof: content is not one base64 .ots file")
	}
	attested, err := ReadOTS(data)
	if err != nil {
		return nil, err
	}
	if attested.Digest != id {
		return nil, fmt.Errorf("proof: .ots file is not the certificate's")
	}
	return &Proof{Certificate: id, Attested: attested}, nil
}

// BlockHash is a header's hash in the order explorers write it.
func BlockHash(header []byte) ([32]byte, error) {
	if len(header) != 80 {
		return [32]byte{}, fmt.Errorf("header is %d bytes, want 80", len(header))
	}
	first := sha256.Sum256(header)
	second := sha256.Sum256(first[:])
	for i, j := 0, len(second)-1; i < j; i, j = i+1, j-1 {
		second[i], second[j] = second[j], second[i]
	}
	return second, nil
}

// target reads the target a header names, big-endian.
func target(header []byte) ([32]byte, bool) {
	var zero [32]byte
	bits := binary.LittleEndian.Uint32(header[72:76])
	if bits&0x0080_0000 != 0 || bits&0x007f_ffff == 0 {
		return zero, false
	}
	exponent := int(bits >> 24)
	var out [32]byte
	mantissa := []byte{byte(bits >> 16), byte(bits >> 8), byte(bits)}
	for n, b := range mantissa {
		place := exponent - 1 - n
		if place >= 32 {
			if b != 0 {
				return zero, false
			}
			continue
		}
		if place >= 0 {
			out[31-place] = b
		}
	}
	return out, true
}

// ProofOfWork reports whether header's hash is within its named target, and
// that target is no easier than most.
func ProofOfWork(header []byte, most *[32]byte) bool {
	if len(header) != 80 {
		return false
	}
	t, ok := target(header)
	if !ok {
		return false
	}
	if most != nil && bytes.Compare(t[:], most[:]) > 0 {
		return false
	}
	hash, err := BlockHash(header)
	if err != nil {
		return false
	}
	return bytes.Compare(hash[:], t[:]) <= 0
}

// BlockTime is the time a header names.
func BlockTime(header []byte) uint64 {
	if len(header) != 80 {
		return 0
	}
	return uint64(binary.LittleEndian.Uint32(header[68:72]))
}

// Holds reports whether the block of header holds what attested says: its
// merkle root is the message the path leads to.
func Holds(header []byte, attested *Attested) bool {
	return len(header) == 80 && attested != nil && len(attested.Message) == 32 &&
		bytes.Equal(header[36:68], attested.Message)
}

// Latest is the latest a block may be for a certificate of period to count.
func Latest(period uint64) uint64 {
	if period == ^uint64(0) {
		return period
	}
	return Begins(period+1) + Late
}

// AgeCertificate is a certificate with its event id.
type AgeCertificate struct {
	ID          [32]byte
	Certificate *Certificate
}

// Age is how long an exit's key has provably been there.
type Age struct {
	Since     uint64 `json:"since"`
	First     uint64 `json:"first"`
	Certified uint64 `json:"certified"`
	Periods   uint64 `json:"periods"`
}

// AgeOf counts the certificates that count at now: a proof of the
// certificate holds in a block no later than Latest(period). header returns
// the block at a height, checked by the caller.
func AgeOf(certificates []AgeCertificate, proofs []*Proof, header func(uint32) ([]byte, bool), now uint64) (Age, bool) {
	current := PeriodOf(now)
	type counted struct {
		period uint64
		time   uint64
	}
	var found []counted
	for _, cert := range certificates {
		if cert.Certificate == nil || cert.Certificate.Period > current {
			continue
		}
		var proven uint64
		has := false
		for _, proof := range proofs {
			if proof.Certificate != cert.ID {
				continue
			}
			h, ok := header(proof.Attested.Height)
			if !ok || !Holds(h, proof.Attested) {
				continue
			}
			time := BlockTime(h)
			if time > Latest(cert.Certificate.Period) {
				continue
			}
			if !has || time < proven {
				proven, has = time, true
			}
		}
		if has {
			found = append(found, counted{period: cert.Certificate.Period, time: proven})
		}
	}
	if len(found) == 0 {
		return Age{}, false
	}
	sort.Slice(found, func(i, j int) bool { return found[i].period < found[j].period })
	first := found[0].period
	since := found[0].time
	periods := make(map[uint64]struct{})
	for _, c := range found {
		if c.time < since {
			since = c.time
		}
		periods[c.period] = struct{}{}
	}
	return Age{
		Since:     since,
		First:     first,
		Certified: uint64(len(periods)),
		Periods:   current - first + 1,
	}, true
}

// MostTarget is the easiest target a header may name, 2^180.
func MostTarget() [32]byte { return mostTarget }

// ParseOTSBase64 is a strict base64 decode for an .ots file.
func ParseOTSBase64(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || base64.StdEncoding.EncodeToString(raw) != s {
		return nil, fmt.Errorf("not one base64 spelling")
	}
	return raw, nil
}

// Hex32 parses one lowercase 32-byte hex value.
func Hex32(s string) ([32]byte, error) { return hex32(s) }

// Hex encodes bytes as lowercase hex.
func Hex(b []byte) string { return hex.EncodeToString(b) }

// HexDecode decodes lowercase or uppercase hex bytes.
func HexDecode(s string) ([]byte, error) { return hex.DecodeString(s) }

// OTSHead returns the OpenTimestamps SHA-256 proof header, a copy so callers
// cannot mutate the package's constant.
func OTSHead() []byte { return append([]byte(nil), otsHead...) }
