package radiusserver

import (
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

func loopbackSecrets(t *testing.T, secret []byte) *Secrets {
	t.Helper()
	return mustSecrets(t, "127.0.0.1/32 "+string(secret)+"\n")
}

// startTestServer binds an ephemeral loopback port and serves until the test
// ends. The config is forced enabled with an ephemeral listen address; every
// other field is the caller's.
func startTestServer(t *testing.T, cfg Config, deps Deps) *Server {
	t.Helper()
	cfg.Enabled = true
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:0"
	}
	if deps.Secrets == nil {
		deps.Secrets = loopbackSecrets(t, testSecret)
	}
	srv, err := Start(cfg, deps)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if srv == nil {
		t.Fatal("Start returned nil for an enabled config")
	}
	go func() { _ = srv.Serve() }()
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

// udpExchange sends one datagram from a fresh loopback client and, when
// wantResponse is set, requires a response. Otherwise it requires silence.
func udpExchange(t *testing.T, addr net.Addr, datagram []byte, wantResponse bool) []byte {
	t.Helper()
	conn, err := net.DialUDP("udp", nil, addr.(*net.UDPAddr))
	if err != nil {
		t.Fatalf("DialUDP: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("SetDeadline: %v", err)
	}
	if _, err := conn.Write(datagram); err != nil {
		t.Fatalf("Write: %v", err)
	}
	buf := make([]byte, MaxPacketLen)
	n, err := conn.Read(buf)
	if !wantResponse {
		if err == nil {
			t.Fatalf("expected the datagram to be dropped, got %d response octets", n)
		}
		return nil
	}
	if err != nil {
		t.Fatalf("expected a response, got read error %v", err)
	}
	return buf[:n]
}

func validAccessDatagram(t *testing.T) []byte {
	t.Helper()
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)
	raw, err := req.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return raw
}

func TestStartDisabledOpensNoListener(t *testing.T) {
	// Enabled=false is the whole point: no socket, no error, no listener.
	srv, err := Start(Config{Enabled: false}, Deps{})
	if err != nil || srv != nil {
		t.Fatalf("disabled Start = (%v, %v), want (nil, nil)", srv, err)
	}
}

func TestStartValidation(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	secrets := loopbackSecrets(t, testSecret)
	for _, tt := range []struct {
		name string
		cfg  Config
		deps Deps
	}{
		{"unsupported mode", Config{Mode: "radsec"}, Deps{Auth: auth, Secrets: secrets}},
		{"unsupported session unit", Config{SessionUnit: "bytes"}, Deps{Auth: auth, Secrets: secrets}},
		{"no auth handler", Config{}, Deps{Secrets: secrets}},
		{"no secrets table", Config{}, Deps{Auth: auth}},
		{"bad listen address", Config{Listen: "127.0.0.1:99999"}, Deps{Auth: auth, Secrets: secrets}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.Enabled = true
			srv, err := Start(tt.cfg, tt.deps)
			if err == nil {
				if srv != nil {
					srv.Close()
				}
				t.Fatal("expected Start to refuse the configuration")
			}
			if srv != nil {
				t.Fatal("a refused configuration still returned a server")
			}
		})
	}
}

func TestStartBindError(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	// Occupy a loopback UDP port, then ask Start to bind it again.
	existing, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer existing.Close()
	srv, err := Start(Config{Enabled: true, Listen: existing.LocalAddr().String()}, Deps{Auth: auth, Secrets: loopbackSecrets(t, testSecret)})
	if err == nil {
		if srv != nil {
			srv.Close()
		}
		t.Fatal("binding an already-taken port did not error")
	}
}

func TestListenAddressDefaultsToLoopback(t *testing.T) {
	if got := listenAddress(Config{}); got != DefaultListen {
		t.Fatalf("unset Listen = %q, want the loopback default %q", got, DefaultListen)
	}
	if got := listenAddress(Config{Listen: "192.0.2.1:1812"}); got != "192.0.2.1:1812" {
		t.Fatalf("explicit Listen = %q, want it preserved", got)
	}
}

// The plan's B5 integration test: an in-process client against the listener,
// with a fakewallet-style mock mint behind the auth seam. A valid token earns
// an Access-Accept whose Session-Timeout is the paid-through horizon.
func TestServerAccessAcceptEndToEnd(t *testing.T) {
	// The mock counters in auth_test.go are written on the handler goroutine,
	// so this test asserts on the response, which is the ordered evidence that
	// both seams ran: a zero redemption would Reject, and only a successful
	// grant produces a Session-Timeout.
	auth, _, _ := newTestAuthenticator()
	sink := &mockSink{}
	acct := newAccountingHandler(sink)
	srv := startTestServer(t, Config{}, Deps{Auth: auth, Accounting: acct})

	respRaw := udpExchange(t, srv.Addr(), validAccessDatagram(t), true)
	resp, err := Decode(respRaw)
	if err != nil {
		t.Fatalf("Decode response: %v", err)
	}
	if resp.Code != CodeAccessAccept {
		t.Fatalf("response code = %d, want Access-Accept", resp.Code)
	}
	// Session-Timeout is the watermark minus now (10 minutes at the fixed clock).
	if v, ok := resp.Uint32Attribute(AttrSessionTimeout); !ok || v != 600 {
		t.Fatalf("Session-Timeout = %d (ok=%v), want 600", v, ok)
	}
}

func TestServerAccountingEndToEnd(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	sink := &mockSink{}
	acct := &AccountingHandler{Sink: sink, Now: func() time.Time { return accountingNow }}
	srv := startTestServer(t, Config{}, Deps{Auth: auth, Accounting: acct})

	raw := rawAccountingRequest(t, testSecret, AcctStatusStart, testStationID, nil)
	respRaw := udpExchange(t, srv.Addr(), raw, true)
	resp, err := Decode(respRaw)
	if err != nil {
		t.Fatalf("Decode response: %v", err)
	}
	if resp.Code != CodeAccountingResponse {
		t.Fatalf("response code = %d, want Accounting-Response", resp.Code)
	}
	if entries := sink.recorded(); len(entries) != 1 || entries[0].EventType != EventAccountingStart {
		t.Fatalf("recorded %+v, want one accounting_start", entries)
	}
}

func TestServerDropsUnknownSource(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	var logged []string
	var mu sync.Mutex
	srv := startTestServer(t, Config{}, Deps{
		Auth:    auth,
		Secrets: mustSecrets(t, "192.0.2.0/24 lan-secret\n"),
		Logf: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logged = append(logged, format)
		},
	})
	udpExchange(t, srv.Addr(), validAccessDatagram(t), false)
	mu.Lock()
	defer mu.Unlock()
	if len(logged) == 0 {
		t.Fatal("the unknown-source drop was not logged")
	}
}

func TestServerDropsUndecodableAndUnsupportedAndEmpty(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	acct := newAccountingHandler(&mockSink{})
	srv := startTestServer(t, Config{}, Deps{Auth: auth, Accounting: acct})

	// Garbage that cannot decode.
	udpExchange(t, srv.Addr(), []byte{1, 2, 3}, false)
	// A decodable packet of a code this server does not serve.
	other := &Packet{Code: CodeAccessChallenge, Identifier: 1}
	raw, err := other.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	udpExchange(t, srv.Addr(), raw, false)
	// A zero-length datagram must not stall or fault the loop.
	udpExchange(t, srv.Addr(), []byte{}, false)
	// The listener is still answering after all of those.
	udpExchange(t, srv.Addr(), validAccessDatagram(t), true)
}

func TestServerDropsAccountingWhenNotConfigured(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	srv := startTestServer(t, Config{}, Deps{Auth: auth}) // no Accounting
	raw := rawAccountingRequest(t, testSecret, AcctStatusStart, testStationID, nil)
	udpExchange(t, srv.Addr(), raw, false)
}

// A NAS whose secret does not match gets no Accounting-Response at all
// (RFC 2866 §3 silent discard), and nothing is recorded.
func TestServerDropsAccountingWithWrongSecret(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	sink := &mockSink{}
	srv := startTestServer(t, Config{}, Deps{
		Auth:       auth,
		Accounting: &AccountingHandler{Sink: sink},
		Secrets:    loopbackSecrets(t, []byte("a-different-secret")),
	})
	raw := rawAccountingRequest(t, testSecret, AcctStatusStart, testStationID, nil)
	udpExchange(t, srv.Addr(), raw, false)
	if len(sink.recorded()) != 0 {
		t.Fatal("an unauthenticated accounting request was recorded")
	}
}

func TestServerRateLimitsPerSource(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	// Burst of one: the first request is answered, the second dropped.
	limiter := NewLimiter(0.001, 1, 8)
	srv := startTestServer(t, Config{}, Deps{Auth: auth, Limiter: limiter})
	udpExchange(t, srv.Addr(), validAccessDatagram(t), true)
	udpExchange(t, srv.Addr(), validAccessDatagram(t), false)
}

// blockingRedeemer holds a Receive call open until released, so the test can
// observe the server while one request is still in flight.
type blockingRedeemer struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockingRedeemer) Receive(string) (uint64, error) {
	b.entered <- struct{}{}
	<-b.release
	return 8, nil
}

// When every handler slot is occupied a new datagram is dropped, not queued:
// the NAS retransmits, and the server must not grow goroutines without bound.
func TestServerDropsWhenSaturated(t *testing.T) {
	blocking := &blockingRedeemer{entered: make(chan struct{}, 1), release: make(chan struct{})}
	auth := &Authenticator{
		Redeemer: blocking,
		Granter:  &mockGranter{result: GrantResult{Metric: "milliseconds", PaidThroughUnix: fixedNow.Add(time.Minute).Unix()}},
		Mints:    mustTestPolicy(t),
		Now:      func() time.Time { return fixedNow },
	}
	srv := startTestServer(t, Config{MaxConcurrent: 1}, Deps{Auth: auth})

	first, err := net.DialUDP("udp", nil, srv.Addr().(*net.UDPAddr))
	if err != nil {
		t.Fatalf("DialUDP: %v", err)
	}
	defer first.Close()
	first.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := first.Write(validAccessDatagram(t)); err != nil {
		t.Fatalf("Write first: %v", err)
	}
	// Wait until the single slot is demonstrably held.
	<-blocking.entered

	// The second request cannot be serviced and must be dropped.
	udpExchange(t, srv.Addr(), validAccessDatagram(t), false)

	close(blocking.release)
	buf := make([]byte, MaxPacketLen)
	n, err := first.Read(buf)
	if err != nil {
		t.Fatalf("the in-flight request did not get its response: %v", err)
	}
	resp, err := Decode(buf[:n])
	if err != nil || resp.Code != CodeAccessAccept {
		t.Fatalf("in-flight response = %v (err %v), want Access-Accept", resp, err)
	}
}

func TestServeReturnsNilOnClose(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	srv, err := Start(Config{Enabled: true, Listen: "127.0.0.1:0"}, Deps{Auth: auth, Secrets: loopbackSecrets(t, testSecret)})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve() }()
	if srv.Addr() == nil {
		t.Fatal("Addr returned nil for a bound server")
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve after Close = %v, want nil", err)
	}
	// Close is idempotent.
	if err := srv.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestServeReturnsSocketErrorWhenNotClosing(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	srv, err := Start(Config{Enabled: true, Listen: "127.0.0.1:0"}, Deps{Auth: auth, Secrets: loopbackSecrets(t, testSecret)})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Close the socket behind Serve's back: a real read error, not a shutdown.
	srv.conn.Close()
	if err := srv.Serve(); err == nil {
		t.Fatal("Serve did not report a socket error")
	}
	srv.Close()
}

func TestServeLogged(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	// Terminal error: reported through the injected logger.
	srv, err := Start(Config{Enabled: true, Listen: "127.0.0.1:0"}, Deps{Auth: auth, Secrets: loopbackSecrets(t, testSecret)})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	var logged bool
	srv.log = func(string, ...any) { logged = true }
	srv.conn.Close()
	srv.ServeLogged()
	if !logged {
		t.Fatal("a terminal serve error was not logged")
	}
	srv.Close()

	// Clean shutdown: nothing to log.
	quiet, err := Start(Config{Enabled: true, Listen: "127.0.0.1:0"}, Deps{Auth: auth, Secrets: loopbackSecrets(t, testSecret)})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	logged = false
	quiet.log = func(string, ...any) { logged = true }
	done := make(chan struct{})
	go func() { quiet.ServeLogged(); close(done) }()
	quiet.Close()
	<-done
	if logged {
		t.Fatal("a clean shutdown was logged as an error")
	}
}

func TestDispatchDropsUnusableSourceIP(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	srv := startTestServer(t, Config{}, Deps{Auth: auth})
	// A three-octet IP cannot become a netip.Addr, so the packet is dropped
	// before any secret lookup.
	srv.dispatch(validAccessDatagram(t), &net.UDPAddr{IP: net.IP{1, 2, 3}, Port: 1812})
}

func TestDispatchLogsWriteFailure(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	srv, err := Start(Config{Enabled: true, Listen: "127.0.0.1:0"}, Deps{
		Auth:    auth,
		Secrets: loopbackSecrets(t, testSecret),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	var logged bool
	srv.log = func(string, ...any) { logged = true }
	src := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1812}
	srv.conn.Close()
	srv.dispatch(validAccessDatagram(t), src)
	if !logged {
		t.Fatal("a failed response write was not logged")
	}
	srv.Close()
}

func TestHandleBranches(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	acct := newAccountingHandler(&mockSink{})
	s := &Server{auth: auth, acct: acct}

	if got := s.handle([]byte{1, 2, 3}, testSecret); got != nil {
		t.Fatal("undecodable datagram produced a response")
	}
	access := validAccessDatagram(t)
	if got := s.handle(access, testSecret); got == nil {
		t.Fatal("a valid Access-Request produced no response")
	}
	// A server with no auth handler answers nothing (an internal misconfig).
	unwired := &Server{auth: &Authenticator{}}
	if got := unwired.handle(access, testSecret); got != nil {
		t.Fatal("an unwired authenticator produced a response")
	}
	acctRaw := rawAccountingRequest(t, testSecret, AcctStatusStart, testStationID, nil)
	if got := s.handle(acctRaw, testSecret); got == nil {
		t.Fatal("a valid Accounting-Request produced no response")
	}
	if got := (&Server{auth: auth}).handle(acctRaw, testSecret); got != nil {
		t.Fatal("a server without accounting produced an accounting response")
	}
	// A bad authenticator means the accounting handler errors, and the server
	// drops rather than answering.
	if got := s.handle(acctRaw, []byte("wrong-secret")); got != nil {
		t.Fatal("an unauthenticated Accounting-Request produced a response")
	}
	// An unsupported code is dropped.
	other, err := (&Packet{Code: CodeAccessChallenge}).Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got := s.handle(other, testSecret); got != nil {
		t.Fatal("an unsupported code produced a response")
	}
}

func TestHandleAccountingSinkFailureDrops(t *testing.T) {
	auth, _, _ := newTestAuthenticator()
	acct := &AccountingHandler{Sink: &mockSink{err: errors.New("disk full")}}
	s := &Server{auth: auth, acct: acct}
	raw := rawAccountingRequest(t, testSecret, AcctStatusStart, testStationID, nil)
	if got := s.handle(raw, testSecret); got != nil {
		t.Fatal("a failed accounting record still produced an acknowledgement")
	}
}

func TestEncodeResponse(t *testing.T) {
	if got := encodeResponse(nil); got != nil {
		t.Fatal("a nil packet did not encode to nil")
	}
	over := &Packet{Code: CodeAccessAccept, Attributes: []Attribute{{Type: AttrReplyMessage, Value: make([]byte, MaxAttributeLen+1)}}}
	if got := encodeResponse(over); got != nil {
		t.Fatal("an unencodable packet did not become a drop")
	}
}

// fuzzAccessDatagram builds a syntactically valid Access-Request without
// needing a real token, so it can seed a fuzz corpus from testing.TB.
func fuzzAccessDatagram(tb testing.TB) []byte {
	tb.Helper()
	hidden, err := HideUserPassword(testSecret, testRequestAuth, []byte("cashu-token"))
	if err != nil {
		tb.Fatalf("HideUserPassword: %v", err)
	}
	p := &Packet{Code: CodeAccessRequest, Identifier: 9, Authenticator: testRequestAuth}
	p.SetAttribute(AttrUserPassword, hidden)
	p.SetString(AttrCallingStationID, testStationID)
	raw, err := p.Encode()
	if err != nil {
		tb.Fatalf("Encode: %v", err)
	}
	return raw
}

// FuzzServerHandle mutates arbitrary datagrams against the listener's decision
// path: it must never panic, and any response it emits must be validly signed
// for the request it answers. A nil result means a silent discard, which is a
// legitimate outcome for any input.
func FuzzServerHandle(f *testing.F) {
	f.Add(fuzzAccessDatagram(f))
	f.Add(rawAccountingRequest(f, testSecret, AcctStatusStart, testStationID, nil))
	f.Add(rawAccountingRequest(f, testSecret, AcctStatusStop, testStationID, nil))
	f.Add([]byte{1, 2, 3})
	f.Fuzz(func(t *testing.T, raw []byte) {
		auth, _, _ := newTestAuthenticator()
		s := &Server{auth: auth, acct: newAccountingHandler(&mockSink{})}
		resp := s.handle(raw, testSecret)
		if resp == nil {
			return
		}
		req, err := Decode(raw)
		if err != nil {
			t.Fatalf("a response was produced for an undecodable request: %v", err)
		}
		respPkt, err := Decode(resp)
		if err != nil {
			t.Fatalf("the response itself does not decode: %v", err)
		}
		verifyResponseSignature(t, respPkt, req, testSecret)
	})
}
