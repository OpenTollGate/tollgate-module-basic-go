package exitproto

import (
	"context"
	"fmt"
	"time"

	"github.com/nbd-wtf/go-nostr"
)

// Source supplies the events a reputation read needs. Relay implements it;
// tests use a fake.
type Source interface {
	Certificates(ctx context.Context, exit string, since, until int64) ([]*nostr.Event, error)
	Reports(ctx context.Context, exit string, since int64) ([]*nostr.Event, error)
	Proofs(ctx context.Context, exit string, since int64) ([]*nostr.Event, error)
}

// HeaderSource supplies a block header by height. The caller has checked it
// (hash and work); see ProofOfWork and BlockHash. A reader that has none
// shows no age.
type HeaderSource interface {
	Header(ctx context.Context, height uint32) ([]byte, error)
}

// Reader assembles one exit's published reputation.
type Reader struct {
	Source  Source
	Headers HeaderSource
	// CertificateLookback is how many 30-day periods of certificates to ask
	// for; the default is 4, as the relay on the mesh keeps.
	CertificateLookback uint64
}

// ExitReputation is what a reader shows of one exit.
type ExitReputation struct {
	Exit         string            `json:"exit"`
	Certificates []*Certificate    `json:"-"`
	Reports      []ReadReportEvent `json:"-"`
	Summary      Summary           `json:"summary"`
	Age          *Age              `json:"age,omitempty"`
	AgeShown     bool              `json:"age_shown"`
}

// ReadExit reads one exit's certificates, reports, summary and (where a
// HeaderSource is set) age at now. Events of another author are ignored.
func (r Reader) ReadExit(ctx context.Context, exitHex string, now uint64) (*ExitReputation, error) {
	exit, err := Hex32(exitHex)
	if err != nil {
		return nil, fmt.Errorf("reader: bad exit key: %w", err)
	}
	if r.Source == nil {
		return nil, fmt.Errorf("reader: no source")
	}
	lookback := r.CertificateLookback
	if lookback == 0 {
		lookback = 4
	}
	certSince := int64(now) - int64(lookback*Period)
	certEvents, err := r.Source.Certificates(ctx, exitHex, certSince, int64(now))
	if err != nil {
		return nil, err
	}
	certs := parseCertificates(exitHex, certEvents)
	reportEvents, err := r.Source.Reports(ctx, exitHex, int64(now-Shown))
	if err != nil {
		return nil, err
	}
	reports := parseReports(reportEvents, now)
	out := &ExitReputation{Exit: exitHex, Certificates: certs, Reports: reports}
	out.Summary = SummaryOf(exit, reports, certs, now)

	proofEvents, err := r.Source.Proofs(ctx, exitHex, certSince)
	if err == nil && r.Headers != nil {
		proofs := parseProofs(exitHex, proofEvents)
		out.Age, out.AgeShown = r.age(ctx, certs, proofs, now)
	}
	return out, nil
}

func parseCertificates(exitHex string, events []*nostr.Event) []*Certificate {
	var certs []*Certificate
	for _, ev := range events {
		if ev == nil || !sameHex(ev.PubKey, exitHex) {
			continue
		}
		cert, err := ReadCertificate(ev)
		if err != nil {
			continue
		}
		certs = append(certs, cert)
	}
	return certs
}

func parseReports(events []*nostr.Event, now uint64) []ReadReportEvent {
	var out []ReadReportEvent
	for _, ev := range events {
		if ev == nil {
			continue
		}
		report, err := ReadReport(ev, now)
		if err != nil {
			continue
		}
		author, err := Hex32(ev.PubKey)
		if err != nil {
			continue
		}
		id, err := Hex32(ev.ID)
		if err != nil {
			continue
		}
		out = append(out, ReadReportEvent{Author: author, CreatedAt: uint64(ev.CreatedAt), ID: id, Report: report})
	}
	return out
}

func parseProofs(exitHex string, events []*nostr.Event) []*Proof {
	var out []*Proof
	for _, ev := range events {
		if ev == nil || !sameHex(ev.PubKey, exitHex) {
			continue
		}
		proof, err := ReadProof(ev)
		if err != nil {
			continue
		}
		out = append(out, proof)
	}
	return out
}

func (r Reader) age(ctx context.Context, certs []*Certificate, proofs []*Proof, now uint64) (*Age, bool) {
	var pairs []AgeCertificate
	for _, cert := range certs {
		if cert.ID != ([32]byte{}) {
			pairs = append(pairs, AgeCertificate{ID: cert.ID, Certificate: cert})
		}
	}
	heights := make(map[uint32][]byte)
	header := func(height uint32) ([]byte, bool) {
		if h, ok := heights[height]; ok {
			return h, h != nil
		}
		h, err := r.Headers.Header(ctx, height)
		if err != nil {
			heights[height] = nil
			return nil, false
		}
		heights[height] = h
		return h, true
	}
	age, ok := AgeOf(pairs, proofs, header, now)
	if !ok {
		return nil, false
	}
	return &age, true
}

func sameHex(a, b string) bool {
	return len(a) == len(b) && toLowerHex(a) == toLowerHex(b)
}

// DefaultTimeout is a sensible relay/header read timeout.
const DefaultTimeout = 10 * time.Second
