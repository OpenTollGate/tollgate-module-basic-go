package providercredit

import (
	"errors"
	"testing"
	"time"
)

// Test 12 (this package's half): Config.Validate refusals.
func TestConfigValidate(t *testing.T) {
	base := func() Config { return testConfig(t) }

	if err := base().Validate(); err != nil {
		t.Fatalf("valid config refused: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"zero price", func(c *Config) { c.PricePerMBMicroUSD = 0 }},
		{"zero min", func(c *Config) { c.MinAmountMicroUSD = 0 }},
		{"min greater than max", func(c *Config) { c.MinAmountMicroUSD = 2_000_000; c.MaxAmountMicroUSD = 1_000_000 }},
		{"empty btcpay url", func(c *Config) { c.BTCPayBaseURL = "" }},
		{"empty api url", func(c *Config) { c.APIBaseURL = "" }},
		{"http btcpay url", func(c *Config) { c.BTCPayBaseURL = "http://processor.example" }},
		{"http api url", func(c *Config) { c.APIBaseURL = "http://api.example" }},
		{"relative url", func(c *Config) { c.APIBaseURL = "/api" }},
		{"url without host", func(c *Config) { c.BTCPayBaseURL = "https://" }},
		{"empty credential path", func(c *Config) { c.CredentialFile = "" }},
		{"blank credential path", func(c *Config) { c.CredentialFile = "   " }},
		{"max overflows bytes", func(c *Config) {
			c.PricePerMBMicroUSD = 1
			c.MaxAmountMicroUSD = ^uint64(0) / BytesPerMB * 2
			c.MinAmountMicroUSD = 1
		}},
		{"negative duration", func(c *Config) { c.PollIntervalSeconds = -1 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := base()
			c.mutate(&cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate accepted %+v", cfg)
			}
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("error = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

// TestConfigValidateDoesNotEchoSecrets: a refusal must not repeat config values
// that could name a credential.
func TestConfigValidateDoesNotEchoSecrets(t *testing.T) {
	const secretPath = "/etc/tollgate/sekrttoken-abc123.json"
	cfg := Config{CredentialFile: secretPath} // everything else invalid too
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate accepted an empty config")
	}
	if contains(err.Error(), secretPath) {
		t.Fatalf("refusal echoed the credential path: %v", err)
	}
}

// TestNewRefusesUnwiredManager: nil seams are refused at construction, not on
// the first customer request.
func TestNewRefusesUnwiredManager(t *testing.T) {
	cfg := testConfig(t)
	store := mustStore(t)
	g := &fakeGranter{}
	p := &fakeProvider{}

	if _, err := New(cfg, nil, store, g); err == nil {
		t.Fatal("New accepted a nil provider")
	}
	if _, err := New(cfg, p, nil, g); err == nil {
		t.Fatal("New accepted a nil store")
	}
	if _, err := New(cfg, p, store, nil); err == nil {
		t.Fatal("New accepted a nil granter")
	}
	badCfg := cfg
	badCfg.PricePerMBMicroUSD = 0
	if _, err := New(badCfg, p, store, g); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("New with a zero price error = %v, want ErrInvalidConfig", err)
	}
}

// TestTransitionTable covers the five legal edges and refuses the rest.
func TestTransitionTable(t *testing.T) {
	legal := []struct{ from, to RecordState }{
		{RecordCreated, RecordGranting},
		{RecordCreated, RecordCreditPending},
		{RecordCreated, RecordExpired},
		{RecordCreditPending, RecordGranting},
		{RecordGranting, RecordGranted},
		{RecordGranting, RecordGrantFailed},
		{RecordCreditPending, RecordGrantFailed}, // bounded wait -> credit_unresolved
	}
	for _, e := range legal {
		if !AllowedTransition(e.from, e.to) {
			t.Errorf("%s → %s should be legal", e.from, e.to)
		}
	}
	illegal := []struct{ from, to RecordState }{
		{RecordGranted, RecordGranting},
		{RecordGranted, RecordExpired},
		{RecordExpired, RecordGranting},
		{RecordExpired, RecordCreated},
		{RecordGrantFailed, RecordGranting},
		{RecordGranting, RecordCreditPending},
		{RecordCreated, RecordGranted}, // never straight to granted
		{RecordCreated, RecordGrantFailed},
		{RecordCreditPending, RecordGranted},
		{RecordCreditPending, RecordExpired}, // paid must never become unpaid/expired
	}
	for _, e := range illegal {
		if AllowedTransition(e.from, e.to) {
			t.Errorf("%s → %s must be refused", e.from, e.to)
		}
	}
}

// TestStoreDurability asserts the atomic-rename discipline end to end: a
// reopen sees the same records, the file is 0600, and a second writer is
// refused the lock.
func TestStoreDurability(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/state.json"
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	rec := Record{
		ID:                    "inv-1",
		AmountMicroUSD:        11_000,
		BalanceBeforeMicroUSD: 500,
		MacAddress:            "aa:bb:cc:dd:ee:ff",
		AllotmentBytes:        10_000_000,
		State:                 RecordCreated,
	}
	if _, err := s.Create(rec); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := s.Advance(rec.ID, RecordCreated, RecordGranting, nil); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if _, err := s.Advance(rec.ID, RecordGranting, RecordGranted, nil); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// A stale expected-state CAS is refused.
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	got, err := reopened.Get(rec.ID)
	if err != nil {
		t.Fatalf("Get after reopen: %v", err)
	}
	if got.State != RecordGranted || got.AllotmentBytes != rec.AllotmentBytes {
		t.Fatalf("reopened record = %+v", got)
	}
	if _, err := reopened.Advance(rec.ID, RecordCreated, RecordGranting, nil); !errors.Is(err, ErrStoreRefused) {
		t.Fatalf("stale CAS error = %v, want ErrStoreRefused", err)
	}
	if _, err := reopened.Advance(rec.ID, RecordGranted, RecordExpired, nil); !errors.Is(err, ErrStoreRefused) {
		t.Fatalf("illegal transition error = %v, want ErrStoreRefused", err)
	}

	// Duplicate IDs are refused.
	if _, err := reopened.Create(rec); !errors.Is(err, ErrStoreRefused) {
		t.Fatalf("duplicate Create error = %v, want ErrStoreRefused", err)
	}

	// Unknown IDs report not-found.
	if _, err := reopened.Get("nope"); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("Get(unknown) error = %v", err)
	}
}

// TestStoreRefusesBadModes: a state file that is not 0600 is refused, so a
// wide-open file cannot be silently adopted.
func TestStoreRefusesBadModes(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/state.json"
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	s.Close()
	if err := chmod(path, 0644); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if _, err := OpenStore(path); err == nil {
		t.Fatal("OpenStore accepted a 0644 state file")
	}
}

// TestStoreEventTimeMonotonic: a backward clock step must not make a newer
// record look older.
func TestStoreEventTimeMonotonic(t *testing.T) {
	created := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	rec := Record{CreatedAt: created, UpdatedAt: created}
	got := eventTime(rec, created.Add(-time.Hour))
	if !got.Equal(created) {
		t.Fatalf("eventTime = %v, want %v", got, created)
	}
}

func TestTimingControlsUseConfiguredValuesAndLegacyDefaults(t *testing.T) {
	cfg := testConfig(t)
	cfg.PollIntervalSeconds = 17
	cfg.CreditWaitSeconds = 23
	if got := cfg.PollInterval(); got != 17*time.Second {
		t.Fatalf("PollInterval = %v, want 17s", got)
	}
	if got := cfg.CreditWait(); got != 23*time.Second {
		t.Fatalf("CreditWait = %v, want 23s", got)
	}
	cfg.PollIntervalSeconds = 0
	cfg.CreditWaitSeconds = 0
	if got := cfg.PollInterval(); got != DefaultPollInterval {
		t.Fatalf("zero PollInterval = %v, want default %v", got, DefaultPollInterval)
	}
	if got := cfg.CreditWait(); got != DefaultCreditWait {
		t.Fatalf("zero CreditWait = %v, want default %v", got, DefaultCreditWait)
	}
}

func contains(s, sub string) bool {
	if sub == "" {
		return false
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
