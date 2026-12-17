package fipspurchase

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

type ownershipRunner struct{ dir, id, mode string }

func (r ownershipRunner) Buy(ctx context.Context, _ []string, token string) (int, string, string, error) {
	if token != "test-only-token" {
		return 0, "", "", fmt.Errorf("wrong bytes")
	}
	f, err := os.OpenFile(filepath.Join(r.dir, r.id+".effects"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 0, "", "", err
	}
	_, err = f.WriteString("effect\n")
	f.Close()
	if err != nil {
		return 0, "", "", err
	}
	if r.mode == "hold" {
		for {
			if _, err := os.Stat(filepath.Join(r.dir, "release")); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return 0, "", "", ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	return 0, boughtJSON(false), "", nil
}
func TestOwnershipProcess(t *testing.T) {
	dir := os.Getenv("OWNERSHIP_DIR")
	if dir == "" {
		return
	}
	id, mode := os.Getenv("OWNERSHIP_ID"), os.Getenv("OWNERSHIP_MODE")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if mode == "cancel" {
		ctx, cancel = context.WithTimeout(ctx, 150*time.Millisecond)
		defer cancel()
	}
	os.WriteFile(filepath.Join(dir, id+"."+mode+".started"), nil, 0600)
	s := FileIntentStore{Dir: dir}
	var err error
	if mode == "close" {
		err = s.Close(ctx, id, ActionAbort)
	} else {
		_, err = (Purchase{Store: s, Runner: ownershipRunner{dir, id, mode}, TokenSource: testTokenSource}).Recover(ctx, id)
	}
	expected := os.Getenv("OWNERSHIP_EXPECT")
	switch expected {
	case "closed":
		if !errors.Is(err, ErrIntentClosed) {
			t.Fatalf("want closed: %v", err)
		}
	case "cancel":
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want cancellation: %v", err)
		}
	default:
		if err != nil {
			t.Fatal(err)
		}
	}
}
func ownershipChild(t *testing.T, dir, id, mode, expect string) (*exec.Cmd, chan error) {
	t.Helper()
	args := []string{"-test.run=^TestOwnershipProcess$", "-test.count=1"}
	// Child coverage must not overwrite the parent harness's summary files.
	if testing.CoverMode() != "" {
		args = append(args, "-test.gocoverdir="+t.TempDir())
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "OWNERSHIP_DIR="+dir, "OWNERSHIP_ID="+id, "OWNERSHIP_MODE="+mode, "OWNERSHIP_EXPECT="+expect)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, output.String())
		}
		done <- err
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, done
}
func ownershipWait(t *testing.T, dir, name string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); len(b) > 0 {
			return
		}
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("missing %s", name)
}
func ownershipDone(t *testing.T, ch chan error) {
	t.Helper()
	select {
	case err := <-ch:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("child stuck")
	}
}
func ownershipSeed(t *testing.T, dir, id string) {
	t.Helper()
	in := testIntent()
	in.TokenID = id
	in.TokenSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("test-only-token")))
	if err := (FileIntentStore{Dir: dir}).Put(context.Background(), in); err != nil {
		t.Fatal(err)
	}
}
func TestRecoveryOwnershipAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	ownershipSeed(t, dir, "one")
	ownershipSeed(t, dir, "two")
	_, first := ownershipChild(t, dir, "one", "hold", "")
	ownershipWait(t, dir, "one.effects")
	_, cancel := ownershipChild(t, dir, "one", "cancel", "cancel")
	ownershipDone(t, cancel)
	_, other := ownershipChild(t, dir, "two", "run", "")
	ownershipDone(t, other)
	_, second := ownershipChild(t, dir, "one", "run", "closed")
	ownershipWait(t, dir, "one.run.started")
	_, closeDone := ownershipChild(t, dir, "one", "close", "closed")
	ownershipWait(t, dir, "one.close.started")
	time.Sleep(100 * time.Millisecond)
	b, _ := os.ReadFile(filepath.Join(dir, "one.effects"))
	if string(b) != "effect\n" {
		t.Fatalf("concurrent runner effects: %q", b)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	ownershipDone(t, first)
	ownershipDone(t, second)
	ownershipDone(t, closeDone)
	before, _ := os.ReadFile(filepath.Join(dir, "one.json"))
	s := FileIntentStore{Dir: dir}
	if err := s.Close(context.Background(), "one", ActionAbort); !errors.Is(err, ErrIntentClosed) {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "one.json"))
	if string(before) != string(after) {
		t.Fatal("terminal changed")
	}
}
func TestKilledRecoveryOwnerReleasesPending(t *testing.T) {
	dir := t.TempDir()
	ownershipSeed(t, dir, "one")
	cmd, done := ownershipChild(t, dir, "one", "hold", "")
	ownershipWait(t, dir, "one.effects")
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
	s := FileIntentStore{Dir: dir}
	if _, err := s.Get(context.Background(), "one"); err != nil {
		t.Fatal(err)
	}
	f := &fakeRunner{}
	p := Purchase{Store: s, Runner: f, TokenSource: func(context.Context, Intent) (string, error) { return "changed", nil }}
	if _, err := p.Recover(context.Background(), "one"); err == nil || f.calls != 0 {
		t.Fatal("substituted bytes accepted")
	}
	_, next := ownershipChild(t, dir, "one", "run", "")
	ownershipDone(t, next)
}
