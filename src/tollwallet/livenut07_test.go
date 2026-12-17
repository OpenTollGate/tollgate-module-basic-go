//go:build livenut

package tollwallet

// Live NUT-07 proof-state proof against a real mint. Everything here is
// network-gated twice: the `livenut` build tag keeps it out of every normal
// `go test` run, and TOLLGATE_LIVE_MINT must name the mint (skip otherwise).
// Only FakeWallet test mints belong here — no mainnet, no real funds.
//
// Run:
//
//	TOLLGATE_LIVE_MINT=https://testnut.cashu.space go test -tags livenut ./tollwallet -run LiveNUT07 -count=1 -v

import (
	"os"
	"testing"
	"time"

	"github.com/OpenTollGate/gonuts-tollgate/cashu"
	"github.com/OpenTollGate/gonuts-tollgate/cashu/nuts/nut04"
)

// liveMintURL returns the gated mint URL or skips.
func liveMintURL(t *testing.T) string {
	t.Helper()
	mint := os.Getenv("TOLLGATE_LIVE_MINT")
	if mint == "" {
		t.Skip("set TOLLGATE_LIVE_MINT to run the live NUT-07 test")
	}
	return normalizeMintURL(mint)
}

// liveWallet constructs an isolated wallet in a fresh temp dir.
func liveWallet(t *testing.T, mint, name string) *TollWallet {
	t.Helper()
	dir := t.TempDir() + "/" + name
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir wallet %s: %v", name, err)
	}
	tw, err := New(dir, []string{mint}, false)
	if err != nil {
		t.Fatalf("New(%s): %v", name, err)
	}
	t.Cleanup(func() { _ = tw.Shutdown() })
	return tw
}

// liveMint mints `amount` sats by quote → settle-poll → MintQuoteTokens.
func liveMint(t *testing.T, tw *TollWallet, mint string, amount uint64) uint64 {
	t.Helper()
	quote, err := tw.RequestMintQuote(amount, mint)
	if err != nil {
		t.Fatalf("RequestMintQuote(%d): %v", amount, err)
	}
	t.Logf("mint quote id=%s request=%.60s", quote.Quote, quote.Request)

	deadline := time.Now().Add(90 * time.Second)
	for {
		st, err := tw.GetMintQuoteState(quote.Quote)
		if err == nil {
			t.Logf("quote state=%v amount_paid=%d", st.State, st.AmountPaid)
			if st.State == nut04.Paid || st.State == nut04.Issued {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("quote %s never settled (last state err=%v)", quote.Quote, err)
		}
		time.Sleep(3 * time.Second)
	}

	issued, err := tw.MintQuoteTokens(quote.Quote)
	if err != nil {
		t.Fatalf("MintQuoteTokens: %v", err)
	}
	t.Logf("minted %d sats", issued)
	if issued == 0 {
		t.Fatalf("mint issued 0 sats for quote %s", quote.Quote)
	}
	return issued
}

func TestLiveNUT07SpentUnspent(t *testing.T) {
	mint := liveMintURL(t)

	// Wallet A holds funds; wallet B is the independent receiver.
	alice := liveWallet(t, mint, "alice")
	bob := liveWallet(t, mint, "bob")

	minted := liveMint(t, alice, mint, 128)
	t.Logf("alice balance=%d", alice.GetBalanceByMint(mint))

	// Smallest send the keyset's denominations allow; keysets without small
	// denominations make Send fail, so step up until one works.
	var (
		token cashu.Token
		sent  uint64
	)
	for _, amt := range []uint64{4, 8, 16, 32} {
		if amt > minted {
			continue
		}
		tok, err := alice.Send(amt, mint, true)
		if err != nil {
			t.Logf("Send(%d) refused: %v", amt, err)
			continue
		}
		token, sent = tok, amt
		t.Logf("Send(%d) ok: %d proof(s) totalling %d sats", amt, len(tok.Proofs()), tok.Amount())
		break
	}
	if token == nil {
		t.Fatalf("no Send succeeded up to 32 sats from a %d sat wallet", minted)
	}

	// 1. Immediately after Send the proofs must be UNSPENT at the mint.
	spent, err := alice.CheckTokenSpent(token)
	if err != nil {
		t.Fatalf("CheckTokenSpent(unspent): %v", err)
	}
	t.Logf("pre-receive CheckTokenSpent => spent=%t (want false)", spent)
	if spent {
		t.Fatalf("token of %d sats reads SPENT before any receive", sent)
	}

	// 2. Receive into B — the mint atomically swaps the proofs.
	got, err := bob.Receive(token)
	if err != nil {
		t.Fatalf("Receive into second wallet: %v", err)
	}
	t.Logf("bob received %d sats (token face value %d)", got, token.Amount())
	if got == 0 {
		t.Fatalf("receive returned 0 sats")
	}

	// 3. The same proofs must now be SPENT.
	spent, err = alice.CheckTokenSpent(token)
	if err != nil {
		t.Fatalf("CheckTokenSpent(spent): %v", err)
	}
	t.Logf("post-receive CheckTokenSpent => spent=%t (want true)", spent)
	if !spent {
		t.Fatalf("token of %d sats still reads UNSPENT after the mint swapped it", sent)
	}

	// 4. A token whose proof secrets were all mutated was never minted: the
	//    mint must never call it spent, and must refuse to receive it. Either
	//    outcome is acceptable for the state query (unknown Ys answer UNSPENT
	//    or the request is rejected) — reporting SPENT would be a forged
	//    attestation. Every secret is mutated on purpose: CheckTokenSpent is
	//    any-spent, so leaving one genuine proof in place would legitimately
	//    answer SPENT and prove nothing.
	proofs := token.Proofs()
	mutated := make(cashu.Proofs, len(proofs))
	copy(mutated, proofs)
	for i := range mutated {
		mutated[i].Secret = mutated[i].Secret + "-mutated"
	}
	mutToken, err := cashu.NewTokenV4(mutated, mint, cashu.Sat, true)
	if err != nil {
		t.Fatalf("NewTokenV4(mutated): %v", err)
	}
	spent, err = alice.CheckTokenSpent(mutToken)
	if err != nil {
		t.Logf("mutated secret: state query refused as expected: %v", err)
	} else {
		t.Logf("mutated secret: state query answered spent=%t (want false)", spent)
		if spent {
			t.Fatalf("mutated (never-minted) secret reported SPENT by the mint")
		}
	}
	if _, err := bob.Receive(mutToken); err == nil {
		t.Fatalf("mint accepted a token whose proof secret was mutated")
	} else {
		t.Logf("mutated secret: receive refused as expected: %v", err)
	}
}
