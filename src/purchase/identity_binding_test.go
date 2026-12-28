package purchase

import (
	"context"
	"testing"
)

func TestBuyRejectsMismatchedIntentBeforeInvocation(t *testing.T) {
	for _, field := range []string{"token", "digest", "id"} {
		t.Run(field, func(t *testing.T) {
			tok := token("original")
			in, err := NewIntent(tok, "npub1exit", "1h", "https://mint.test", "sat", 100, t0)
			if err != nil {
				t.Fatal(err)
			}
			switch field {
			case "token":
				tok = token("different")
			case "digest":
				in.TokenDigest = DigestOf(token("different"))
			case "id":
				in.ID = "../../outside"
			}
			calls := 0
			run := func(context.Context, Command) (int, []byte, error) {
				calls++
				return -1, nil, ErrTimedOut
			}
			j := newJournal(t)
			_, err = Buy(context.Background(), j, in, tok, Command{Path: "unused"}, run, fixedNow)
			if err == nil || calls != 0 {
				t.Fatalf("err=%v calls=%d; mismatch must fail before invoking tool", err, calls)
			}
			pending, err := j.Pending()
			if err != nil || len(pending) != 0 {
				t.Fatalf("invalid intent persisted: %v %v", pending, err)
			}
		})
	}
}
