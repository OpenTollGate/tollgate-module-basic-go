package mining

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The seen map exists to refuse a replayed share. Its comment claims entries are
// "dropped when the job rotates", but nothing dropped them: the map grew for the
// whole process lifetime, one entry per credited share, on a router with 64 MiB
// of RAM. These tests pin the pruning that the comment always promised.

func TestRotatingTheJobDropsEntriesForTheOldJob(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob()) // id 7
	var credits []credit
	svc, stats := newTestService(t, store, &credits)

	body := `{"job_id":7,"nonce":424242,"ntime":1750000000,"version":536870912}`
	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("settling a share on job 7: status = %d (body %q)", rec.Code, rec.Body.String())
	}
	if len(credits) != 1 {
		t.Fatalf("got %d credits, want 1", len(credits))
	}
	if !svc.seen[seenShare{jobID: 7, nonce: 424242}] {
		t.Fatal("the credited share was not recorded, so nothing can be pruned")
	}

	// The pool hands out a new job. Every entry for job 7 is unreachable from
	// here on: the staleness check refuses job 7 before dedup is consulted, so
	// keeping the entry is pure, permanent memory growth.
	next := easyJob()
	next.ID = 8
	store.SetJob(next)

	rec = httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share",
		strings.NewReader(`{"job_id":8,"nonce":1,"ntime":1750000000,"version":536870912}`)))
	if rec.Code != http.StatusOK {
		// A rejection is fine here (the nonce is arbitrary); what matters is
		// that the handler ran far enough to observe the rotation.
		t.Logf("share on the new job answered %d", rec.Code)
	}

	for key := range svc.seen {
		if key.jobID != 8 {
			t.Fatalf("entry for job %d survived the rotation to job 8: %v", key.jobID, svc.seen)
		}
	}
	_ = stats
}

// Pruning must not weaken replay refusal for the CURRENT job: a credited share
// stays refused, and the ledger stays consistent, after the prune runs.
func TestPruningKeepsReplayRefusalOnTheCurrentJob(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())
	var credits []credit
	svc, _ := newTestService(t, store, &credits)

	body := `{"job_id":7,"nonce":99,"ntime":1750000000,"version":536870912}`
	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("first submission: status = %d", rec.Code)
	}

	// Re-submitting the SAME share on the SAME job must still be refused, and
	// must not credit twice.
	rec = httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"stale job"}` {
		t.Fatalf("replay: got %d %q, want 400 stale job", rec.Code, rec.Body.String())
	}
	if len(credits) != 1 {
		t.Fatalf("replay credited again: %d credits, want 1", len(credits))
	}
}
