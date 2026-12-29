//go:build livefeed

package updatecheck

// This file is a manual verification harness, not part of the suite: it is
// behind the `livefeed` build tag so the normal `go test ./...` never touches
// the network. Run it deliberately:
//
//	go test -tags livefeed -run TestLiveFeed -v ./updatecheck/
//
// It exists so the "does this work against the real source" question has an
// answer with pasted output rather than an inference from a fixture.

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestLiveFeedReportsTheRealChannelHeads(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f := NewFetcher(nil, "")

	for _, channel := range []string{ChannelStable, ChannelAlpha} {
		tag, err := f.LatestReleaseTag(ctx, channel)
		if err != nil {
			t.Fatalf("channel %s: %v", channel, err)
		}
		t.Logf("LIVE channel=%-6s latest=%s", channel, tag)

		for _, current := range []string{"v0.6.0-rc4", "v0.6.0-rc6", "v0.6.0-g9364f2e", "v0.6.0"} {
			rel := CompareVersions(current, tag)
			t.Logf("LIVE   current=%-18s vs latest=%-14s => %s", current, tag, rel)
		}
	}
}

func TestLiveFeedCheckerEndToEnd(t *testing.T) {
	c := NewChecker(Options{
		Current: func() string { return "v0.6.0-rc4" },
		Channel: func() string { return ChannelStable },
	})
	status := c.CheckNow(context.Background())
	fmt.Printf("LIVE checker: current=%s latest=%s update_available=%v comparable=%v channel=%s checked_at=%s err=%q\n",
		status.Current, status.Latest, status.UpdateAvailable, status.Comparable,
		status.Channel, status.CheckedAt.Format(time.RFC3339), status.Err)
	if status.Err != "" {
		t.Fatalf("live check failed: %s", status.Err)
	}
	if !status.Comparable || !status.UpdateAvailable {
		t.Fatalf("a v0.6.0-rc4 router must see the stable channel's v0.6.0 as newer: %+v", status)
	}
}
