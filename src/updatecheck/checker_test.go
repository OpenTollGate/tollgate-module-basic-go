package updatecheck

import (
	"context"
	"errors"
	"testing"
	"time"
)

func testChecker(t *testing.T, installed, channel string, fetch func(context.Context, string) (Release, error)) *Checker {
	t.Helper()
	if channel == "" {
		channel = ChannelStable
	}
	return NewChecker(Options{
		Installed: installed,
		Channel:   func() string { return channel },
		Fetch:     fetch,
	})
}

func staticFetch(rel Release, err error) func(context.Context, string) (Release, error) {
	return func(context.Context, string) (Release, error) { return rel, err }
}

func TestStatusBeforeFirstCheckIsStarting(t *testing.T) {
	c := testChecker(t, "v0.6.0", "", staticFetch(Release{}, nil))
	st := c.Status()
	if st.State != StateStarting {
		t.Fatalf("state before any check = %s, want %s", st.State, StateStarting)
	}
	if st.Installed != "v0.6.0" || st.Channel != ChannelStable {
		t.Fatalf("status must report installed/channel even before a check: %+v", st)
	}
	if st.UpdateAvailable {
		t.Fatal("starting must never claim an update is available")
	}
}

func TestCheckUpToDate(t *testing.T) {
	c := testChecker(t, "v0.6.0", ChannelStable, staticFetch(Release{Version: "v0.6.0", Link: "https://example.invalid/v0.6.0"}, nil))
	st := c.Check(context.Background())
	if st.State != StateUpToDate {
		t.Fatalf("state = %s (%s), want up_to_date", st.State, st.Reason)
	}
	if st.UpdateAvailable {
		t.Fatal("up_to_date must not set update_available")
	}
	if st.CheckedAt.IsZero() {
		t.Fatal("a completed check must stamp checked_at")
	}
	if st.Latest == nil || st.Latest.Version != "v0.6.0" {
		t.Fatalf("latest must be reported: %+v", st.Latest)
	}
}

func TestCheckUpdateAvailable(t *testing.T) {
	c := testChecker(t, "v0.6.0-rc4", ChannelStable, staticFetch(Release{Version: "v0.6.0", Link: "https://example.invalid/v0.6.0"}, nil))
	st := c.Check(context.Background())
	if st.State != StateOK {
		t.Fatalf("state = %s (%s), want ok", st.State, st.Reason)
	}
	if !st.UpdateAvailable {
		t.Fatal("a newer published release must set update_available")
	}
}

func TestCheckInstalledAheadOfFeedIsNotUpToDate(t *testing.T) {
	// A rolled-back feed or a locally built newer binary. Reporting
	// "up to date" would hide the divergence; the honest answer is ok with
	// update_available=false and a reason.
	c := testChecker(t, "v0.7.0", ChannelStable, staticFetch(Release{Version: "v0.6.0"}, nil))
	st := c.Check(context.Background())
	if st.UpdateAvailable {
		t.Fatal("must not offer a downgrade")
	}
	if st.State != StateOK {
		t.Fatalf("state = %s, want ok", st.State)
	}
	if st.Reason == "" {
		t.Fatal("the divergence must be explained in reason")
	}
}

func TestCheckUnorderableInstalledIsUnknown(t *testing.T) {
	for _, installed := range []string{"dev", "unknown", "", "main.574.2796d96"} {
		c := testChecker(t, installed, ChannelStable, staticFetch(Release{Version: "v0.6.0"}, nil))
		st := c.Check(context.Background())
		if st.State != StateUnknown {
			t.Fatalf("installed %q: state = %s, want unknown (never up_to_date)", installed, st.State)
		}
		if st.UpdateAvailable {
			t.Fatalf("installed %q: an unorderable installed version must not offer an update", installed)
		}
	}
}

func TestCheckUnorderableLatestIsUnknown(t *testing.T) {
	c := testChecker(t, "v0.6.0", ChannelStable, staticFetch(Release{Version: "main.574.2796d96"}, nil))
	if st := c.Check(context.Background()); st.State != StateUnknown {
		t.Fatalf("state = %s, want unknown", st.State)
	}
}

func TestCheckOffline(t *testing.T) {
	c := testChecker(t, "v0.6.0", ChannelStable, staticFetch(Release{}, &FetchError{Kind: FetchOffline, Reason: "dial tcp: no route"}))
	st := c.Check(context.Background())
	if st.State != StateOffline {
		t.Fatalf("state = %s, want offline", st.State)
	}
	if st.UpdateAvailable || st.Latest != nil {
		t.Fatal("an offline check must not report a latest release")
	}
	if st.Reason == "" {
		t.Fatal("offline must carry a reason")
	}
}

func TestCheckUnexpectedPayloadIsUnknownNotUpToDate(t *testing.T) {
	c := testChecker(t, "v0.6.0", ChannelStable, staticFetch(Release{}, &FetchError{Kind: FetchUnexpected, Reason: "content-type text/html"}))
	if st := c.Check(context.Background()); st.State != StateUnknown {
		t.Fatalf("state = %s, want unknown", st.State)
	}
}

func TestCheckNoRelease(t *testing.T) {
	c := testChecker(t, "v0.6.0", ChannelAlpha, staticFetch(Release{}, &FetchError{Kind: FetchNoRelease, Reason: "no entries"}))
	if st := c.Check(context.Background()); st.State != StateNoRelease {
		t.Fatalf("state = %s, want no_release", st.State)
	}
}

func TestCheckConflict(t *testing.T) {
	c := testChecker(t, "v0.6.0", ChannelStable, staticFetch(Release{}, &FetchError{Kind: FetchConflict, Reason: "two entries"}))
	if st := c.Check(context.Background()); st.State != StateConflict {
		t.Fatalf("state = %s, want conflict", st.State)
	}
}

func TestCheckUnsupportedTargetSkipsTheNetwork(t *testing.T) {
	fetched := false
	c := NewChecker(Options{
		Installed:       "v0.6.0",
		Channel:         func() string { return ChannelStable },
		TargetSupported: func() bool { return false },
		Fetch: func(context.Context, string) (Release, error) {
			fetched = true
			return Release{}, nil
		},
	})
	st := c.Check(context.Background())
	if st.State != StateUnsupportedTarget {
		t.Fatalf("state = %s, want unsupported_target", st.State)
	}
	if fetched {
		t.Fatal("an unsupported target must not make a network call")
	}
}

func TestCheckRejectsUnknownChannel(t *testing.T) {
	fetched := false
	c := NewChecker(Options{
		Installed: "v0.6.0",
		Channel:   func() string { return "beta" },
		Fetch: func(context.Context, string) (Release, error) {
			fetched = true
			return Release{Version: "v0.6.0"}, nil
		},
	})
	st := c.Check(context.Background())
	if st.State != StateUnknown {
		t.Fatalf("state = %s, want unknown for an unrecognised channel", st.State)
	}
	if fetched {
		t.Fatal("an unrecognised channel must not silently fall back to stable")
	}
}

func TestCheckEmptyChannelMeansStable(t *testing.T) {
	var gotChannel string
	c := NewChecker(Options{
		Installed: "v0.6.0",
		Channel:   func() string { return "" },
		Fetch: func(_ context.Context, channel string) (Release, error) {
			gotChannel = channel
			return Release{Version: "v0.6.0"}, nil
		},
	})
	if st := c.Check(context.Background()); st.Channel != ChannelStable {
		t.Fatalf("empty channel must report stable, got %q", st.Channel)
	}
	if gotChannel != ChannelStable {
		t.Fatalf("empty channel must fetch stable, got %q", gotChannel)
	}
}

func TestStatusIsTheCachedResult(t *testing.T) {
	calls := 0
	c := testChecker(t, "v0.6.0-rc4", ChannelStable, func(context.Context, string) (Release, error) {
		calls++
		return Release{Version: "v0.6.0"}, nil
	})
	if st := c.Status(); st.State != StateStarting {
		t.Fatalf("pre-check = %s", st.State)
	}
	checked := c.Check(context.Background())
	cached := c.Status()
	if calls != 1 {
		t.Fatalf("Status must not refetch: fetch calls = %d", calls)
	}
	if cached.State != checked.State || !cached.CheckedAt.Equal(checked.CheckedAt) {
		t.Fatalf("cached status differs: %+v vs %+v", cached, checked)
	}
}

func TestNextDelayBackoffAndCache(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c := NewChecker(Options{
		Installed: "v0.6.0",
		Channel:   func() string { return ChannelStable },
		Now:       func() time.Time { return now },
		Fetch:     staticFetch(Release{}, &FetchError{Kind: FetchOffline}),
	})
	// The failure ladder is driven by completed attempts: 1h, 6h, 24h, then
	// 24h forever. Before the first attempt the loop's next delay is the
	// success cache, which is why the first assertion follows a Check.
	c.Check(context.Background())
	if got := c.NextDelay(); got != time.Hour {
		t.Fatalf("first failure backoff = %v, want 1h", got)
	}
	c.Check(context.Background())
	if got := c.NextDelay(); got != 6*time.Hour {
		t.Fatalf("second failure backoff = %v, want 6h", got)
	}
	c.Check(context.Background())
	if got := c.NextDelay(); got != 24*time.Hour {
		t.Fatalf("third failure backoff = %v, want 24h", got)
	}
	c.Check(context.Background())
	if got := c.NextDelay(); got != 24*time.Hour {
		t.Fatalf("backoff must cap at 24h, got %v", got)
	}

	ok := testChecker(t, "v0.6.0", ChannelStable, staticFetch(Release{Version: "v0.6.0"}, nil))
	ok.Check(context.Background())
	if got := ok.NextDelay(); got != 24*time.Hour {
		t.Fatalf("successful check caches for 24h, got %v", got)
	}
}

func TestJitterOnlyTouchesSuccessCache(t *testing.T) {
	c := NewChecker(Options{
		Installed: "v0.6.0",
		Channel:   func() string { return ChannelStable },
		Fetch:     staticFetch(Release{Version: "v0.6.0"}, nil),
		Jitter:    func(d time.Duration) time.Duration { return d - time.Hour },
	})
	c.Check(context.Background())
	if got := c.NextDelay(); got != 23*time.Hour {
		t.Fatalf("jitter must apply to the success cache, got %v", got)
	}
}

func TestStartChecksAndCaches(t *testing.T) {
	c := testChecker(t, "v0.6.0", ChannelStable, staticFetch(Release{Version: "v0.6.0"}, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx, 0)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.Status().State == StateUpToDate {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Start did not complete a check: %+v", c.Status())
}

func TestFetchErrorNeverEmpty(t *testing.T) {
	err := &FetchError{Kind: FetchOffline}
	if err.Error() == "" {
		t.Fatal("an error must render something")
	}
	var fe *FetchError
	if errors.As(errors.New("plain"), &fe) {
		t.Fatal("a plain error must not be mistaken for a fetch error")
	}
}
