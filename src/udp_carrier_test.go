package main

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/udpbond"
)

func TestStartUDPCarrierDisabledAndConfigErrors(t *testing.T) {
	cfg := config_manager.NewDefaultConfig()
	if err := startUDPCarrier(cfg); err != nil {
		t.Fatalf("disabled carrier errored: %v", err)
	}
	cfg.UDPCarrierEnabled = true
	cfg.UDPCarrierMode = "server"
	if err := startUDPCarrier(cfg); err == nil {
		t.Fatal("server without listen/target accepted")
	}
	cfg.UDPCarrierMode = "bogus"
	if err := startUDPCarrier(cfg); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestStartUDPCarrierServerIntegratesWithLoopbackUDP(t *testing.T) {
	echo, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := echo.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = echo.WriteToUDP(buf[:n], addr)
		}
	}()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	carrierAddr := probe.Addr().String()
	_ = probe.Close()

	cfg := config_manager.NewDefaultConfig()
	cfg.UDPCarrierEnabled = true
	cfg.UDPCarrierMode = "server"
	cfg.UDPCarrierListen = carrierAddr
	cfg.UDPCarrierTarget = echo.LocalAddr().String()
	if err := startUDPCarrier(cfg); err != nil {
		t.Fatal(err)
	}
	defer stopUDPCarrier()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &udpbond.Client{ServerAddr: carrierAddr}
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx, func(a string) { ready <- a }) }()
	var local string
	select {
	case local = <-ready:
	case err := <-done:
		t.Fatalf("client exited: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("client not ready")
	}
	raddr, _ := net.ResolveUDPAddr("udp", local)
	app, err := net.DialUDP("udp", nil, raddr)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	_ = app.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := app.Write([]byte("carrier-wired")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := app.Read(buf)
	if err != nil || string(buf[:n]) != "carrier-wired" {
		t.Fatalf("echo=%q err=%v", buf[:n], err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("client did not stop")
	}
}
