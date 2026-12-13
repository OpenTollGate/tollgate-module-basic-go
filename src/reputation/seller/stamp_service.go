package seller

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
)

// StampProof is a finished OpenTimestamps proof for one certificate.
type StampProof struct {
	Certificate [32]byte
	OTS         []byte
	Height      uint32
	When        uint64
}

// Stamp advances one certificate's stamp: submit on first use, ask the
// calendar later, and return the proof once a block holds it. nil means
// waiting or not sent yet.
func (s *Service) Stamp(ctx context.Context, certificate [32]byte, period, now uint64) (*StampProof, error) {
	key := hex.EncodeToString(certificate[:])
	rec, ok, err := s.store.LoadStamp(key)
	if err != nil {
		return nil, err
	}
	if ok && rec.OTS != "" {
		ots, err := base64.StdEncoding.DecodeString(rec.OTS)
		if err != nil {
			return nil, err
		}
		return &StampProof{Certificate: certificate, OTS: ots, Height: rec.Height, When: rec.When}, nil
	}
	if !ok {
		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			return nil, err
		}
		committed := stampDigest(certificate[:], nonce)
		calendar, err := s.submitStamp(ctx, committed)
		if err != nil {
			return nil, err
		}
		rec = &stampRecord{
			Period:    period,
			Nonce:     hex.EncodeToString(nonce),
			Committed: hex.EncodeToString(committed),
			Calendar:  calendar,
			Since:     now,
		}
		if err := s.store.SaveStamp(key, rec); err != nil {
			return nil, err
		}
		if calendar == "" {
			return nil, nil
		}
	}
	if rec.Calendar == "" {
		committed, err := hex.DecodeString(rec.Committed)
		if err != nil {
			return nil, err
		}
		calendar, err := s.submitStamp(ctx, committed)
		if err != nil || calendar == "" {
			return nil, err
		}
		rec.Calendar = calendar
		if err := s.store.SaveStamp(key, rec); err != nil {
			return nil, err
		}
	}
	committed, err := hex.DecodeString(rec.Committed)
	if err != nil {
		return nil, err
	}
	status, body, err := stampGET(ctx, rec.Calendar+"/timestamp/"+hex.EncodeToString(committed), otsAccept)
	if err != nil || status != 200 {
		return nil, nil
	}
	node, err := parseOTS(body)
	if err != nil {
		return nil, nil
	}
	path, height, ok := bitcoinPath(node, nil)
	if !ok {
		return nil, nil
	}
	headers := s.Headers
	if headers == nil {
		headers = exitproto.Explorer{}
	}
	header, err := headers.Header(ctx, height)
	if err != nil {
		return nil, nil
	}
	if !exitproto.Holds(header, &exitproto.Attested{Message: node.msg}) {
		return nil, fmt.Errorf("seller: calendar says block %d holds the certificate, and it does not", height)
	}
	when := exitproto.BlockTime(header)
	if when > exitproto.Latest(period) {
		return nil, nil
	}
	nonce, err := hex.DecodeString(rec.Nonce)
	if err != nil {
		return nil, err
	}
	ots, err := BuildProof(certificate[:], nonce, path, height)
	if err != nil {
		return nil, err
	}
	rec.OTS = base64.StdEncoding.EncodeToString(ots)
	rec.Height = height
	rec.When = when
	if err := s.store.SaveStamp(key, rec); err != nil {
		return nil, err
	}
	return &StampProof{Certificate: certificate, OTS: ots, Height: height, When: when}, nil
}

func (s *Service) submitStamp(ctx context.Context, committed []byte) (string, error) {
	aggregators := DefaultAggregators
	took := 0
	calendar := ""
	for _, url := range aggregators {
		status, body, err := stampHTTP(ctx, url+"/digest", committed, otsAccept)
		if err != nil || status != 200 {
			continue
		}
		node, err := parseOTSReply(body, committed)
		if err != nil {
			continue
		}
		took++
		if uri := pendingCalendar(node); uri != "" && allowedCalendar(uri) {
			calendar = uri
		}
		if took >= 2 {
			break
		}
	}
	if took == 0 {
		return "", nil
	}
	return calendar, nil
}

func stampDigest(certificate, nonce []byte) []byte {
	joined := append(append([]byte(nil), certificate...), nonce...)
	sum := sha256.Sum256(joined)
	return sum[:]
}

// RunLoop publishes and stamps the current and next period's certificates
// every interval. It runs once immediately and then on the ticker.
func (p Publisher) RunLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Hour
	}
	run := func() {
		if err := p.RunOnce(ctx, time.Now().UTC()); err != nil {
			p.logf("reputation publisher: %v", err)
		}
	}
	run()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
