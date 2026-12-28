package publishing

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

const (
	MinPublishInterval = 60 * time.Second
	MaxPublishInterval = 24 * time.Hour
)

// Sender delivers one validated coarse payload to the configured HTTPS
// endpoint. It is injectable for tests; production uses HTTPSender.
type Sender func(ctx context.Context, endpoint string, payload []byte) error

// HTTPSender posts the JSON payload with a bounded timeout and requires 2xx.
type HTTPSender struct {
	Client *http.Client
}

func (s HTTPSender) Send(ctx context.Context, endpoint string, payload []byte) error {
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("publishing: endpoint returned status %d", resp.StatusCode)
	}
	return nil
}

// Scheduler emits aggregate payloads only when explicitly enabled. It performs
// no I/O in construction and creates no goroutine unless Run is called.
type Scheduler struct {
	cfg      config_manager.PublishingConfig
	interval time.Duration
	source   func() Aggregate
	sender   Sender
}

func NewScheduler(cfg config_manager.PublishingConfig, interval time.Duration, source func() Aggregate, sender Sender) (*Scheduler, error) {
	if interval < MinPublishInterval || interval > MaxPublishInterval {
		return nil, fmt.Errorf("publishing: interval must be %s..%s", MinPublishInterval, MaxPublishInterval)
	}
	if source == nil || sender == nil {
		return nil, fmt.Errorf("publishing: source and sender are required")
	}
	return &Scheduler{cfg: cfg, interval: interval, source: source, sender: sender}, nil
}

func (s *Scheduler) EmitOnce(ctx context.Context) error {
	if s == nil || !s.cfg.Enabled {
		return nil
	}
	payload, err := BuildPayload(s.cfg, s.source())
	if err != nil {
		return err
	}
	return s.sender(ctx, s.cfg.Endpoint, payload)
}

func (s *Scheduler) Run(ctx context.Context) {
	if s == nil || !s.cfg.Enabled {
		return
	}
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.EmitOnce(ctx)
		}
	}
}
