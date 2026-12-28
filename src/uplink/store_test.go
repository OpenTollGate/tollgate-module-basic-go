package uplink

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := Store{Path: filepath.Join(dir, "uplink.json"), BootID: "boot-a"}
	snap := Snapshot{PathID: "fips", Evidence: []Evidence{carrying("https-payload", t0, time.Minute, 512)}}
	if err := s.Write(snap, t0); err != nil {
		t.Fatal(err)
	}
	got, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.BootID != "boot-a" || got.SchemaVersion != SchemaVersion {
		t.Fatalf("store dropped bookkeeping: %+v", got)
	}
	if v := Decide(got, Required{"https-payload"}, t0); !v.Allowed {
		t.Fatalf("round-tripped snapshot not usable: %+v", v)
	}
}

// The write must be atomic: a crash never leaves a parseable half-file.
func TestStoreWriteIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uplink.json")
	s := Store{Path: path, BootID: "b"}

	// Seed a valid document, then overwrite it many times while a reader
	// concurrently parses. Every read must see a complete document.
	if err := s.Write(Snapshot{Evidence: []Evidence{carrying("https-payload", t0, time.Minute, 1)}}, t0); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var bad error
	var mu sync.Mutex
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.Read(); err != nil && !errors.Is(err, ErrNoEvidence) {
				mu.Lock()
				bad = err
				mu.Unlock()
				return
			}
		}
	}()
	for i := 0; i < 200; i++ {
		if err := s.Write(Snapshot{Evidence: []Evidence{carrying("https-payload", t0, time.Minute, int64(i+1))}}, t0); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	if bad != nil {
		t.Fatalf("reader saw a partial document: %v", bad)
	}
	// No temporary files may be left behind.
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if len(e.Name()) > 7 && e.Name()[:7] == ".uplink" {
			t.Fatalf("temporary file leaked: %s", e.Name())
		}
	}
}

// Evidence from before a restart cannot describe the current path.
func TestStoreRejectsForeignBoot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uplink.json")
	old := Store{Path: path, BootID: "boot-a"}
	if err := old.Write(Snapshot{Evidence: []Evidence{carrying("https-payload", t0, time.Hour, 512)}}, t0); err != nil {
		t.Fatal(err)
	}
	now := Store{Path: path, BootID: "boot-b"}
	if _, err := now.ReadForBoot(); !errors.Is(err, ErrStale) {
		t.Fatalf("foreign boot accepted: %v", err)
	}
	// And the same boot reads it fine.
	if _, err := old.ReadForBoot(); err != nil {
		t.Fatalf("own boot refused: %v", err)
	}
}

func TestStoreMissingIsNoEvidence(t *testing.T) {
	s := Store{Path: filepath.Join(t.TempDir(), "absent.json"), BootID: "b"}
	if _, err := s.Read(); !errors.Is(err, ErrNoEvidence) {
		t.Fatalf("missing document reported %v", err)
	}
}

// A truncated document must not parse into a permissive snapshot.
func TestStoreCorruptIsRefused(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uplink.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"evidence":[{"source":"pro`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := Store{Path: path, BootID: "b"}
	if _, err := s.Read(); err == nil {
		t.Fatal("truncated document accepted")
	}
}

func TestStoreRequiresBootIDAndPath(t *testing.T) {
	if err := (Store{Path: filepath.Join(t.TempDir(), "x")}).Write(Snapshot{}, t0); err == nil {
		t.Fatal("write without boot id accepted")
	}
	if err := (Store{BootID: "b"}).Write(Snapshot{}, t0); err == nil {
		t.Fatal("write without path accepted")
	}
}
