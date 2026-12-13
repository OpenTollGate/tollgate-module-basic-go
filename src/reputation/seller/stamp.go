package seller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
)

const (
	otsPendingTag = "\x83\xdf\xe3\x0d\x2e\xf9\x0c\x8e"
	otsBitcoinTag = "\x05\x88\x96\x0d\x73\xd7\x19\x01"
	otsAccept     = "application/vnd.opentimestamps.v1"
)

// DefaultAggregators are OpenTimestamps's public aggregators, as the
// reference client uses them.
var DefaultAggregators = []string{
	"https://a.pool.opentimestamps.org",
	"https://b.pool.opentimestamps.org",
	"https://a.pool.eternitywall.com",
	"https://ots.btc.catallaxy.com",
}

// allowedCalendar reports whether a calendar URI is one the reference client
// asks. A reply cannot make the router ask an arbitrary host.
func allowedCalendar(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return false
	}
	host := u.Hostname()
	for _, suffix := range []string{".calendar.opentimestamps.org", ".calendar.eternitywall.com", ".calendar.catallaxy.com"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

type otsOp struct {
	tag byte
	arg []byte
}

type otsAtt struct {
	tag     []byte
	payload []byte
}

type otsNode struct {
	msg  []byte
	ops  []otsOp
	atts []otsAtt
}

// parseOTS reads an OpenTimestamps serialized proof. The header must be the
// SHA-256 proof header; the root message is the digest that follows it. The
// reader follows the first path, which is what a calendar reply for one
// message holds; a fork (0xff) ends that path.
func parseOTS(data []byte) (*otsNode, error) {
	if !bytes.HasPrefix(data, []byte(exitproto.OTSHead())) || len(data) < len(exitproto.OTSHead())+32 {
		return nil, fmt.Errorf("ots: not a SHA-256 proof")
	}
	at := len(exitproto.OTSHead())
	msg := append([]byte(nil), data[at:at+32]...)
	at += 32
	return parseOpsStream(data[at:], msg)
}

// parseOTSReply reads an aggregator's or a calendar's reply: the operations
// for msg, without the .ots file header. A full .ots file is accepted too.
func parseOTSReply(data, msg []byte) (*otsNode, error) {
	if bytes.HasPrefix(data, []byte(exitproto.OTSHead())) {
		return parseOTS(data)
	}
	return parseOpsStream(data, msg)
}

func parseOpsStream(data, msg []byte) (*otsNode, error) {
	node := &otsNode{msg: append([]byte(nil), msg...)}
	at := 0
	for at < len(data) {
		switch data[at] {
		case 0xff:
			return node, nil
		case 0x00:
			at++
			if len(data) < at+8 {
				return nil, fmt.Errorf("ots: short attestation")
			}
			tag := append([]byte(nil), data[at:at+8]...)
			at += 8
			payload, next, err := varbytes(data, at)
			if err != nil {
				return nil, err
			}
			node.atts = append(node.atts, otsAtt{tag: tag, payload: append([]byte(nil), payload...)})
			at = next
		case 0x08:
			at++
			node.ops = append(node.ops, otsOp{tag: 0x08})
			node.msg = sha256Sum(node.msg)
		case 0xf0, 0xf1:
			tag := data[at]
			at++
			arg, next, err := varbytes(data, at)
			if err != nil {
				return nil, err
			}
			node.ops = append(node.ops, otsOp{tag: tag, arg: append([]byte(nil), arg...)})
			if tag == 0xf0 {
				node.msg = append(append([]byte(nil), node.msg...), arg...)
			} else {
				node.msg = append(append([]byte(nil), arg...), node.msg...)
			}
			at = next
		default:
			return nil, fmt.Errorf("ots: unsupported operation %#x", data[at])
		}
	}
	return node, nil
}

func varbytes(data []byte, at int) ([]byte, int, error) {
	length, start, err := varuint(data, at)
	if err != nil {
		return nil, at, err
	}
	end := start + int(length)
	if end < start || end > len(data) {
		return nil, at, fmt.Errorf("ots: truncated bytes")
	}
	return data[start:end], end, nil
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

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// pendingCalendar returns the first pending calendar URI in the proof.
func pendingCalendar(n *otsNode) string {
	for _, att := range n.atts {
		if string(att.tag) == otsPendingTag {
			uri, _, err := varbytes(att.payload, 0)
			if err != nil {
				return ""
			}
			return string(uri)
		}
	}
	return ""
}

// bitcoinPath returns the ops to the first Bitcoin attestation and the
// attestation's block height.
func bitcoinPath(n *otsNode, _ []otsOp) ([]otsOp, uint32, bool) {
	for _, att := range n.atts {
		if string(att.tag) != otsBitcoinTag {
			continue
		}
		height, _, err := varuint(att.payload, 0)
		if err != nil || height > 0xffffffff {
			continue
		}
		return n.ops, uint32(height), true
	}
	return nil, 0, false
}

// BuildProof writes a linear .ots file from the certificate id, the nonce,
// the calendar's path, and the Bitcoin block height.
func BuildProof(certificate, nonce []byte, path []otsOp, height uint32) ([]byte, error) {
	if len(certificate) != 32 || len(nonce) != 16 {
		return nil, fmt.Errorf("ots: certificate or nonce has the wrong size")
	}
	out := append([]byte(nil), []byte(exitproto.OTSHead())...)
	out = append(out, certificate...)
	out = append(out, opItem(0xf0, nonce)...)
	out = append(out, opItem(0x08, nil)...)
	for _, op := range path {
		out = append(out, opItem(op.tag, op.arg)...)
	}
	heightBytes, err := marshalVaruint(uint64(height))
	if err != nil {
		return nil, err
	}
	att := append([]byte{0x00}, []byte(otsBitcoinTag)...)
	att = append(att, varbytesEncode(heightBytes)...)
	out = append(out, att...)
	return out, nil
}

func opItem(tag byte, arg []byte) []byte {
	if arg == nil {
		return []byte{tag}
	}
	return append([]byte{tag}, varbytesEncode(arg)...)
}

func varbytesEncode(b []byte) []byte {
	lenBytes, _ := marshalVaruint(uint64(len(b)))
	return append(lenBytes, b...)
}

func marshalVaruint(v uint64) ([]byte, error) {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			return out, nil
		}
	}
}

// stampHTTP is the seam tests replace.
var stampHTTP = func(ctx context.Context, url string, body []byte, accept string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, err
}

// stampGET is the GET seam.
var stampGET = func(ctx context.Context, url string, accept string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, err
}

// hexString is the wire spelling of a digest.
func hexString(b []byte) string { return hex.EncodeToString(b) }
