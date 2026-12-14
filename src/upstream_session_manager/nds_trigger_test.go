package upstream_session_manager

import (
	"os"
	"testing"
)

// TestMain stubs the post-payment NDS poke for the whole package.
//
// The real poke is fire-and-forget by design, so a test that completes a
// bootstrap can leave it running. If it then logs while the next test has
// swapped logrus's output to a local buffer, -race reports a data race between
// the log write and that test's read. Stubbing it here keeps the goroutine
// bounded to the test that started it and removes the real HTTP call (and its
// 10s timeout) from the unit suite.
//
// Nothing in this package asserts the poke itself; it is a non-critical side
// effect of a successful payment.
func TestMain(m *testing.M) {
	ndsTrigger = func(string) {}
	os.Exit(m.Run())
}
