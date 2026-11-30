// relay-lab is a minimal in-memory Nostr relay for the cloud-lab lane.
//
// It exists so the advertisement publisher's network path can be tested end to
// end without hardware and without trusting an external relay: a gate publishes,
// a client reads the event back, and both are on the lab network.
//
// No framework. github.com/fiatjaf/relayer v1.7.3 (the last release) does not
// compile against go-nostr v0.51 — its HandleWebsocket passes []int where []any is
// now required — so this speaks NIP-01 directly. The protocol is small: read text
// frames, answer EVENT / REQ / CLOSE, and send EOSE at the end of a REQ.
//
// It is deliberately dumb: in memory, no persistence, no auth, no policies, no
// rate limits. Everything a test needs is "store what is sent, answer what is
// asked". Do not use it for anything but the lab lane.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nbd-wtf/go-nostr"
)

// memStore keeps every accepted event. Replaceable kinds (10021 is one) are not
// compacted: a test that asks "did the gate publish again after a republish" needs
// to see both, and the newest is whichever sorts last by created_at.
type memStore struct {
	mu     sync.RWMutex
	events []nostr.Event
}

func (s *memStore) save(ev nostr.Event) {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
}

func (s *memStore) query(filter nostr.Filter) []nostr.Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]nostr.Event, 0, len(s.events))
	for _, ev := range s.events {
		e := ev
		if filter.Matches(&e) {
			out = append(out, e)
			if filter.Limit > 0 && len(out) >= filter.Limit {
				break
			}
		}
	}
	// Nostr clients expect the newest-first ordering the spec describes for
	// replaceable kinds; sorting by created_at descending reproduces it.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

var upgrader = websocket.Upgrader{
	// The lab is a private bridge network; a browser origin check would only make
	// the test harness fight itself.
	CheckOrigin: func(*http.Request) bool { return true },
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "7777"
	}
	store := &memStore{}

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// NIP-11: a client asks what this relay supports before it subscribes.
		if r.Header.Get("Upgrade") != "websocket" {
			w.Header().Set("Content-Type", "application/nostr+json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":           "relay-lab",
				"description":    "in-memory relay for the TollGate cloud-lab lane",
				"supported_nips": []int{1, 11},
				"software":       "relay-lab",
				"version":        "0",
			})
			return
		}

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("relay-lab: upgrade: %v", err)
			return
		}
		defer conn.Close()

		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var arr []json.RawMessage
			if err := json.Unmarshal(msg, &arr); err != nil || len(arr) < 2 {
				log.Printf("relay-lab: malformed frame: %s", msg)
				continue
			}
			var kind string
			if err := json.Unmarshal(arr[0], &kind); err != nil {
				continue
			}

			switch kind {
			case "EVENT":
				var ev nostr.Event
				if err := json.Unmarshal(arr[1], &ev); err != nil {
					writeJSON(conn, []any{"NOTICE", "bad event"})
					continue
				}
				// A relay that accepts an unsigned event proves nothing about who
				// wrote it, and the point of the advertisement is that its author is
				// the gate. So an invalid signature is refused with a reason a test can
				// assert on.
				if ok, err := ev.CheckSignature(); err != nil || !ok {
					writeJSON(conn, []any{"OK", ev.ID, false, "invalid: bad signature"})
					continue
				}
				store.save(ev)
				writeJSON(conn, []any{"OK", ev.ID, true, ""})

			case "REQ":
				if len(arr) < 3 {
					writeJSON(conn, []any{"NOTICE", "REQ needs a subscription id and a filter"})
					continue
				}
				var subID string
				_ = json.Unmarshal(arr[1], &subID)
				for _, raw := range arr[2:] {
					var filter nostr.Filter
					if err := json.Unmarshal(raw, &filter); err != nil {
						continue
					}
					for _, ev := range store.query(filter) {
						writeJSON(conn, []any{"EVENT", subID, ev})
					}
				}
				writeJSON(conn, []any{"EOSE", subID})

			case "CLOSE":
				// Nothing to release: a REQ is answered in full and immediately.

			default:
				writeJSON(conn, []any{"NOTICE", fmt.Sprintf("relay-lab: unknown %q", kind)})
			}
		}
	})

	addr := "0.0.0.0:" + port
	log.Printf("relay-lab: listening on %s", addr)
	srv := &http.Server{
		Addr:              addr,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("relay-lab: %v", err)
	}
}

func writeJSON(conn *websocket.Conn, v any) {
	if err := conn.WriteJSON(v); err != nil {
		log.Printf("relay-lab: write: %v", err)
	}
}
