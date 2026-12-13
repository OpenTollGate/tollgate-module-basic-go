package mining

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The replay guard is a check-then-act with the lock released in between: the
// handler reads seen[key], unlocks, verifies/credits, then re-locks to set it.
// Two duplicate submissions that arrive together therefore both pass the check
// and both get paid. A stratum pool rejects a duplicate share for exactly this
// reason; on a gateway the duplicate is money.
//
// The window is real on the target hardware: the ESP32 firmware retries a share
// when a response is lost, and a flaky Wi-Fi link makes the retry overlap the
// original rather than follow it.

func TestConcurrentDuplicateSharesAreCreditedOnce(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())

	var mu sync.Mutex
	var credits []credit
	creditor := CreditorFunc(func(client, metric string, amount uint64) error {
		mu.Lock()
		credits = append(credits, credit{client: client, metric: metric, amount: amount})
		mu.Unlock()
		return nil
	})

	svc, err := NewService(store, NewMemoryStats(), creditor, fixedSettings,
		func(*http.Request) (string, error) { return testClient, nil })
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// One share, submitted concurrently by N goroutines: a retry storm.
	const n = 16
	body := `{"job_id":7,"nonce":7777,"ntime":1750000000,"version":536870912}`
	var wg sync.WaitGroup
	accepted := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share", strings.NewReader(body)))
			if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"accepted":true`) {
				accepted[i] = 1
			}
		}(i)
	}
	wg.Wait()

	mu.Lock()
	got := len(credits)
	mu.Unlock()

	if got != 1 {
		t.Fatalf("the same share was credited %d times, want exactly 1", got)
	}
	total := 0
	for _, v := range accepted {
		total += v
	}
	if total != 1 {
		t.Fatalf("%d concurrent submissions were told accepted:true, want exactly 1", total)
	}
}
