package seller

import (
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/nbd-wtf/go-nostr"
)

// Publisher signs the current and next period's certificates, publishes
// them, and advances their OpenTimestamps proofs.
type Publisher struct {
	Service      *Service
	MerchantPriv string
	Relays       []string
	Logger       func(format string, args ...any)
}

func (p Publisher) logf(format string, args ...any) {
	if p.Logger != nil {
		p.Logger(format, args...)
		return
	}
	log.Printf(format, args...)
}

// RunOnce does one publisher pass at now.
func (p Publisher) RunOnce(ctx context.Context, now time.Time) error {
	if p.Service == nil || p.MerchantPriv == "" || len(p.Relays) == 0 {
		return nil
	}
	current := exitproto.PeriodOf(uint64(now.Unix()))
	for _, period := range []uint64{current, current + 1} {
		set, err := p.Service.EnsurePeriod(period)
		if err != nil {
			return err
		}
		ev := &nostr.Event{
			Kind:      30078,
			CreatedAt: nostr.Timestamp(exitproto.Made(period)),
			Tags:      tags(set.CertificateTags()),
			Content:   "",
		}
		if err := ev.Sign(p.MerchantPriv); err != nil {
			return fmt.Errorf("publisher: sign certificate for period %d: %w", period, err)
		}
		p.publish(ctx, ev)
		certID, err := exitproto.Hex32(ev.ID)
		if err != nil {
			return err
		}
		proof, err := p.Service.Stamp(ctx, certID, period, uint64(now.Unix()))
		if err != nil {
			p.logf("reputation publisher: period %d stamp: %v", period, err)
			continue
		}
		if proof != nil {
			p.publishProof(ctx, proof)
		}
	}
	return nil
}

func (p Publisher) publish(ctx context.Context, ev *nostr.Event) {
	for _, url := range p.Relays {
		url = strings.TrimSpace(url)
		if url == "" {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		relay, err := nostr.RelayConnect(cctx, url)
		if err != nil {
			p.logf("reputation publisher: relay %s: %v", url, err)
			cancel()
			continue
		}
		if err := relay.Publish(cctx, *ev); err != nil {
			p.logf("reputation publisher: relay %s refused certificate: %v", url, err)
		}
		relay.Close()
		cancel()
	}
}

func (p Publisher) publishProof(ctx context.Context, proof *StampProof) {
	ev := &nostr.Event{
		Kind:      1040,
		CreatedAt: nostr.Timestamp(proof.When),
		Tags: nostr.Tags{
			{"e", exitproto.Hex(proof.Certificate[:])},
			{"k", "30078"},
		},
		Content: base64.StdEncoding.EncodeToString(proof.OTS),
	}
	if err := ev.Sign(p.MerchantPriv); err != nil {
		p.logf("reputation publisher: sign proof: %v", err)
		return
	}
	p.publish(ctx, ev)
}

func tags(in [][]string) nostr.Tags {
	out := make(nostr.Tags, 0, len(in))
	for _, tag := range in {
		out = append(out, nostr.Tag(tag))
	}
	return out
}
