package fipspurchase

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoveryRejectsSubstitutedBytesAfterTimeout(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	token := "synthetic A\n"
	f := &fakeRunner{codes: []int{137, 3}}
	p := Purchase{Store: FileIntentStore{Dir: dir}, Runner: f, TokenSource: func(context.Context, Intent) (string, error) { return token, nil }}
	if _, err := p.Execute(ctx, testIntent()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, testIntent().TokenID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]interface{}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record["token_sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(token))) {
		t.Error("exact byte commitment not persisted")
	}
	if strings.Contains(string(raw), token) {
		t.Fatal("bearer token persisted")
	}
	// New store instance models restart; even a whitespace-only substitution is denied.
	p.Store = FileIntentStore{Dir: dir}
	for _, replacement := range []string{"synthetic B\n", "synthetic A"} {
		token = replacement
		res, err := p.Recover(ctx, testIntent().TokenID)
		if err == nil || Next(res.Outcome) != ActionReconcile || f.calls != 1 {
			t.Fatalf("substitution invoked recovery: calls=%d err=%v", f.calls, err)
		}
	}
	token = "synthetic A\n"
	if _, err := p.Recover(ctx, testIntent().TokenID); err != nil {
		t.Fatal(err)
	}
	if f.calls != 2 || f.tokens[1] != token {
		t.Fatal("same-byte recovery not supported")
	}
}

func TestRepeatExecuteRefusesExistingIdentity(t *testing.T) {
	for _, change := range []string{"same", "bytes", "exit", "package", "mint", "terminal"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			in := testIntent()
			token := "synthetic A"
			f := &fakeRunner{}
			if change == "terminal" {
				f.codes = []int{1}
			}
			p := Purchase{Store: FileIntentStore{Dir: dir}, Runner: f, TokenSource: func(context.Context, Intent) (string, error) { return token, nil }}
			if _, err := p.Execute(ctx, in); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, in.TokenID+".json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "bytes":
				token = "synthetic B"
			case "exit":
				in.ExitNpub = "other"
			case "package":
				in.Package = "other"
			case "mint":
				in.MintURL = "https://other.example"
			}
			res, err := p.Execute(ctx, in)
			if err == nil || Next(res.Outcome) != ActionReconcile || f.calls != 1 {
				t.Fatalf("repeat invoked: calls=%d err=%v", f.calls, err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatal("existing journal overwritten")
			}
			if change == "terminal" {
				if _, err := p.Recover(ctx, in.TokenID); err == nil || f.calls != 1 {
					t.Fatal("terminal recovery invoked")
				}
			}
		})
	}
}

func TestLegacyIntentCannotAutomaticallyReplay(t *testing.T) {
	ctx := context.Background()
	store := FileIntentStore{Dir: t.TempDir()}
	if err := store.Put(ctx, testIntent()); err != nil {
		t.Fatal(err)
	}
	f := &fakeRunner{}
	p := Purchase{Store: store, Runner: f, TokenSource: testTokenSource}
	res, err := p.Recover(ctx, testIntent().TokenID)
	if err == nil || Next(res.Outcome) != ActionReconcile || f.calls != 0 {
		t.Fatalf("legacy intent replayed: calls=%d err=%v", f.calls, err)
	}
}
