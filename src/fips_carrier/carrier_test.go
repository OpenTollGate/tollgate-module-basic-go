package fips_carrier

import (
	"bytes"
	"errors"
	"testing"
)

func testCarrier(t *testing.T, role Role) *Carrier {
	t.Helper()
	carrier, err := New(Config{role, bytes.Repeat([]byte{7}, peerIDSize), bytes.Repeat([]byte{9}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	return carrier
}

func TestFrameRoundTripBetweenFixedPeerRoles(t *testing.T) {
	client := testCarrier(t, RoleClient)
	server := testCarrier(t, RoleServer)
	frame, err := client.Frame(42, []byte("fips UDP payload"))
	if err != nil {
		t.Fatal(err)
	}
	sequence, payload, err := server.Parse(frame)
	if err != nil {
		t.Fatal(err)
	}
	if sequence != 42 || string(payload) != "fips UDP payload" {
		t.Fatalf("bad round trip: sequence=%d payload=%q", sequence, payload)
	}
}

func TestFrameRejectsWrongPeerRoleAndTampering(t *testing.T) {
	client := testCarrier(t, RoleClient)
	frame, err := client.Frame(1, []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	wrongPeer, err := New(Config{RoleServer, bytes.Repeat([]byte{8}, peerIDSize), bytes.Repeat([]byte{9}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := wrongPeer.Parse(frame); !errors.Is(err, ErrPeer) {
		t.Fatalf("wrong peer error = %v, want ErrPeer", err)
	}
	if _, _, err := client.Parse(frame); !errors.Is(err, ErrPeer) {
		t.Fatalf("same role error = %v, want ErrPeer", err)
	}
	server := testCarrier(t, RoleServer)
	frame[len(frame)-1] ^= 1
	if _, _, err := server.Parse(frame); !errors.Is(err, ErrAuth) {
		t.Fatalf("tamper error = %v, want ErrAuth", err)
	}
}

func TestFrameRejectsMalformedAndOversizedInput(t *testing.T) {
	carrier := testCarrier(t, RoleClient)
	if _, err := carrier.Frame(1, make([]byte, MaxPayloadSize+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize error = %v, want ErrTooLarge", err)
	}
	if _, _, err := carrier.Parse([]byte("not a frame")); !errors.Is(err, ErrFrame) {
		t.Fatalf("malformed error = %v, want ErrFrame", err)
	}
}

func TestCarrierRequiresExplicitProvisionedBoundary(t *testing.T) {
	for _, cfg := range []Config{
		{Role: "", PeerID: make([]byte, peerIDSize), Key: make([]byte, 32)},
		{Role: RoleClient, PeerID: make([]byte, peerIDSize-1), Key: make([]byte, 32)},
		{Role: RoleServer, PeerID: make([]byte, peerIDSize), Key: make([]byte, 31)},
	} {
		if _, err := New(cfg); err == nil {
			t.Fatalf("incomplete boundary accepted: %#v", cfg)
		}
	}
}

func TestQueueIsBoundedAndCopiesInput(t *testing.T) {
	queue, err := NewQueue(1)
	if err != nil {
		t.Fatal(err)
	}
	frame := []byte{1, 2, 3}
	if err := queue.Push(frame); err != nil {
		t.Fatal(err)
	}
	frame[0] = 9
	if err := queue.Push([]byte{4}); !errors.Is(err, ErrBackpressure) {
		t.Fatalf("full queue error = %v, want ErrBackpressure", err)
	}
	got, ok := queue.Pop()
	if !ok || !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatalf("queue did not preserve copied frame: %v %v", got, ok)
	}
}

func TestParsePreservesObservableLossAndReordering(t *testing.T) {
	carrier := testCarrier(t, RoleClient)
	peer := testCarrier(t, RoleServer)
	later, _ := carrier.Frame(9, []byte("later"))
	earlier, _ := carrier.Frame(3, []byte("earlier"))
	sequence, _, err := peer.Parse(later)
	if err != nil || sequence != 9 {
		t.Fatalf("later frame = %d, %v", sequence, err)
	}
	sequence, _, err = peer.Parse(earlier)
	if err != nil || sequence != 3 {
		t.Fatalf("carrier must expose, not hide, reordering: %d, %v", sequence, err)
	}
}
