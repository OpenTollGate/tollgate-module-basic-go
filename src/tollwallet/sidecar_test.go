package tollwallet

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeSidecar starts an in-process wallet daemon on a temp unix socket that
// answers the sidecar RPC using handler. It returns the socket path.
func fakeSidecar(t *testing.T, handler func(method string, params json.RawMessage) (any, error)) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "wallet.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					var req sidecarRequest
					if json.Unmarshal(line, &req) != nil {
						return
					}
					res, herr := handler(req.Method, req.Params)
					resp := sidecarResponse{ID: req.ID, OK: herr == nil}
					if herr != nil {
						resp.Error = herr.Error()
					} else if res != nil {
						b, _ := json.Marshal(res)
						resp.Result = b
					}
					out, _ := json.Marshal(resp)
					_, _ = c.Write(append(out, '\n'))
				}
			}(conn)
		}
	}()
	return sock
}

func testHandler(method string, _ json.RawMessage) (any, error) {
	switch method {
	case "info":
		return Manifest{
			Backend: "fake", Kind: "sidecar", Version: "0.0.1",
			Arches:    []string{"aarch64_cortex-a53", "mipsel_24kc"},
			SizeBytes: map[string]int64{"aarch64_cortex-a53": 4_000_000},
			Storage:   StorageInfo{Model: "sqlite", WritesPerPayment: "o(1)", CrashConsistent: true},
		}, nil
	case "decode_token":
		return tokenJSON{Token: "cashuBfake", Mint: "https://mint.example", Amount: 21}, nil
	case "receive":
		return uint64(42), nil
	case "get_balance":
		return uint64(1000), nil
	case "get_balance_by_mint":
		return uint64(500), nil
	case "get_all_mint_balances":
		return map[string]uint64{"https://mint.example": 500}, nil
	case "send":
		return tokenJSON{Token: "cashuAfake", Mint: "https://mint.example", Amount: 5}, nil
	case "send_with_overpayment":
		return "cashuAovp", nil
	case "drain":
		return map[string]any{"token": "cashuAdrain", "mint": "https://mint.example", "amount": 500}, nil
	case "melt_to_lightning":
		return nil, nil
	case "request_mint_quote":
		// Canonical wire format (snake_case), matching the real daemon.
		return map[string]any{"quote_id": "q1", "request": "lnbc1", "state": 0, "amount": 21, "expiry": 123}, nil
	case "mint_quote_state":
		return StatePaid, nil
	case "mint_tokens":
		return uint64(21), nil
	case "request_melt_quote":
		return map[string]any{"quote_id": "m1", "amount": 10, "fee_reserve": 1, "state": 0, "expiry": 99}, nil
	case "melt_quote_state":
		return map[string]any{"quote_id": "m1", "amount": 10, "fee_reserve": 1, "state": 1, "expiry": 99}, nil
	case "melt":
		return map[string]any{"quote_id": "m1", "paid": true, "preimage": "ff"}, nil
	case "swap_fee_sats":
		return uint64(7), nil
	case "shutdown":
		return nil, nil
	default:
		return nil, errors.New("unknown method " + method)
	}
}

func TestSidecarWalletContract(t *testing.T) {
	sock := fakeSidecar(t, testHandler)

	sw, manifest, err := NewSidecarWallet(sock)
	if err != nil {
		t.Fatalf("NewSidecarWallet: %v", err)
	}
	if manifest.Backend != "fake" || manifest.Kind != "sidecar" {
		t.Errorf("unexpected manifest: %+v", manifest)
	}
	if manifest.SizeBytes["aarch64_cortex-a53"] != 4_000_000 {
		t.Errorf("manifest size not decoded: %+v", manifest.SizeBytes)
	}

	tok, err := sw.DecodeToken("cashuBfake")
	if err != nil {
		t.Fatalf("DecodeToken: %v", err)
	}
	if tok.Amount() != 21 || tok.Mint() != "https://mint.example" {
		t.Errorf("DecodeToken token = %d/%s", tok.Amount(), tok.Mint())
	}
	if ser, _ := tok.Serialize(); ser != "cashuBfake" {
		t.Errorf("Serialize = %q", ser)
	}
	tok.Close()

	if got, err := sw.Receive(tok); err != nil || got != 42 {
		t.Errorf("Receive = %d, %v", got, err)
	}
	if got := sw.GetBalance(); got != 1000 {
		t.Errorf("GetBalance = %d", got)
	}
	if got := sw.GetBalanceByMint("https://mint.example"); got != 500 {
		t.Errorf("GetBalanceByMint = %d", got)
	}
	if got := sw.GetAllMintBalances()["https://mint.example"]; got != 500 {
		t.Errorf("GetAllMintBalances = %v", got)
	}
	if s, err := sw.SendWithOverpayment(5, "https://mint.example", 1, 1); err != nil || s != "cashuAovp" {
		t.Errorf("SendWithOverpayment = %q, %v", s, err)
	}
	sent, err := sw.Send(5, "https://mint.example", false)
	if err != nil || sent.Amount() != 5 {
		t.Errorf("Send = %v, %v", sent, err)
	}
	if drained, amt, err := sw.Drain("https://mint.example"); err != nil || amt != 500 || drained.Amount() != 500 {
		t.Errorf("Drain = %v %d %v", drained, amt, err)
	}
	if err := sw.MeltToLightning("https://mint.example", 10, 1, "user@example.com"); err != nil {
		t.Errorf("MeltToLightning: %v", err)
	}
	if q, err := sw.RequestMintQuote(21, "https://mint.example"); err != nil || q.QuoteID != "q1" || q.State != StateUnpaid {
		t.Errorf("RequestMintQuote = %+v, %v", q, err)
	}
	if st, err := sw.GetMintQuoteState("q1"); err != nil || st != StatePaid {
		t.Errorf("GetMintQuoteState = %v, %v", st, err)
	}
	if n, err := sw.MintTokens("q1"); err != nil || n != 21 {
		t.Errorf("MintTokens = %d, %v", n, err)
	}
	if q, err := sw.RequestMeltQuote("lnbc1", "https://mint.example"); err != nil || q.QuoteID != "m1" {
		t.Errorf("RequestMeltQuote = %+v, %v", q, err)
	}
	if st, err := sw.CheckMeltQuoteState("m1"); err != nil || st.QuoteID != "m1" || st.State != StatePaid {
		t.Errorf("CheckMeltQuoteState = %+v, %v", st, err)
	}
	if r, err := sw.Melt("m1"); err != nil || !r.Paid || r.Preimage != "ff" {
		t.Errorf("Melt = %+v, %v", r, err)
	}
	if fee, err := sw.SwapFeeSats(tok); err != nil || fee != 7 {
		t.Errorf("SwapFeeSats = %d, %v; want 7, nil", fee, err)
	}
	if err := sw.Shutdown(); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
}

func TestSidecarWalletError(t *testing.T) {
	sock := fakeSidecar(t, func(method string, _ json.RawMessage) (any, error) {
		return nil, errors.New("boom: " + method)
	})
	sw, _, err := NewSidecarWallet(sock)
	if err == nil {
		t.Fatal("expected handshake error")
	}
	_ = sw
}

func TestSidecarWalletUnreachable(t *testing.T) {
	_, _, err := NewSidecarWallet(filepath.Join(t.TempDir(), "nope.sock"))
	if !errors.Is(err, ErrSidecarNotConnected) {
		t.Fatalf("expected ErrSidecarNotConnected, got %v", err)
	}
}

var _ WalletPort = (*SidecarWallet)(nil)

// fakeDropDaemon serves one connection: it records every request it
// receives, then closes the connection without answering when the
// handler says so — a daemon that may already have executed the request.
// Requests are read through the returned snapshot function, which takes
// the same mutex the handlers append under: reading the slice directly
// from the test goroutine is a data race (the detector flagged exactly
// that on the reconnect path).
func fakeDropDaemon(t *testing.T, dropFor map[string]bool) (string, func() []string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "wallet.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	seen := []string{}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					var req sidecarRequest
					if json.Unmarshal(line, &req) != nil {
						return
					}
					mu.Lock()
					seen = append(seen, req.Method)
					drop := dropFor[req.Method]
					mu.Unlock()
					if drop {
						return // executed, never answered
					}
					var result any
					switch req.Method {
					case "info":
						result = Manifest{Backend: "fake", Kind: "sidecar"}
					case "get_balance":
						result = uint64(42)
					default:
						resp, _ := json.Marshal(sidecarResponse{ID: req.ID, OK: false, Error: "unexpected " + req.Method})
						c.Write(append(resp, '\n'))
						continue
					}
					resp, _ := json.Marshal(sidecarResponse{ID: req.ID, OK: true, Result: mustJSONAny(result)})
					c.Write(append(resp, '\n'))
				}
			}(conn)
		}
	}()
	snapshot := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
	return sock, snapshot
}

func mustJSONAny(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// TestSidecarSwapFeeSats_UnimplementedSurfacesAsError: a daemon without
// the RPC answers ok:false — per the port contract that must surface as
// an error so callers fall back to classifying Receive themselves.
func TestSidecarSwapFeeSats_UnimplementedSurfacesAsError(t *testing.T) {
	sock := fakeSidecar(t, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "info":
			return Manifest{Backend: "fake", Kind: "sidecar"}, nil
		case "decode_token":
			return tokenJSON{Token: "cashuBfake", Mint: "https://mint.example", Amount: 21}, nil
		}
		return nil, errors.New("unknown method " + method)
	})
	sw, _, err := NewSidecarWallet(sock)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer sw.Shutdown()
	tok, _ := sw.DecodeToken("cashuBfake")
	if _, err := sw.SwapFeeSats(tok); err == nil {
		t.Fatal("SwapFeeSats on a daemon without the method must return an error")
	}
}

// TestSidecarMoneyMovingRequest_NotRetriedAfterWrite pins the retry
// classification: when the daemon receives (and here: executes) a send but
// dies before answering, the client must surface ErrSidecarAmbiguous and
// must NOT put a second copy of the request on the wire — the old loop
// re-executed money-moving RPCs.
func TestSidecarMoneyMovingRequest_NotRetriedAfterWrite(t *testing.T) {
	sock, seenSnapshot := fakeDropDaemon(t, map[string]bool{"send": true})
	sw, _, err := NewSidecarWallet(sock)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer sw.Shutdown()

	_, err = sw.Send(50, "https://mint.example", false)
	if !errors.Is(err, ErrSidecarAmbiguous) {
		t.Fatalf("Send after an unanswered write = %v; want ErrSidecarAmbiguous", err)
	}
	if got := seenSnapshot(); len(got) != 2 { // info + exactly one send
		t.Fatalf("daemon saw %v; want exactly one send (no blind retry)", got)
	}
}

// TestSidecarReadOnlyRequest_RetriedAfterWrite: a read that was answered
// by silence may be re-issued — a duplicate read cannot double-spend.
func TestSidecarReadOnlyRequest_RetriedAfterWrite(t *testing.T) {
	var drops atomic.Int64
	sock := filepath.Join(t.TempDir(), "wallet.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					var req sidecarRequest
					if json.Unmarshal(line, &req) != nil {
						return
					}
					var result any
					switch req.Method {
					case "info":
						result = Manifest{Backend: "fake", Kind: "sidecar"}
					case "get_balance":
						drops.Add(1)
						if drops.Load() == 1 {
							return // first read dies unanswered
						}
						result = uint64(42)
					default:
						resp, _ := json.Marshal(sidecarResponse{ID: req.ID, OK: false, Error: "unexpected " + req.Method})
						c.Write(append(resp, '\n'))
						continue
					}
					resp, _ := json.Marshal(sidecarResponse{ID: req.ID, OK: true, Result: mustJSONAny(result)})
					c.Write(append(resp, '\n'))
				}
			}(conn)
		}
	}()

	sw, _, err := NewSidecarWallet(sock)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer sw.Shutdown()

	if got := sw.GetBalance(); got != 42 {
		t.Fatalf("GetBalance = %d; want 42 (read-only retry must recover)", got)
	}
}

// TestSidecarReceiveAmbiguity_SurfacesAsOutcomeUnknown pins the PORT
// contract, not the client's: a written-but-unanswered receive on the
// sidecar backend must reach the merchant as ErrOutcomeUnknown — the
// do-not-resubmit class (#640) — exactly like the gonuts path's
// AmbiguousOutcomeError mapping. Without it the merchant's generic
// "payment failed" notice invites a resubmit that, if the daemon did
// execute the swap, converts an ambiguous outcome into value-taken-
// no-session (the #258 class, on the cdk backend).
func TestSidecarReceiveAmbiguity_SurfacesAsOutcomeUnknown(t *testing.T) {
	sock, _ := fakeDropDaemon(t, map[string]bool{"receive": true})
	sw, _, err := NewSidecarWallet(sock)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer sw.Shutdown()

	token := &sidecarToken{mint: "https://mint.example", amount: 100, serialized: "cashuBfake"}
	_, err = sw.Receive(token)
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Receive after an unanswered write = %v; want ErrOutcomeUnknown (port contract)", err)
	}
	if !errors.Is(err, ErrSidecarAmbiguous) {
		t.Fatalf("Receive after an unanswered write = %v; want it still wrapping ErrSidecarAmbiguous for diagnostics", err)
	}
}
