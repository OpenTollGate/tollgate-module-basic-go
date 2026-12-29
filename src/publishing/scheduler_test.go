package publishing

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func TestPublishingSchedulerDisabledAndValidation(t *testing.T) {
	cfg := config_manager.PublishingConfig{Enabled: false, IntervalSeconds: 300}
	s, err := NewScheduler(cfg, time.Minute, func() Aggregate { return Aggregate{RouterCount: 1} }, func(context.Context, string, []byte) error {
		t.Fatal("disabled scheduler called sender")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EmitOnce(context.Background()); err != nil {
		t.Fatalf("disabled EmitOnce should be no-op: %v", err)
	}
	for _, interval := range []time.Duration{0, MinPublishInterval / 2, MaxPublishInterval + time.Second} {
		if _, err := NewScheduler(cfg, interval, func() Aggregate { return Aggregate{} }, func(context.Context, string, []byte) error { return nil }); err == nil {
			t.Fatalf("interval %s accepted", interval)
		}
	}
	if _, err := NewScheduler(cfg, time.Minute, nil, func(context.Context, string, []byte) error { return nil }); err == nil {
		t.Fatal("nil source accepted")
	}
}

func TestHTTPSenderDeliversCoarseJSONOnly(t *testing.T) {
	var gotBody []byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		gotBody = make([]byte, r.ContentLength)
		_, _ = r.Body.Read(gotBody)
		w.WriteHeader(204)
	}))
	defer srv.Close()
	cfg := config_manager.PublishingConfig{Enabled: true, Endpoint: srv.URL, IntervalSeconds: 300}
	s, err := NewScheduler(cfg, time.Minute, func() Aggregate {
		return Aggregate{RouterCount: 2, ActiveSessions: 5, BytesServed: 99}
	}, (HTTPSender{Client: srv.Client()}).Send)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EmitOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var fields map[string]interface{}
	if err := json.Unmarshal(gotBody, &fields); err != nil {
		t.Fatalf("invalid payload: %v: %s", err, gotBody)
	}
	if len(fields) != 4 || fields["router_count"].(float64) != 2 {
		t.Fatalf("unexpected coarse payload: %s", gotBody)
	}
	if strings.Contains(string(gotBody), "ssid") || strings.Contains(string(gotBody), "password") {
		t.Fatalf("sensitive data in payload: %s", gotBody)
	}
}

func TestHTTPSenderRejectsNon2xxAndSchedulerRunCancels(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer srv.Close()
	err := (HTTPSender{Client: srv.Client()}).Send(context.Background(), srv.URL, []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("500 response not reported: %v", err)
	}
	cfg := config_manager.PublishingConfig{Enabled: true, Endpoint: srv.URL, IntervalSeconds: 300}
	s, _ := NewScheduler(cfg, time.Minute, func() Aggregate { return Aggregate{RouterCount: 1} }, func(context.Context, string, []byte) error { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop on cancel")
	}
}
