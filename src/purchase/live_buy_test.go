package purchase

// Live test: drive the REAL fips-exit-pay binary against the bench exit, through
// the same ExecRunner seam the module uses. Opt-in by environment so `go test`
// stays hermetic:
//
//	FIPS_EXIT_LIVE_BUY=1 \
//	FIPS_EXIT_LIVE_NPUB=npub1... \
//	FIPS_EXIT_LIVE_PAY=/path/to/fips-exit-pay \
//	FIPS_EXIT_LIVE_TOKEN_FILE=/tmp/tok \
//	go test ./purchase -run TestLiveBuyTool -v

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLiveBuyTool(t *testing.T) {
	if os.Getenv("FIPS_EXIT_LIVE_BUY") != "1" {
		t.Skip("set FIPS_EXIT_LIVE_BUY=1 to run against a live exit")
	}
	pay := os.Getenv("FIPS_EXIT_LIVE_PAY")
	npub := os.Getenv("FIPS_EXIT_LIVE_NPUB")
	tokFile := os.Getenv("FIPS_EXIT_LIVE_TOKEN_FILE")
	if pay == "" || npub == "" || tokFile == "" {
		t.Fatal("FIPS_EXIT_LIVE_PAY, FIPS_EXIT_LIVE_NPUB and FIPS_EXIT_LIVE_TOKEN_FILE are required")
	}
	token, err := os.ReadFile(tokFile)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}

	// The token goes on stdin, never in Args: it must not appear in a
	// process listing.
	cmd := Command{
		Path:    pay,
		Args:    []string{"buy", npub, "test1h", "--token-file", "-"},
		Stdin:   token,
		Timeout: 120 * time.Second,
	}
	code, out, err := ExecRunner(context.Background(), cmd)
	t.Logf("exit code %d, error %v", code, err)
	t.Logf("stdout:\n%s", out)
	if err != nil {
		t.Fatalf("runner: %v", err)
	}
	// Payd answers a settled purchase with "paid: ... arrived". Anything else
	// is a real outcome we want to see, not something to paper over.
	if code != 0 {
		t.Fatalf("the buy tool exited %d", code)
	}
}
