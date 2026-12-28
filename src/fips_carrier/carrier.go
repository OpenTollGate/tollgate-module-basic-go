// Package fips_carrier defines the non-activating UDP-over-bond carrier
// primitive. It provides authenticated bounded frames for a caller that owns
// both endpoints; it neither opens sockets nor configures FIPS, MPTCP, routes,
// firewall, or UCI.
package fips_carrier

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	magic           = "TGFC"
	version    byte = 1
	peerIDSize      = 16
	tagSize         = sha256.Size
	headerSize      = len(magic) + 1 + 1 + peerIDSize + 8 + 2
	// 1280-byte IPv6 minimum MTU - 48 bytes IPv6/UDP headers - 64 bytes frame
	// header/authentication overhead leaves 1168 bytes for caller payload.
	MaxPayloadSize = 1168
)

var (
	ErrInvalidRole  = errors.New("fips_carrier: role must be client or server")
	ErrInvalidKey   = errors.New("fips_carrier: key must be at least 32 bytes")
	ErrInvalidPeer  = errors.New("fips_carrier: peer ID must be exactly 16 bytes")
	ErrFrame        = errors.New("fips_carrier: malformed frame")
	ErrPeer         = errors.New("fips_carrier: frame is from an untrusted peer")
	ErrAuth         = errors.New("fips_carrier: frame authentication failed")
	ErrTooLarge     = errors.New("fips_carrier: payload exceeds MTU-safe bound")
	ErrBackpressure = errors.New("fips_carrier: bounded queue is full")
)

type Role string

const (
	RoleClient Role = "client"
	RoleServer Role = "server"
)

// Config fixes the mutually authenticated peer boundary. A carrier is usable
// only with a configured role, a 128-bit peer ID, and a high-entropy shared
// key. The key is caller-owned secret material and must not be logged.
type Config struct {
	Role   Role
	PeerID []byte
	Key    []byte
}

// Carrier authenticates one fixed peer. Sequence numbers make loss and
// reordering observable to the consuming transport; this package deliberately
// does not retransmit, reorder, or infer delivery.
type Carrier struct {
	role   Role
	peerID [peerIDSize]byte
	key    []byte
}

func New(cfg Config) (*Carrier, error) {
	if cfg.Role != RoleClient && cfg.Role != RoleServer {
		return nil, ErrInvalidRole
	}
	if len(cfg.PeerID) != peerIDSize {
		return nil, ErrInvalidPeer
	}
	if len(cfg.Key) < 32 {
		return nil, ErrInvalidKey
	}
	c := &Carrier{role: cfg.Role, key: append([]byte(nil), cfg.Key...)}
	copy(c.peerID[:], cfg.PeerID)
	return c, nil
}

func (c *Carrier) Role() Role { return c.role }

// Frame returns a fixed-format, authenticated datagram. The caller supplies
// the sequence number so it can apply its own loss/reorder/rollback policy.
func (c *Carrier) Frame(sequence uint64, payload []byte) ([]byte, error) {
	if c == nil {
		return nil, errors.New("fips_carrier: nil carrier")
	}
	if len(payload) > MaxPayloadSize {
		return nil, ErrTooLarge
	}
	frame := make([]byte, headerSize+len(payload)+tagSize)
	copy(frame, magic)
	frame[4] = version
	frame[5] = roleByte(c.role)
	copy(frame[6:6+peerIDSize], c.peerID[:])
	binary.BigEndian.PutUint64(frame[6+peerIDSize:6+peerIDSize+8], sequence)
	binary.BigEndian.PutUint16(frame[6+peerIDSize+8:headerSize], uint16(len(payload)))
	copy(frame[headerSize:], payload)
	copy(frame[headerSize+len(payload):], c.tag(frame[:headerSize+len(payload)]))
	return frame, nil
}

// Parse validates a frame before returning caller data. It permits any sequence
// number: UDP loss and reordering are facts to report to the FIPS-side owner,
// not conditions this primitive silently rewrites.
func (c *Carrier) Parse(frame []byte) (sequence uint64, payload []byte, err error) {
	if c == nil {
		return 0, nil, errors.New("fips_carrier: nil carrier")
	}
	if len(frame) < headerSize+tagSize || string(frame[:4]) != magic || frame[4] != version {
		return 0, nil, ErrFrame
	}
	if frame[5] != roleByte(oppositeRole(c.role)) {
		return 0, nil, ErrPeer
	}
	if !hmac.Equal(frame[6:6+peerIDSize], c.peerID[:]) {
		return 0, nil, ErrPeer
	}
	length := int(binary.BigEndian.Uint16(frame[6+peerIDSize+8 : headerSize]))
	if length > MaxPayloadSize || len(frame) != headerSize+length+tagSize {
		return 0, nil, ErrFrame
	}
	bodyEnd := headerSize + length
	if !hmac.Equal(frame[bodyEnd:], c.tag(frame[:bodyEnd])) {
		return 0, nil, ErrAuth
	}
	return binary.BigEndian.Uint64(frame[6+peerIDSize : 6+peerIDSize+8]), append([]byte(nil), frame[headerSize:bodyEnd]...), nil
}

func roleByte(role Role) byte {
	if role == RoleClient {
		return 1
	}
	return 2
}

func oppositeRole(role Role) Role {
	if role == RoleClient {
		return RoleServer
	}
	return RoleClient
}

func (c *Carrier) tag(body []byte) []byte {
	mac := hmac.New(sha256.New, c.key)
	_, _ = mac.Write(body)
	return mac.Sum(nil)
}

// NewPeerID makes an opaque fixed peer boundary. It is generated during an
// explicit provisioning flow, never from an endpoint address or router state.
func NewPeerID() ([]byte, error) {
	id := make([]byte, peerIDSize)
	if _, err := rand.Read(id); err != nil {
		return nil, fmt.Errorf("fips_carrier: generate peer ID: %w", err)
	}
	return id, nil
}

// Queue is an explicit bounded handoff between a carrier socket owner and its
// consumer. Full queues reject new frames rather than growing memory or hiding
// backpressure. Queue has no goroutines and no network side effects.
type Queue struct {
	frames [][]byte
	limit  int
}

func NewQueue(limit int) (*Queue, error) {
	if limit < 1 {
		return nil, errors.New("fips_carrier: queue limit must be positive")
	}
	return &Queue{limit: limit}, nil
}

func (q *Queue) Push(frame []byte) error {
	if q == nil || len(q.frames) >= q.limit {
		return ErrBackpressure
	}
	q.frames = append(q.frames, append([]byte(nil), frame...))
	return nil
}

func (q *Queue) Pop() ([]byte, bool) {
	if q == nil || len(q.frames) == 0 {
		return nil, false
	}
	frame := q.frames[0]
	q.frames = q.frames[1:]
	return frame, true
}

func (q *Queue) Len() int {
	if q == nil {
		return 0
	}
	return len(q.frames)
}
