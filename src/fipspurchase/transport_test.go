package fipspurchase

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAmbiguousRunnerErrorReconciles(t *testing.T) {
	store := FileIntentStore{Dir: t.TempDir()}
	p := Purchase{TokenSource: testTokenSource, Store: store, Runner: failingRunner{}}
	res, err := p.Execute(context.Background(), testIntent())
	if err == nil || Next(res.Outcome) != ActionReconcile {
		t.Fatalf("ambiguous error must reconcile: %+v %v", res, err)
	}
	if _, err := store.Get(context.Background(), testIntent().TokenID); err != nil {
		t.Fatal(err)
	}
}

func TestExecRunnerExactStdinNotArgv(t *testing.T) {
	dir := t.TempDir()
	script := dir + "/buyer"
	body := "#!/bin/sh\ncat > '" + dir + "/stdin'\nprintf '%s\\n' \"$@\" > '" + dir + "/argv'\nexit 3\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	token := "cashu-secret-whole-token\nwith whitespace\n"
	code, _, _, err := (ExecRunner{Path: script}).Buy(context.Background(), []string{"buy", "--token-file", "-"}, token)
	if err != nil || code != 3 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	got, err := os.ReadFile(dir + "/stdin")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != token {
		t.Fatal("subprocess did not receive exact whole token")
	}
	argv, err := os.ReadFile(dir + "/argv")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argv), "cashu-secret") {
		t.Fatal("token leaked to argv")
	}
}

func TestExecRunnerCanceledProcessReconciles(t *testing.T) {
	dir := t.TempDir()
	script := dir + "/buyer"
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf x >> '"+dir+"/calls'\nwhile :; do :; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	store := FileIntentStore{Dir: dir + "/intents"}
	p := Purchase{Store: store, Runner: ExecRunner{Path: script}, TokenSource: testTokenSource}
	res, err := p.Execute(ctx, testIntent())
	if err == nil || Next(res.Outcome) != ActionReconcile {
		t.Fatalf("killed process did not reconcile: %+v %v", res, err)
	}
	if _, err := store.Get(context.Background(), testIntent().TokenID); err != nil {
		t.Fatalf("lost open intent: %v", err)
	}
	calls, err := os.ReadFile(dir + "/calls")
	if err != nil {
		t.Fatal(err)
	}
	if string(calls) != "x" {
		t.Fatalf("automatic second invocation: %q", calls)
	}
	p.Store = FileIntentStore{Dir: dir + "/intents"}
	p.TokenSource = func(context.Context, Intent) (string, error) { return "substituted-token", nil }
	if _, err := p.Recover(context.Background(), testIntent().TokenID); err == nil {
		t.Fatal("substituted token accepted after actual timeout")
	}
	calls, err = os.ReadFile(dir + "/calls")
	if err != nil || string(calls) != "x" {
		t.Fatalf("recovery launched second subprocess: %q %v", calls, err)
	}
}

func TestCustodySourceReceivesRecordedIntentOnRecovery(t *testing.T) {
	in := testIntent()
	token := "synthetic exact token\n"
	f := &fakeRunner{codes: []int{3, 3}}
	seen := 0
	p := Purchase{Store: FileIntentStore{Dir: t.TempDir()}, Runner: f,
		TokenSource: func(_ context.Context, got Intent) (string, error) {
			if got.TokenID != in.TokenID || got.ExitNpub != in.ExitNpub || got.Package != in.Package {
				t.Fatal("source received different intent")
			}
			seen++
			return token, nil
		}}
	if _, err := p.Execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Recover(context.Background(), in.TokenID); err != nil {
		t.Fatal(err)
	}
	if seen != 2 || len(f.tokens) != 2 || f.tokens[0] != token || f.tokens[1] != token {
		t.Fatal("exact custody token not forwarded on both attempts")
	}
}

func TestTokenSourceFailureAndEmptyTokenRefuse(t *testing.T) {
	for _, source := range []func(context.Context, Intent) (string, error){
		func(context.Context, Intent) (string, error) { return "secret", errors.New("secret") },
		func(context.Context, Intent) (string, error) { return " \n", nil },
	} {
		f := &fakeRunner{}
		store := FileIntentStore{Dir: t.TempDir()}
		p := Purchase{Store: store, Runner: f, TokenSource: source}
		res, err := p.Execute(context.Background(), testIntent())
		if err == nil || strings.Contains(err.Error()+res.Said, "secret") || f.calls != 0 {
			t.Fatal("unsafe source failure")
		}
		if err := store.Put(context.Background(), testIntent()); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Recover(context.Background(), testIntent().TokenID); err == nil || f.calls != 0 {
			t.Fatal("recovery invoked without token")
		}
	}
}

func TestExecRunnerRejectsMissingTokenAndRedactsEcho(t *testing.T) {
	dir := t.TempDir()
	script := dir + "/buyer"
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat\nexit 3\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r := ExecRunner{Path: script}
	if _, _, _, err := r.Buy(context.Background(), nil, ""); err == nil {
		t.Fatal("accepted missing input")
	}
	if _, _, _, err := r.Buy(context.Background(), []string{"secret"}, "secret"); err == nil {
		t.Fatal("accepted secret argv")
	}
	_, out, stderr, err := r.Buy(context.Background(), nil, "secret")
	if err != nil || strings.Contains(out+stderr, "secret") {
		t.Fatal("echoed bearer input")
	}
}

func TestMissingTokenRefusesBeforeInvocation(t *testing.T) {
	f := &fakeRunner{}
	p := Purchase{Store: FileIntentStore{Dir: t.TempDir()}, Runner: f}
	if _, err := p.Execute(context.Background(), testIntent()); err == nil {
		t.Fatal("missing token accepted")
	}
	if f.calls != 0 {
		t.Fatal("invoked without token")
	}
}
