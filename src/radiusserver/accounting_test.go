package radiusserver

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// accountingNow is the fixed clock every accounting test uses, so the
// timestamp assertion is exact.
var accountingNow = time.Unix(1_700_000_000, 0)

type mockSink struct {
	mu      sync.Mutex
	entries []AccountingEntry
	err     error
}

func (m *mockSink) Record(entry AccountingEntry) error {
	if m.err != nil {
		return m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, entry)
	return nil
}

func (m *mockSink) recorded() []AccountingEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]AccountingEntry(nil), m.entries...)
}

func newAccountingHandler(sink AccountingSink) *AccountingHandler {
	return &AccountingHandler{Sink: sink, Now: func() time.Time { return accountingNow }}
}

// buildAccountingRequest assembles a request with a valid Request
// Authenticator. SignResponse with a zero request authenticator computes
// exactly the RFC 2866 §3 Request Authenticator digest.
func buildAccountingRequest(t *testing.T, secret []byte, status uint32, stationID string, mutate func(*Packet)) []byte {
	t.Helper()
	return rawAccountingRequest(t, secret, status, stationID, mutate)
}

func rawAccountingRequest(tb testing.TB, secret []byte, status uint32, stationID string, mutate func(*Packet)) []byte {
	tb.Helper()
	p := &Packet{Code: CodeAccountingRequest, Identifier: 11}
	p.SetUint32(AttrAcctStatusType, status)
	if stationID != "" {
		p.SetString(AttrCallingStationID, stationID)
	}
	if mutate != nil {
		mutate(p)
	}
	if err := p.SignResponse([16]byte{}, secret); err != nil {
		tb.Fatalf("SignResponse: %v", err)
	}
	raw, err := p.Encode()
	if err != nil {
		tb.Fatalf("Encode: %v", err)
	}
	return raw
}

func verifyAccountingResponse(t *testing.T, resp *Packet, raw []byte, secret []byte) {
	t.Helper()
	req, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode request: %v", err)
	}
	encoded, err := resp.Encode()
	if err != nil {
		t.Fatalf("Encode response: %v", err)
	}
	want := md5.Sum(appendSeries(encoded[:4], req.Authenticator[:], encoded[HeaderLen:], secret))
	if resp.Authenticator != want {
		t.Fatal("Accounting-Response authenticator is not valid for the NAS secret")
	}
}

func TestAccountingStartIsRecorded(t *testing.T) {
	sink := &mockSink{}
	h := newAccountingHandler(sink)
	raw := buildAccountingRequest(t, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", nil)

	resp, err := h.HandleAccountingRequest(raw, testSecret)
	if err != nil {
		t.Fatalf("HandleAccountingRequest: %v", err)
	}
	if resp.Code != CodeAccountingResponse || resp.Identifier != 11 {
		t.Fatalf("response = code %d id %d, want Accounting-Response id 11", resp.Code, resp.Identifier)
	}
	entries := sink.recorded()
	if len(entries) != 1 {
		t.Fatalf("recorded %d entries, want 1", len(entries))
	}
	got := entries[0]
	if got.EventType != EventAccountingStart || got.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("entry = %+v, want accounting_start for the normalized MAC", got)
	}
	if got.Timestamp != accountingNow.UTC().Format(time.RFC3339) {
		t.Fatalf("timestamp = %q, want the fixed clock's RFC3339 form", got.Timestamp)
	}
	verifyAccountingResponse(t, resp, raw, testSecret)
}

func TestAccountingInterimRecordsCounters(t *testing.T) {
	sink := &mockSink{}
	h := newAccountingHandler(sink)
	raw := buildAccountingRequest(t, testSecret, AcctStatusInterim, "AA-BB-CC-DD-EE-FF", func(p *Packet) {
		p.SetUint32(AttrAcctInputOctets, 1234)
		p.SetUint32(AttrAcctOutputOctets, 5678)
		p.SetUint32(AttrAcctSessionTime, 90)
	})

	if _, err := h.HandleAccountingRequest(raw, testSecret); err != nil {
		t.Fatalf("HandleAccountingRequest: %v", err)
	}
	got := sink.recorded()[0]
	if got.EventType != EventAccountingUpdate {
		t.Fatalf("event = %q, want %q", got.EventType, EventAccountingUpdate)
	}
	if got.InputOctets != 1234 || got.OutputOctets != 5678 || got.SessionTime != 90 {
		t.Fatalf("counters = %+v, want 1234/5678/90", got)
	}
}

func TestAccountingStopRecordsTerminateCause(t *testing.T) {
	sink := &mockSink{}
	h := newAccountingHandler(sink)
	raw := buildAccountingRequest(t, testSecret, AcctStatusStop, "AA-BB-CC-DD-EE-FF", func(p *Packet) {
		p.SetUint32(AttrAcctSessionTime, 120)
		p.SetUint32(AttrAcctTerminateCause, 5) // NAS-Request
	})

	if _, err := h.HandleAccountingRequest(raw, testSecret); err != nil {
		t.Fatalf("HandleAccountingRequest: %v", err)
	}
	got := sink.recorded()[0]
	if got.EventType != EventAccountingStop || got.TerminateCause != "5" || got.SessionTime != 120 {
		t.Fatalf("entry = %+v, want accounting_stop cause 5 session 120", got)
	}
}

func TestAccountingRecordsNASIdentity(t *testing.T) {
	sink := &mockSink{}
	h := newAccountingHandler(sink)
	raw := buildAccountingRequest(t, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", func(p *Packet) {
		p.AddAttribute(AttrAcctSessionID, []byte("sess-9"))
		p.AddAttribute(AttrNASIPAddress, []byte{192, 0, 2, 1})
		p.SetString(AttrNASIdentifier, "nas-1")
	})

	if _, err := h.HandleAccountingRequest(raw, testSecret); err != nil {
		t.Fatalf("HandleAccountingRequest: %v", err)
	}
	got := sink.recorded()[0]
	if got.AcctSessionID != "sess-9" || got.NASIP != "192.0.2.1" || got.NASID != "nas-1" {
		t.Fatalf("identity = %+v, want sess-9/192.0.2.1/nas-1", got)
	}
}

// A truncated NAS-IP-Address is dropped rather than stringified into a
// misleading field, and the entry is still recorded.
func TestAccountingDropsMalformedNASIP(t *testing.T) {
	sink := &mockSink{}
	h := newAccountingHandler(sink)
	raw := buildAccountingRequest(t, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", func(p *Packet) {
		p.AddAttribute(AttrNASIPAddress, []byte{192, 0, 2})
	})

	if _, err := h.HandleAccountingRequest(raw, testSecret); err != nil {
		t.Fatalf("HandleAccountingRequest: %v", err)
	}
	if got := sink.recorded()[0]; got.NASIP != "" {
		t.Fatalf("NASIP = %q, want empty for a 3-octet address", got.NASIP)
	}
}

func TestAccountingNilNowUsesWallClock(t *testing.T) {
	sink := &mockSink{}
	h := &AccountingHandler{Sink: sink} // Now nil
	raw := buildAccountingRequest(t, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", nil)

	if _, err := h.HandleAccountingRequest(raw, testSecret); err != nil {
		t.Fatalf("HandleAccountingRequest: %v", err)
	}
	ts, err := time.Parse(time.RFC3339, sink.recorded()[0].Timestamp)
	if err != nil {
		t.Fatalf("timestamp %q is not RFC3339: %v", sink.recorded()[0].Timestamp, err)
	}
	if delta := time.Since(ts); delta < 0 || delta > time.Minute {
		t.Fatalf("timestamp is %v from now, want within a minute", delta)
	}
}

func TestAccountingRejections(t *testing.T) {
	valid := buildAccountingRequest(t, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", nil)
	for _, tt := range []struct {
		name   string
		raw    []byte
		secret []byte
	}{
		{name: "undecodable datagram", raw: []byte{1, 2, 3}, secret: testSecret},
		{name: "wrong code", raw: validRequest(t, testSecret), secret: testSecret},
		{name: "bad authenticator", raw: valid, secret: []byte("the-wrong-secret")},
		{name: "missing status type", raw: buildAccountingRequest(t, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", func(p *Packet) {
			p.Attributes = nil
		}), secret: testSecret},
		{name: "unknown status type", raw: buildAccountingRequest(t, testSecret, 7, "AA-BB-CC-DD-EE-FF", nil), secret: testSecret},
		{name: "missing station id", raw: buildAccountingRequest(t, testSecret, AcctStatusStart, "", nil), secret: testSecret},
		{name: "invalid station id", raw: buildAccountingRequest(t, testSecret, AcctStatusStart, "../../etc/passwd", nil), secret: testSecret},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sink := &mockSink{}
			resp, err := newAccountingHandler(sink).HandleAccountingRequest(tt.raw, tt.secret)
			if err == nil {
				t.Fatalf("no error; response = %+v", resp)
			}
			if resp != nil {
				t.Fatalf("rejected request produced a response: %+v", resp)
			}
			if len(sink.recorded()) != 0 {
				t.Fatal("a rejected request reached the sink")
			}
		})
	}
}

func TestAccountingUnwiredIsAnError(t *testing.T) {
	raw := buildAccountingRequest(t, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", nil)
	var nilHandler *AccountingHandler
	if _, err := nilHandler.HandleAccountingRequest(raw, testSecret); err == nil {
		t.Fatal("nil handler accepted a request")
	}
	if _, err := (&AccountingHandler{}).HandleAccountingRequest(raw, testSecret); err == nil {
		t.Fatal("handler without a sink accepted a request")
	}
}

func TestAccountingSinkFailurePropagates(t *testing.T) {
	sink := &mockSink{err: errors.New("disk full")}
	h := newAccountingHandler(sink)
	raw := buildAccountingRequest(t, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", nil)

	resp, err := h.HandleAccountingRequest(raw, testSecret)
	if err == nil || resp != nil {
		t.Fatalf("sink failure did not surface as a dropped request: resp=%+v err=%v", resp, err)
	}
}

func TestAccountingEntryJSONMatchesLedgerSchema(t *testing.T) {
	entry := AccountingEntry{
		Timestamp:      "2026-12-29T00:00:00Z",
		EventType:      EventAccountingStop,
		MAC:            "aa:bb:cc:dd:ee:ff",
		AcctSessionID:  "sess-1",
		InputOctets:    10,
		OutputOctets:   20,
		SessionTime:    30,
		NASIP:          "192.0.2.1",
		NASID:          "nas-1",
		TerminateCause: "5",
	}
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	for _, key := range []string{
		"timestamp", "event_type", "mac", "acct_session_id", "input_octets",
		"output_octets", "session_time", "nas_ip", "nas_id", "terminate_cause",
	} {
		if _, ok := got[key]; !ok {
			t.Fatalf("entry JSON is missing the ledger field %q: %s", key, data)
		}
	}
	// The event vocabulary must be the ledger's, not a new one.
	if got["event_type"] != "accounting_stop" {
		t.Fatalf("event_type = %v, want accounting_stop", got["event_type"])
	}
}

func TestJSONLLedgerWritesLedgerCompatibleLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "ledger.jsonl")
	l, err := OpenJSONLLedger(path)
	if err != nil {
		t.Fatalf("OpenJSONLLedger: %v", err)
	}
	entries := []AccountingEntry{
		{Timestamp: accountingNow.UTC().Format(time.RFC3339), EventType: EventAccountingStart, MAC: "aa:bb:cc:dd:ee:ff"},
		{Timestamp: accountingNow.UTC().Format(time.RFC3339), EventType: EventAccountingStop, MAC: "aa:bb:cc:dd:ee:ff", SessionTime: 42},
	}
	for _, e := range entries {
		if err := l.Record(e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("ledger has %d lines, want 2:\n%s", len(lines), raw)
	}
	for i, line := range lines {
		var got AccountingEntry
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d is not JSON: %v (%s)", i, err, line)
		}
		if got != entries[i] {
			t.Fatalf("line %d = %+v, want %+v", i, got, entries[i])
		}
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("Stat: %v", err)
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("ledger mode = %o, want 600", info.Mode().Perm())
	}
}

func TestJSONLLedgerFillsMissingTimestamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l, err := OpenJSONLLedger(path)
	if err != nil {
		t.Fatalf("OpenJSONLLedger: %v", err)
	}
	if err := l.Record(AccountingEntry{EventType: EventAccountingStart, MAC: "aa:bb:cc:dd:ee:ff"}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var got AccountingEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, got.Timestamp); err != nil {
		t.Fatalf("sink did not fill the timestamp: %q", got.Timestamp)
	}
}

func TestJSONLLedgerOpenErrors(t *testing.T) {
	if _, err := OpenJSONLLedger(""); err == nil {
		t.Fatal("empty path accepted")
	}
	// A parent that is a file, not a directory, makes MkdirAll fail.
	parent := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := OpenJSONLLedger(filepath.Join(parent, "ledger.jsonl")); err == nil {
		t.Fatal("a file as parent directory did not error")
	}
	// A directory as the ledger path makes the create open fail.
	dir := t.TempDir()
	if _, err := OpenJSONLLedger(dir); err == nil {
		t.Fatal("a directory as ledger path did not error")
	}
}

func TestJSONLLedgerRecordOpenError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l, err := OpenJSONLLedger(path)
	if err != nil {
		t.Fatalf("OpenJSONLLedger: %v", err)
	}
	// Replace the file with a directory so the append open fails.
	if err := os.Remove(path); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := l.Record(AccountingEntry{EventType: EventAccountingStart, MAC: "aa:bb:cc:dd:ee:ff"}); err == nil {
		t.Fatal("append open against a directory did not error")
	}
}

func TestJSONLLedgerRecordWriteError(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full is not available on this platform")
	}
	l, err := OpenJSONLLedger("/dev/full")
	if err != nil {
		t.Fatalf("OpenJSONLLedger: %v", err)
	}
	if err := l.Record(AccountingEntry{EventType: EventAccountingStart, MAC: "aa:bb:cc:dd:ee:ff"}); err == nil {
		t.Fatal("a write to /dev/full did not error")
	}
}

func TestJSONLLedgerConcurrentRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	l, err := OpenJSONLLedger(path)
	if err != nil {
		t.Fatalf("OpenJSONLLedger: %v", err)
	}
	const n = 50
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Record(AccountingEntry{EventType: EventAccountingStart, MAC: "aa:bb:cc:dd:ee:ff"}); err != nil {
				t.Errorf("Record: %v", err)
			}
		}()
	}
	wg.Wait()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if got := len(strings.Split(strings.TrimRight(string(raw), "\n"), "\n")); got != n {
		t.Fatalf("ledger has %d lines, want %d (a lost or interleaved append)", got, n)
	}
}

func TestSignedResponseSignErrorPropagates(t *testing.T) {
	over := []Attribute{{Type: AttrReplyMessage, Value: make([]byte, MaxAttributeLen+1)}}
	if _, err := signedResponse(CodeAccessReject, 1, testRequestAuth, testSecret, over); err == nil {
		t.Fatal("signedResponse did not propagate the encoding error")
	}
}

// FuzzHandleAccountingRequest mutates a valid request and requires the handler
// to never panic. A request it accepts must yield a signed Accounting-Response;
// everything else must be a clean error, never a panic or a half-written entry.
func FuzzHandleAccountingRequest(f *testing.F) {
	f.Add(rawAccountingRequest(f, testSecret, AcctStatusStart, "AA-BB-CC-DD-EE-FF", nil))
	f.Add(rawAccountingRequest(f, testSecret, AcctStatusStop, "AA-BB-CC-DD-EE-FF", func(p *Packet) {
		p.SetUint32(AttrAcctTerminateCause, 5)
	}))
	f.Add([]byte{0, 1, 2})
	f.Fuzz(func(t *testing.T, raw []byte) {
		sink := &mockSink{}
		h := newAccountingHandler(sink)
		resp, err := h.HandleAccountingRequest(raw, testSecret)
		if err != nil {
			if resp != nil {
				t.Fatal("a rejected request returned a response")
			}
			if len(sink.recorded()) != 0 {
				t.Fatal("a rejected request was recorded")
			}
			return
		}
		if resp == nil || resp.Code != CodeAccountingResponse {
			t.Fatalf("accepted request produced %+v, want Accounting-Response", resp)
		}
		if len(sink.recorded()) != 1 {
			t.Fatalf("accepted request recorded %d entries, want 1", len(sink.recorded()))
		}
		verifyAccountingResponse(t, resp, raw, testSecret)
	})
}
