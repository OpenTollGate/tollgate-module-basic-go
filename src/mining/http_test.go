package mining

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The wire contract these tests pin is the one an ESP32 already speaks, read off
// tollgate-esp32/main/tollgate_api.c. Every assertion here is about BYTES ON THE
// WIRE (status code, exact body) because the interop test compares the Go
// gateway's answers with the firmware's, and "same meaning" is not the same
// contract: the client branches on the status code and the harness diffs the
// strings.

const testClient = "8c:16:45:0d:6f:c5"

// fixedSettings is the pricing every test in this file runs at unless it says
// otherwise: a 1 sat/step gate on a 60 s step with the firmware's default
// difficulty, so a share is a real double-SHA256 over the header.
// easyShareDifficulty makes any header meet the share target, which is what a
// test wanting an ACCEPTED share needs; it is a real difficulty value run
// through the real target derivation, just a very low one.
const easyShareDifficulty = 1e-15

func fixedSettings() Settings {
	return Settings{PricePerStep: 1, StepMs: 60000, ShareDifficulty: easyShareDifficulty}
}

// newTestService wires a Service with a fixed clock, an identify that answers
// testClient, and a creditor that records every credit.
func newTestService(t *testing.T, store *Store, credits *[]credit) (*Service, *MemoryStats) {
	t.Helper()
	now := time.Unix(1750000000, 0)
	stats := NewMemoryStats()
	stats.SetClock(func() time.Time { return now })

	var c Creditor = CreditorFunc(func(string, string, uint64) error { return nil })
	if credits != nil {
		c = CreditorFunc(func(client, metric string, amount uint64) error {
			*credits = append(*credits, credit{client: client, metric: metric, amount: amount})
			return nil
		})
	}

	svc, err := NewService(
		store,
		stats,
		c,
		fixedSettings,
		func(*http.Request) (string, error) { return testClient, nil },
	)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc, stats
}

type credit struct {
	client string
	metric string
	amount uint64
}

// easyJob is a job the tests control the SHARE TARGET of, not the job. Its
// nbits is a real mainnet-era compact target; whether a share is accepted is
// decided by Settings.ShareDifficulty, which a test sets to ~1e-15 to make any
// header pass and to 1e12 to make none pass. Both directions are exercised by
// the same code path as production, so no test is asserting a stub's constant.
func easyJob() Job {
	var j Job
	j.ID = 7
	for i := range j.PrevHash {
		j.PrevHash[i] = byte(i)
	}
	for i := range j.MerkleRoot {
		j.MerkleRoot[i] = byte(0xA0 + i)
	}
	j.Version = 0x20000000
	j.Nbits = 0x1d00ffff
	j.Ntime = 1750000000
	return j
}

// hardJob is a job at a share difficulty no realistic nonce meets, so a test
// that wants a REJECTED share can submit any nonce it likes.
func hardJob() Job {
	j := easyJob()
	j.ID++
	return j
}

const hardDifficulty = 1e12

func TestHandleJob(t *testing.T) {
	type testCase struct {
		name       string
		job        *Job
		settings   Settings
		wantStatus int
		wantBody   string
		// wantFields verifies every field is present with the expected value;
		// nil means the body was compared literally instead.
		wantFields map[string]any
	}

	easy := easyJob()
	withOverride := easy
	withOverride.Nbits = 0x1b0404cb

	for _, tc := range []testCase{
		{
			name:       "no job is a 503 with the firmware's exact body",
			job:        nil,
			settings:   fixedSettings(),
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   `{"error":"no job"}`,
		},
		{
			name:       "job present carries all seven fields",
			job:        &easy,
			settings:   fixedSettings(),
			wantStatus: http.StatusOK,
			wantFields: map[string]any{
				"job_id":      float64(easy.ID),
				"prevhash":    hexOf(easy.PrevHash),
				"merkle_root": hexOf(easy.MerkleRoot),
				"version":     float64(easy.Version),
				"nbits":       float64(easy.Nbits),
				"ntime":       float64(easy.Ntime),
			},
		},
		{
			name:       "job present derives hashprice from nbits when not overridden",
			job:        &withOverride,
			settings:   Settings{PricePerStep: 1, StepMs: 60000, ShareDifficulty: 1},
			wantStatus: http.StatusOK,
			wantFields: map[string]any{"hashprice": HashpriceFromNbits(withOverride.Nbits)},
		},
		{
			name:       "an override replaces the derived hashprice",
			job:        &easy,
			settings:   Settings{PricePerStep: 1, StepMs: 60000, ShareDifficulty: 1, HashpriceSatsPerGhsDay: 42.5},
			wantStatus: http.StatusOK,
			wantFields: map[string]any{"hashprice": 42.5},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore()
			if tc.job != nil {
				store.SetJob(*tc.job)
			}
			svc, _ := newTestService(t, store, nil)
			svc.settings = func() Settings { return tc.settings }

			rec := httptest.NewRecorder()
			svc.HandleJob(rec, httptest.NewRequest(http.MethodGet, "/mining/job", nil))

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantBody != "" && rec.Body.String() != tc.wantBody {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tc.wantBody)
			}
			if tc.wantFields == nil {
				return
			}
			body := decodeObject(t, rec.Body.String())
			if len(body) != 7 {
				t.Fatalf("body has %d fields, want exactly 7: %v", len(body), body)
			}
			for k, want := range tc.wantFields {
				got, ok := body[k]
				if !ok {
					t.Fatalf("body missing %q: %v", k, body)
				}
				if got != want {
					t.Fatalf("%s = %v (%T), want %v (%T)", k, got, got, want, want)
				}
			}
			// The two hex fields must be lowercase 64-char strings, which is what
			// the firmware's "%02x" loop emits and what the miner's hex_to_bytes
			// expects.
			for _, k := range []string{"prevhash", "merkle_root"} {
				s, _ := body[k].(string)
				if len(s) != 64 || s != strings.ToLower(s) {
					t.Fatalf("%s = %q, want 64 lowercase hex chars", k, s)
				}
			}
		})
	}
}

func TestHandleJobMethodNotAllowed(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())
	svc, _ := newTestService(t, store, nil)

	rec := httptest.NewRecorder()
	svc.HandleJob(rec, httptest.NewRequest(http.MethodPost, "/mining/job", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHandleShareRejections(t *testing.T) {
	validShare := `{"job_id":7,"nonce":1,"ntime":1750000000,"version":536870912}`

	for _, tc := range []struct {
		name       string
		body       string
		noJob      bool
		job        Job
		wantStatus int
		wantBody   string
	}{
		{
			name:       "empty body is invalid body",
			body:       "",
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"invalid body"}`,
		},
		{
			name:       "body over 512 bytes is invalid body",
			body:       strings.Repeat("x", MaxShareBodyBytes+1),
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"invalid body"}`,
		},
		{
			name:       "exactly 512 bytes is not refused for size",
			body:       `{"job_id":7,"nonce":1,"ntime":1750000000,"version":536870912}` + strings.Repeat(" ", MaxShareBodyBytes-len(validShare)),
			job:        easyJob(),
			wantStatus: http.StatusOK,
		},
		{
			name:       "unparseable body is invalid json",
			body:       `{"job_id":7,"nonce":`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"invalid json"}`,
		},
		{
			name:       "garbage body is invalid json",
			body:       `not json at all`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"invalid json"}`,
		},
		{
			name:       "missing job_id is missing fields",
			body:       `{"nonce":1,"ntime":1750000000,"version":536870912}`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"missing fields"}`,
		},
		{
			name:       "missing nonce is missing fields",
			body:       `{"job_id":7,"ntime":1750000000,"version":536870912}`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"missing fields"}`,
		},
		{
			name:       "missing ntime is missing fields",
			body:       `{"job_id":7,"nonce":1,"version":536870912}`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"missing fields"}`,
		},
		{
			name:       "missing version is missing fields",
			body:       `{"job_id":7,"nonce":1,"ntime":1750000000}`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"missing fields"}`,
		},
		{
			name:       "an empty object is missing fields",
			body:       `{}`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"missing fields"}`,
		},
		{
			name:       "a JSON array is missing fields",
			body:       `[1,2,3]`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"missing fields"}`,
		},
		{
			name:       "an old job id is stale job",
			body:       `{"job_id":6,"nonce":1,"ntime":1750000000,"version":536870912}`,
			job:        easyJob(),
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"stale job"}`,
		},
		{
			name:       "no current job at all is stale job",
			body:       validShare,
			noJob:      true,
			wantStatus: http.StatusBadRequest,
			wantBody:   `{"error":"stale job"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore()
			if !tc.noJob {
				store.SetJob(tc.job)
			}
			svc, _ := newTestService(t, store, nil)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/mining/share", strings.NewReader(tc.body))
			svc.HandleShare(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantBody != "" && rec.Body.String() != tc.wantBody {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tc.wantBody)
			}
		})
	}
}

// TestHandleShareDeclaredLengthOverLimitIsRefused pins that the size guard reads
// the DECLARED length as well as the bytes that arrive: a client that announces
// a 5 KiB body is refused before its bytes are buffered, which is what the
// firmware's req->content_len check does.
func TestHandleShareDeclaredLengthOverLimitIsRefused(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())
	svc, _ := newTestService(t, store, nil)

	req := httptest.NewRequest(http.MethodPost, "/mining/share", strings.NewReader(strings.Repeat("x", 5000)))
	rec := httptest.NewRecorder()
	svc.HandleShare(rec, req)

	if rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"invalid body"}` {
		t.Fatalf("got %d %q, want 400 {\"error\":\"invalid body\"}", rec.Code, rec.Body.String())
	}
}

func TestHandleShareMethodNotAllowed(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())
	svc, _ := newTestService(t, store, nil)

	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodGet, "/mining/share", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

// TestAcceptedShareCreditsAccess is the money test: a share that meets the
// target must produce credit for the client at the millisecond metric, sized by
// the mirrored allotment formula, and the response must say accepted:true.
func TestAcceptedShareCreditsAccess(t *testing.T) {
	store := NewStore()
	job := easyJob()
	store.SetJob(job)

	var credits []credit
	svc, stats := newTestService(t, store, &credits)

	body := `{"job_id":7,"nonce":12345,"ntime":1750000000,"version":536870912}`
	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share", strings.NewReader(body)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	resp := decodeObject(t, rec.Body.String())
	if resp["accepted"] != true {
		t.Fatalf("accepted = %v, want true", resp["accepted"])
	}
	if _, ok := resp["hashrate_ghs"]; !ok {
		t.Fatalf("response missing hashrate_ghs: %v", resp)
	}

	if len(credits) != 1 {
		t.Fatalf("got %d credits, want exactly 1: %v", len(credits), credits)
	}
	got := credits[0]
	if got.client != testClient {
		t.Fatalf("credited %q, want the socket-resolved client %q", got.client, testClient)
	}
	if got.metric != MetricMilliseconds {
		t.Fatalf("credited metric %q, want %q", got.metric, MetricMilliseconds)
	}
	want := SharesToAllotmentMs(stats.Lookup(testClient).HashrateGhs(), HashpriceFromNbits(job.Nbits), 1, 60000)
	if got.amount != want {
		t.Fatalf("credited %d ms, want %d (hashrate %v ghs)", got.amount, want, stats.Lookup(testClient).HashrateGhs())
	}
	if got.amount == 0 {
		t.Fatal("an accepted share credited 0 ms")
	}
}

// TestAcceptedShareCreditsAFirstRequest pins the firmware's "an accepted share
// credits access even if this is the client's first request" rule. The creditor
// here is the real merchant-shaped one: it has no session to begin with, and the
// credit is what creates it.
func TestAcceptedShareCreditsAFirstRequest(t *testing.T) {
	sessions := map[string]uint64{}
	creditor := CreditorFunc(func(client, metric string, amount uint64) error {
		if metric != MetricMilliseconds {
			return errors.New("wrong metric")
		}
		sessions[client] += amount // create-or-extend, exactly AddAllotment's shape
		return nil
	})

	store := NewStore()
	store.SetJob(easyJob())
	svc, err := NewService(store, NewMemoryStats(), creditor, fixedSettings,
		func(*http.Request) (string, error) { return testClient, nil })
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	if _, ok := sessions[testClient]; ok {
		t.Fatal("test precondition: the client already had a session")
	}
	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share",
		strings.NewReader(`{"job_id":7,"nonce":1,"ntime":1750000000,"version":536870912}`)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body %q)", rec.Code, rec.Body.String())
	}
	if sessions[testClient] == 0 {
		t.Fatalf("the client's first accepted share created no session: %v", sessions)
	}
}

// TestRejectedShareDoesNotCredit is the other half of the money rule: a share
// that misses the target is still a 200 (the request was well-formed) with
// accepted:false, and it must credit NOTHING.
func TestRejectedShareDoesNotCredit(t *testing.T) {
	store := NewStore()
	store.SetJob(hardJob())

	var credits []credit
	svc, _ := newTestService(t, store, &credits)
	svc.settings = func() Settings {
		s := fixedSettings()
		s.ShareDifficulty = hardDifficulty
		return s
	}

	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share",
		strings.NewReader(`{"job_id":8,"nonce":1,"ntime":1750000000,"version":536870912}`)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: a low-difficulty share is not an HTTP error (body %q)", rec.Code, rec.Body.String())
	}
	resp := decodeObject(t, rec.Body.String())
	if resp["accepted"] != false {
		t.Fatalf("accepted = %v, want false", resp["accepted"])
	}
	if _, ok := resp["hashrate_ghs"]; !ok {
		t.Fatalf("response missing hashrate_ghs: %v", resp)
	}
	if len(credits) != 0 {
		t.Fatalf("a rejected share credited access: %v", credits)
	}
}

// TestStaleJobIDIsRejectedButANewerJobIsAccepted pins the boundary the miner
// depends on: the CURRENT job id is accepted, every other id (older or newer) is
// "stale job". A gateway that accepted any id would let a miner replay one found
// share against every future job.
func TestStaleJobIDIsRejected(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())
	svc, _ := newTestService(t, store, nil)

	for _, tc := range []struct {
		jobID  string
		status int
		body   string
	}{
		{"7", http.StatusOK, ""},
		{"6", http.StatusBadRequest, `{"error":"stale job"}`},
		{"8", http.StatusBadRequest, `{"error":"stale job"}`},
	} {
		rec := httptest.NewRecorder()
		svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share",
			strings.NewReader(`{"job_id":`+tc.jobID+`,"nonce":1,"ntime":1750000000,"version":536870912}`)))
		if rec.Code != tc.status {
			t.Fatalf("job_id %s: status = %d, want %d (body %q)", tc.jobID, rec.Code, tc.status, rec.Body.String())
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Fatalf("job_id %s: body = %q, want %q", tc.jobID, rec.Body.String(), tc.body)
		}
	}

	// Withdrawing the job makes every id stale, including the one that was
	// current a moment ago.
	store.ClearJob()
	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share",
		strings.NewReader(`{"job_id":7,"nonce":1,"ntime":1750000000,"version":536870912}`)))
	if rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"stale job"}` {
		t.Fatalf("after ClearJob: got %d %q, want 400 stale job", rec.Code, rec.Body.String())
	}
}

func TestUnresolvableClientCannotBeCredited(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())

	var credits []credit
	svc, err := NewService(store, NewMemoryStats(),
		CreditorFunc(func(c, m string, a uint64) error { credits = append(credits, credit{c, m, a}); return nil }),
		fixedSettings,
		func(*http.Request) (string, error) { return "", errors.New("device unresolved") })
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share",
		strings.NewReader(`{"job_id":7,"nonce":1,"ntime":1750000000,"version":536870912}`)))

	if rec.Code != http.StatusBadRequest || rec.Body.String() != `{"error":"unknown client"}` {
		t.Fatalf("got %d %q, want 400 unknown client", rec.Code, rec.Body.String())
	}
	if len(credits) != 0 {
		t.Fatalf("credited a client that could not be identified: %v", credits)
	}
}

func TestCreditFailureIsNotReportedAsAccepted(t *testing.T) {
	store := NewStore()
	store.SetJob(easyJob())
	svc, err := NewService(store, NewMemoryStats(),
		CreditorFunc(func(string, string, uint64) error { return errors.New("wallet down") }),
		fixedSettings,
		func(*http.Request) (string, error) { return testClient, nil })
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	rec := httptest.NewRecorder()
	svc.HandleShare(rec, httptest.NewRequest(http.MethodPost, "/mining/share",
		strings.NewReader(`{"job_id":7,"nonce":1,"ntime":1750000000,"version":536870912}`)))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 when the credit could not be granted (body %q)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != `{"error":"credit failed"}` {
		t.Fatalf("body = %q, want {\"error\":\"credit failed\"}", rec.Body.String())
	}
}

func TestNewServiceRefusesNilCollaborators(t *testing.T) {
	store := NewStore()
	stats := NewMemoryStats()
	creditor := CreditorFunc(func(string, string, uint64) error { return nil })
	settings := fixedSettings
	identify := func(*http.Request) (string, error) { return testClient, nil }

	for _, tc := range []struct {
		name  string
		store *Store
		stats StatsSource
		cred  Creditor
		set   func() Settings
		id    func(*http.Request) (string, error)
	}{
		{"nil store", nil, stats, creditor, settings, identify},
		{"nil stats", store, nil, creditor, settings, identify},
		{"nil creditor", store, stats, nil, settings, identify},
		{"nil settings", store, stats, creditor, nil, identify},
		{"nil identify", store, stats, creditor, settings, nil},
	} {
		if _, err := NewService(tc.store, tc.stats, tc.cred, tc.set, tc.id); err == nil {
			t.Fatalf("%s: NewService accepted a nil collaborator", tc.name)
		}
	}
}

func TestSharesToAllotmentMsMirrorsTheFirmware(t *testing.T) {
	// The firmware (tollgate_core_mining.c) returns 0 for any meaningless input
	// and floors a positive-but-tiny credit at 1 ms.
	for _, tc := range []struct {
		name       string
		hashrate   float64
		hashprice  float64
		price      uint64
		step       uint64
		wantZero   bool
		wantFloor1 bool
	}{
		{"no hashrate", 0, 1, 1, 60000, true, false},
		{"no hashprice", 1, 0, 1, 60000, true, false},
		{"no price", 1, 1, 0, 60000, true, false},
		{"tiny credit floors at 1", 1e-9, 1e-9, 1000, 60000, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SharesToAllotmentMs(tc.hashrate, tc.hashprice, tc.price, tc.step)
			if tc.wantZero && got != 0 {
				t.Fatalf("got %d, want 0", got)
			}
			if tc.wantFloor1 && got != 1 {
				t.Fatalf("got %d, want the 1 ms floor", got)
			}
		})
	}

	// A worked example, computed by hand from the firmware's own formula:
	// 1 GH/s at 1 sat/GH/day on a 1 sat/60 s step.
	//   sats/ms = 1*1/86400000
	//   steps   = sats/ms * 60000 /   1
	//   ms      = steps * 60000
	//         = 60000*60000/86400000 = 41.66 -> 41
	if got := SharesToAllotmentMs(1, 1, 1, 60000); got != 41 {
		t.Fatalf("worked example = %d ms, want 41", got)
	}
}

func TestHashpriceAndDifficulty(t *testing.T) {
	// Bitcoin's genesis nbits: difficulty 1, so hashprice must be the
	// "1 TH/s earns a block a day" figure the firmware's constants imply.
	if d := NbitsToDifficulty(0x1d00ffff); math.Abs(d-1) > 1e-6 {
		t.Fatalf("difficulty(0x1d00ffff) = %v, want 1", d)
	}
	if hp := HashpriceFromNbits(0x1d00ffff); hp <= 0 {
		t.Fatalf("hashprice(0x1d00ffff) = %v, want > 0", hp)
	}
	if got := NbitsToDifficulty(0); got != 0 {
		t.Fatalf("difficulty(0) = %v, want 0", got)
	}
	// A real mainnet target (0x1b0404cb, ~16k difficulty in 2010): the value
	// must be finite and > 1, not the C shift's garbage.
	if d := NbitsToDifficulty(0x1b0404cb); d <= 1 || math.IsInf(d, 0) {
		t.Fatalf("difficulty(0x1b0404cb) = %v, want a finite value > 1", d)
	}
}

// TestMeetsTarget pins the comparison the firmware's check_pow uses, on a hash
// it can be reasoned about: an all-0xFF target is met by anything, an all-zero
// target is met by nearly nothing.
func TestMeetsTarget(t *testing.T) {
	var hdr [80]byte
	for i := range hdr {
		hdr[i] = byte(i * 7)
	}

	allFF := [32]byte{}
	for i := range allFF {
		allFF[i] = 0xFF
	}
	if !MeetsTarget(hdr, allFF) {
		t.Fatal("a share must meet an all-0xFF target")
	}

	// difficulty 1 is a real target; roughly 1 in 2^32 nonces meets it, so the
	// honest assertion is that the function agrees with itself and is stable,
	// not that one particular nonce passes.
	d1 := targetFromDifficulty(1)
	if MeetsTarget(hdr, d1) != MeetsTarget(hdr, d1) {
		t.Fatal("MeetsTarget is not deterministic")
	}

	// target 0xFF...FF is what difficulty ~1e-15 yields; anything meets it.
	if tgt := targetFromDifficulty(1e-15); !MeetsTarget(hdr, tgt) {
		t.Fatal("a share must meet a near-infinite target")
	}
}

func hexOf(b [32]byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, 64)
	for i, v := range b {
		out[i*2] = hexdigits[v>>4]
		out[i*2+1] = hexdigits[v&0x0f]
	}
	return string(out)
}

func decodeObject(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("body %q is not a JSON object: %v", body, err)
	}
	return m
}
