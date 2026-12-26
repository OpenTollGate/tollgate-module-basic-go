package udpbond

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"
)

func TestFrameRoundTripAndBounds(t *testing.T) {
	var b bytes.Buffer
	if err := WriteFrame(&b, []byte("fips-udp")); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFrame(&b)
	if err != nil || string(got) != "fips-udp" {
		t.Fatalf("got %q err %v", got, err)
	}
	if err := WriteFrame(&b, make([]byte, MaxDatagram+1)); err == nil {
		t.Fatal("oversized frame accepted")
	}
	// Invalid length header must not allocate huge memory.
	bad := []byte{0xff, 0xff, 0xff, 0xff}
	if _, err := ReadFrame(bytes.NewReader(bad)); err == nil {
		t.Fatal("invalid frame length accepted")
	}
}

func TestUDPOverTCPCarrierEndToEnd(t *testing.T) {
	// UDP echo target (stands in for a FIPS peer behind the carrier).
	echo, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		buf := make([]byte, 65535)
		for {
			n, addr, err := echo.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = echo.WriteToUDP(buf[:n], addr)
		}
	}()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &Server{Target: echo.LocalAddr().(*net.UDPAddr)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()

	client := &Client{ServerAddr: ln.Addr().String()}
	addrCh := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx, func(a string) { addrCh <- a }) }()
	var localAddr string
	select {
	case localAddr = <-addrCh:
	case err := <-done:
		t.Fatalf("client exited early: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("client did not become ready")
	}
	raddr, _ := net.ResolveUDPAddr("udp", localAddr)
	app, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	_ = app.SetDeadline(time.Now().Add(3 * time.Second))
	for _, payload := range []string{"hello-fips", "second-datagram"} {
		if _, err := app.Write([]byte(payload)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 128)
		n, err := app.Read(buf)
		if err != nil {
			t.Fatalf("read echo: %v", err)
		}
		if string(buf[:n]) != payload {
			t.Fatalf("echo = %q, want %q", buf[:n], payload)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("client did not stop on cancel")
	}
}
