package uplink

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileSourceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uplink.json")
	now := time.Now()
	env := withEntitlement(baseEnvelope(now))

	if err := WriteEvidence(path, env); err != nil {
		t.Fatalf("WriteEvidence: %v", err)
	}
	got, err := FileEvidenceSource{Path: path}.Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if got.PathID != env.PathID || got.DeliveryState != env.DeliveryState {
		t.Fatalf("round trip lost fields: %+v", got)
	}
	if got.Entitlement == nil || got.Entitlement.Package != "1GB/1d" {
		t.Fatalf("entitlement lost: %+v", got.Entitlement)
	}
	// And the whole policy path agrees.
	p := newTestPolicy(t, FileEvidenceSource{Path: path}, now)
	if d := p.AllowSale(context.Background()); !d.Sell {
		t.Fatalf("policy refused a valid on-disk envelope: %+v", d)
	}
}

func TestFileSourceAbsentIsUnknownNotUp(t *testing.T) {
	p := newTestPolicy(t, FileEvidenceSource{Path: filepath.Join(t.TempDir(), "absent.json")}, time.Now())
	d := p.AllowSale(context.Background())
	if d.Sell {
		t.Fatal("absent evidence allowed a sale")
	}
	if d.State != StateUnknown {
		t.Fatalf("state = %q want unknown", d.State)
	}
}

func TestFileSourceTornWriteIsUnknownNotUp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uplink.json")
	// A half-written document: exactly what a reader may catch mid-write if a
	// producer ever forgets the rename.
	if err := os.WriteFile(path, []byte(`{"schema_version":"1","path_id":"br-lan",`), 0o644); err != nil {
		t.Fatal(err)
	}
	p := newTestPolicy(t, FileEvidenceSource{Path: path}, time.Now())
	if d := p.AllowSale(context.Background()); d.Sell {
		t.Fatal("torn evidence allowed a sale")
	}
}

// A status file whose process is alive but which stopped being updated must not
// keep selling. This is the row that catches "the daemon is running, so we are
// fine".
func TestFrozenEvidenceStopsSalesEvenWithALiveWriter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uplink.json")
	written := time.Now()
	env := withEntitlement(baseEnvelope(written))
	if err := WriteEvidence(path, env); err != nil {
		t.Fatal(err)
	}
	// Immediately: sales allowed.
	p := newTestPolicy(t, FileEvidenceSource{Path: path}, written)
	if d := p.AllowSale(context.Background()); !d.Sell {
		t.Fatalf("fresh evidence refused: %+v", d)
	}
	// Four windows later, same file, same process, no new write.
	later := written.Add(4 * time.Duration(env.ValidForMS) * time.Millisecond)
	p2 := newTestPolicy(t, FileEvidenceSource{Path: path}, later)
	d := p2.AllowSale(context.Background())
	if d.Sell {
		t.Fatal("frozen evidence kept selling")
	}
	if d.State != StateUnknown {
		t.Fatalf("state = %q want unknown (stale is not down)", d.State)
	}
}

func TestWriteEvidenceThenOverwriteIsAtomicForReaders(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "uplink.json")
	now := time.Now()
	first := withEntitlement(baseEnvelope(now))
	if err := WriteEvidence(path, first); err != nil {
		t.Fatal(err)
	}
	// Readers must never observe a temp file as the evidence path.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "uplink.json" {
			t.Fatalf("leftover file in evidence dir: %s", e.Name())
		}
	}
	second := first
	second.BootID = "boot-b"
	if err := WriteEvidence(path, second); err != nil {
		t.Fatal(err)
	}
	got, err := FileEvidenceSource{Path: path}.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.BootID != "boot-b" {
		t.Fatalf("boot id = %q want the new one", got.BootID)
	}
}

func TestNewBootIDDiffersAcrossLifetimes(t *testing.T) {
	a := NewBootID(time.Now(), 1)
	b := NewBootID(time.Now().Add(time.Nanosecond), 1)
	if a == b {
		t.Fatal("boot id repeated across lifetimes")
	}
	if err := envWithBoot(a).Validate(); err != nil {
		t.Fatalf("generated boot id unusable: %v", err)
	}
}

func envWithBoot(boot string) Envelope {
	now := time.Now()
	e := baseEnvelope(now)
	e.BootID = boot
	return e
}

func TestErrNoEvidenceFileIsDistinct(t *testing.T) {
	_, err := FileEvidenceSource{Path: filepath.Join(t.TempDir(), "nope.json")}.Latest(context.Background())
	if !errors.Is(err, ErrNoEvidenceFile) {
		t.Fatalf("err = %v want ErrNoEvidenceFile", err)
	}
}
