package updatecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// State is the reported outcome of the most recent check. Every state is
// rendered as something an operator can act on; `unknown` must render as
// "check now", never as "up to date" (the #1078-class lie in a new costume).
type State string

const (
	StateStarting          State = "starting"
	StateOK                State = "ok"
	StateUpToDate          State = "up_to_date"
	StateNoRelease         State = "no_release"
	StateOffline           State = "offline"
	StateUnsupportedTarget State = "unsupported_target"
	StateConflict          State = "conflict"
	StateUnknown           State = "unknown"
)

// Latest is the newest release the channel carries, as published.
type Latest struct {
	Version   string    `json:"version"`
	Link      string    `json:"link"`
	Published time.Time `json:"published,omitempty"`
}

// Status is the whole externally visible answer. `state` is always present;
// `latest` is nil with a reason whenever the check could not establish one.
type Status struct {
	Installed       string    `json:"installed"`
	Channel         string    `json:"channel"`
	CheckedAt       time.Time `json:"checked_at,omitempty"`
	Source          string    `json:"source"`
	Latest          *Latest   `json:"latest"`
	UpdateAvailable bool      `json:"update_available"`
	State           State     `json:"state"`
	Reason          string    `json:"reason,omitempty"`
}

// Options wires the checker. Every dependency is injectable so the state
// matrix is testable without a network or a clock.
type Options struct {
	// Installed is the running binary's version (cli.Version). It is NEVER the
	// package version: a feed-built ipk has control Version 0.6.0-r1 while the
	// binary embeds v0.6.0-g<hex>, and comparing the wrong one yields a
	// permanent false answer.
	Installed string
	// Channel reads the live config value. Empty means stable.
	Channel func() string
	// TargetSupported reports whether this deployment is on the apk lane. A
	// nil function means supported.
	TargetSupported func() bool
	// Fetch performs the single feed read. Nil uses the real feed.
	Fetch func(ctx context.Context, channel string) (Release, error)
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Jitter perturbs the success cache. Nil means no jitter.
	Jitter func(time.Duration) time.Duration
	// SuccessTTL is the cache lifetime after a successful check.
	SuccessTTL time.Duration
	// Backoff is the failure schedule, last value repeated once exhausted.
	Backoff []time.Duration
}

// Checker owns the cached status. Its zero value is not usable; construct with
// NewChecker.
type Checker struct {
	mu        sync.Mutex
	opts      Options
	status    Status
	failures  int
	nextDelay time.Duration
}

func NewChecker(opts Options) *Checker {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.SuccessTTL <= 0 {
		opts.SuccessTTL = 24 * time.Hour
	}
	if len(opts.Backoff) == 0 {
		opts.Backoff = []time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour}
	}
	if opts.Fetch == nil {
		f := NewFetcher(nil)
		opts.Fetch = f.Fetch
	}
	channel := ChannelStable
	if opts.Channel != nil {
		if v := normalizeChannel(opts.Channel()); v != "" {
			channel = v
		}
	}
	return &Checker{
		opts: opts,
		status: Status{
			Installed: opts.Installed,
			Channel:   channel,
			Source:    FeedURL,
			State:     StateStarting,
		},
	}
}

func normalizeChannel(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

// Status returns the cached result without touching the network. Before the
// first check it is StateStarting.
func (c *Checker) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return copyStatus(c.status)
}

func copyStatus(s Status) Status {
	out := s
	if s.Latest != nil {
		latest := *s.Latest
		out.Latest = &latest
	}
	return out
}

// NextDelay is how long the loop should wait before the next attempt.
func (c *Checker) NextDelay() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nextDelay <= 0 {
		return c.opts.SuccessTTL
	}
	return c.nextDelay
}

// Check performs one check and stores the result. It is safe to call
// concurrently with Status; calls are not serialised against each other beyond
// the final store, which is fine because they are identical reads.
func (c *Checker) Check(ctx context.Context) Status {
	rawChannel := ""
	if c.opts.Channel != nil {
		rawChannel = c.opts.Channel()
	}
	channel := normalizeChannel(rawChannel)
	if channel == "" {
		channel = ChannelStable
	}

	st := Status{
		Installed: c.opts.Installed,
		Channel:   channel,
		Source:    FeedURL,
	}

	if channel != ChannelStable && channel != ChannelAlpha {
		return c.store(st, StateUnknown, fmt.Sprintf("configured channel %q is not one of %s|%s", rawChannel, ChannelStable, ChannelAlpha), false)
	}
	if c.opts.TargetSupported != nil && !c.opts.TargetSupported() {
		return c.store(st, StateUnsupportedTarget,
			"package updates apply to the apk lane (OpenWrt 25.12+) only; this image is on the frozen 24.10/ipk security lane", true)
	}
	if _, ok := ParseVersion(st.Installed); !ok {
		return c.store(st, StateUnknown, fmt.Sprintf("installed version %q is not orderable (dev or branch build) — cannot compare", st.Installed), true)
	}

	rel, err := c.opts.Fetch(ctx, channel)
	if err != nil {
		var fe *FetchError
		if errors.As(err, &fe) {
			switch fe.Kind {
			case FetchOffline:
				return c.store(st, StateOffline, fe.Reason, false)
			case FetchNoRelease:
				return c.store(st, StateNoRelease, fe.Reason, true)
			case FetchConflict:
				return c.store(st, StateConflict, fe.Reason, true)
			}
		}
		return c.store(st, StateUnknown, err.Error(), false)
	}

	if _, ok := ParseVersion(rel.Version); !ok {
		return c.store(st, StateUnknown, fmt.Sprintf("published version %q is not orderable", rel.Version), false)
	}

	st.Latest = &Latest{Version: rel.Version, Link: rel.Link, Published: rel.Published}
	switch VersionRelation(rel.Version, st.Installed) {
	case Same:
		return c.store(st, StateUpToDate, "", true)
	case Newer:
		st.UpdateAvailable = true
		return c.store(st, StateOK, "", true)
	case Older:
		// The router is ahead of the feed: a rolled-back channel or a local
		// build. This is not an update, and calling it "up to date" would hide
		// the divergence.
		return c.store(st, StateOK,
			fmt.Sprintf("installed %s is newer than the newest published release %s on channel %s", st.Installed, rel.Version, channel), true)
	default:
		return c.store(st, StateUnknown, "versions could not be ordered", false)
	}
}

// store records the outcome and advances the retry/cache schedule. `completed`
// means the check reached a durable conclusion (including up_to_date), so it
// takes the long cache; transport or payload failures take the backoff ladder
// instead of hammering an offline source.
func (c *Checker) store(st Status, state State, reason string, completed bool) Status {
	st.State = state
	st.Reason = reason
	st.CheckedAt = c.opts.Now()

	c.mu.Lock()
	defer c.mu.Unlock()
	if completed {
		c.failures = 0
		delay := c.opts.SuccessTTL
		if c.opts.Jitter != nil {
			delay = c.opts.Jitter(delay)
		}
		if delay > 0 {
			c.nextDelay = delay
		}
	} else {
		c.failures++
		idx := c.failures - 1
		if idx >= len(c.opts.Backoff) {
			idx = len(c.opts.Backoff) - 1
		}
		c.nextDelay = c.opts.Backoff[idx]
	}
	c.status = copyStatus(st)
	return copyStatus(st)
}

// Start runs the checker loop until ctx is cancelled. firstDelay models the
// daemon wiring: the plan asks for ~60s after the API is ready so the update
// check never competes with startup.
func (c *Checker) Start(ctx context.Context, firstDelay time.Duration) {
	go func() {
		if firstDelay > 0 {
			select {
			case <-time.After(firstDelay):
			case <-ctx.Done():
				return
			}
		}
		for {
			checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			c.Check(checkCtx)
			cancel()

			delay := c.NextDelay()
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return
			}
		}
	}()
}
