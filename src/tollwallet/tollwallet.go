package tollwallet

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/OpenTollGate/gonuts-tollgate/cashu"
	"github.com/OpenTollGate/gonuts-tollgate/cashu/nuts/nut04"
	"github.com/OpenTollGate/gonuts-tollgate/cashu/nuts/nut07"
	"github.com/OpenTollGate/gonuts-tollgate/cashu/nuts/nut10"
	"github.com/OpenTollGate/gonuts-tollgate/crypto"
	"github.com/OpenTollGate/gonuts-tollgate/wallet"
	"github.com/OpenTollGate/gonuts-tollgate/wallet/client"
	"github.com/OpenTollGate/gonuts-tollgate/wallet/storage"
	"github.com/OpenTollGate/tollgate-module-basic-go/src/lightning"
)

var ErrTokenAlreadySpent = errors.New("Token already spent")
var ErrLockedToken = errors.New("token has spending conditions and cannot be spent by the gateway")

// ErrCheckStateUnsupported reports a wallet backend that cannot answer
// NUT-07 proof-state questions (cdk adapter, sidecar until the protocol
// grows the operation). Callers must treat the outcome as unresolved.
var ErrCheckStateUnsupported = errors.New("wallet backend cannot answer proof-state (NUT-07) queries")

// ErrOutcomeUnknown reports a money-moving request whose result the mint never
// answered (response dropped, timeout, connection cut mid-response). The mint
// may have processed it, so the customer must not be told to resubmit the same
// note and the caller must reconcile before any regeneration. Wrapped by the
// Receive boundary from the wallet client's AmbiguousOutcomeError (gonuts
// v0.13.0: no same-body POST retry on network errors).
var ErrOutcomeUnknown = errors.New("mint did not answer; the outcome is unknown")

// ErrWalletNotInitialized is returned by wallet operations when the underlying
// cashu wallet has not been initialized (for example on a bare Merchant or in
// degraded mode), so callers get an error instead of a nil-pointer panic.
var ErrWalletNotInitialized = errors.New("wallet not initialized")

// ErrWalletLocked is returned when the wallet database could not be opened
// because another process still holds its file lock (the bbolt flock behind
// the gonuts backend, held for a bounded 5 s open timeout). It is the
// single-writer invariant's refusal path (#504): exactly one process may
// have write access to a wallet DB, and a conflicting open must fail fast
// with an operator-actionable message instead of degrading silently.
var ErrWalletLocked = errors.New("wallet database is held by another process")

type TollWallet struct {
	wallet                     *wallet.Wallet
	acceptedMints              []string
	allowAndSwapUntrustedMints bool
	registeredMints            map[string]bool
	mu                         sync.Mutex
	// mintMu guards acceptedMints: AcceptMint grows the slice at runtime
	// (late-admission of a recovered mint) while Receive reads it on every
	// payment.
	mintMu sync.RWMutex
}

// New creates a new Cashu wallet instance
func New(walletPath string, acceptedMints []string, allowAndSwapUntrustedMints bool) (*TollWallet, error) {
	log.Printf("TollWallet.New: Initializing wallet at path: %s", walletPath)
	log.Printf("TollWallet.New: Accepted mints: %v", acceptedMints)

	// TODO: We want to restore from our mnemnonic seed phrase on startup as we have to keep our db in memory
	// TODO: Copy approach from alby: https://github.com/getAlby/hub/blob/158d4a2539307bda289149792c3748d44c9fed37/lnclient/cashu/cashu.go#L46

	if len(acceptedMints) < 1 {
		return nil, fmt.Errorf("No mints provided. Wallet requires at least 1 accepted mint, none were provided")
	}

	config := wallet.Config{WalletPath: walletPath, CurrentMintURL: normalizeMintURL(acceptedMints[0])}
	log.Printf("TollWallet.New: Loading wallet with config: %+v", config)

	// TODO: Fix issue where wallet db is not unlocked if it doesn't get a nework connection when the tollgate application boots.
	// This causes issues when receiving later (aka, after first connect to upstream AFTER tollgate starts).
	// The issue arises because of our hacky fork of gonuts for the offline functionatlity we need. Long term fix is switching to CDK.
	cashuWallet, err := wallet.LoadWallet(config)

	if err != nil {
		// The single-writer refusal must be distinguishable from every other
		// construction failure (#504): a lock held by another process is an
		// operator problem (stop the other wallet holder), not a degraded-
		// mode trigger.
		if errors.Is(err, storage.ErrDBLocked) {
			return nil, fmt.Errorf("%w: %v", ErrWalletLocked, err)
		}
		// #818 self-heal: init tripped over keyset(s) the mint retired
		// (NUT-19 "Unknown Keyset"). gonuts-tollgate already tolerates
		// retired records on load (the fix this branch pins); this hook
		// covers the residual class — a REACHABLE mint whose current
		// active-keyset fetch refuses unknown-keyset (e.g. /v1/keysets
		// lists an id neither /v1/keys nor /v1/keys/{id} will serve) —
		// where one bounded re-fetch of the keyset set (the same NUT-02
		// probe registerMint uses) and ONE retry of the load is enough to
		// proceed instead of degrading. Anything else (storage errors,
		// unreachable mint, real refusals) degrades exactly as before —
		// the storage-degraded family (#583/#1035) is a separate slice.
		if wallet.IsUnknownKeysetError(err) && mintServesKeysets(normalizeMintURL(acceptedMints[0]), registerMintKeysetTimeout) {
			log.Printf("TollWallet.New: init failed on a keyset the mint no longer knows (%v) — mint reachable, re-fetching keyset set and retrying once", err)
			cashuWallet, err = wallet.LoadWallet(config)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to create wallet: %w", err)
		}
	}

	tw := &TollWallet{
		wallet:                     cashuWallet,
		acceptedMints:              acceptedMints,
		allowAndSwapUntrustedMints: allowAndSwapUntrustedMints,
		registeredMints:            map[string]bool{normalizeMintURL(acceptedMints[0]): true},
	}

	for _, mintURL := range acceptedMints[1:] {
		tw.registerMint(mintURL)
	}

	return tw, nil
}

// normalizeMintURL returns the canonical form of a mint URL: scheme and
// host lowercased, at most one trailing slash on the path. It is the single
// mint-identity function for the whole package: registry keys
// (registeredMints, and the URLs handed to wallet.AddMint) and URL
// comparison (MintURLMatches) both derive from it, so two spellings of one
// logical mint — e.g. https://mint.example/Bitcoin and
// https://mint.example/Bitcoin/ — can never become two wallet entries
// (issue #375). Path casing is preserved: /Bitcoin and /Liquid are
// different paths on the same mint. Unparseable inputs are returned
// trimmed, so equality still behaves as a plain string comparison there.
// normalizeMintURL reduces a mint URL to its canonical identity:
// scheme+host+path. Mint-identity-irrelevant components are discarded —
// userinfo credentials, query strings and fragments never select a
// different mint — and default ports (443/https, 80/http) are dropped so
// "https://m/Bitcoin" and "https://m:443/Bitcoin" are one mint, not two.
// Trailing slashes collapse (any number of them), but an escaped slash
// ("%2F") is part of the path text and stays distinct from a real one.
// Mints already registered under distinct non-canonical spellings are
// still merged read-side by GetAllMintBalances.
func normalizeMintURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return trimmed
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = canonicalHost(u.Scheme, u.Host)
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""

	escaped := u.EscapedPath()
	escaped = strings.TrimRight(escaped, "/")
	if escaped == "" {
		escaped = "/"
	}
	if decoded, unescapeErr := url.PathUnescape(escaped); unescapeErr == nil {
		u.Path = decoded
		if decoded == escaped {
			u.RawPath = ""
		} else {
			u.RawPath = escaped
		}
	} else {
		u.Path = escaped
	}
	return u.String()
}

// canonicalHost lowercases the host and drops the scheme's default port.
// IPv6 literals keep their brackets.
func canonicalHost(scheme, host string) string {
	hostname := strings.ToLower(host)
	port := ""
	if h, p, err := net.SplitHostPort(host); err == nil {
		hostname = strings.ToLower(h)
		port = p
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port == "" {
		return hostname
	}
	if strings.Contains(hostname, ":") {
		return "[" + hostname + "]:" + port
	}
	return hostname + ":" + port
}

func (w *TollWallet) registerMint(mintURL string) {
	canonical := normalizeMintURL(mintURL)

	w.mu.Lock()
	if w.registeredMints[canonical] {
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()

	// gonuts' AddMint does its OWN network I/O and carries no http.Client
	// timeout, so a mint that accepts the connection and never answers can stall
	// the WHOLE wallet construction — measured 113-347 s for 7 mints in the
	// module's own notes (src/startup_gate.go), which outlasts the installer's
	// health window and made a healthy install report "the merchant is degraded".
	//
	// Guard it: only hand AddMint a mint that answers OUR bounded keyset request
	// first. The probe and AddMint are SEPARATE exchanges, so this makes an
	// AddMint hang UNLIKELY rather than impossible — a mint can answer /v1/keysets
	// promptly and then stall AddMint's own fetches. The bound NARROWS the hang
	// window; it does not close it. The real closure is a goroutine-with-timeout
	// around AddMint, or moving registration off the boot path entirely — a
	// follow-up; the installer side additionally reports the resulting slow start
	// as a non-fatal "pending" rather than a failure.
	//
	// Residual worst case: one registerMintKeysetTimeout PER reachable mint, run
	// sequentially — with 7 mints and the 8 s default that is 56 s at boot, well
	// under the 113-347 s it replaces, but still potentially longer than the
	// installer's health window. A mint that does not answer is left UNREGISTERED
	// rather than blocking boot — ensureMintRegistered retries it on first use,
	// so the FIRST payment routed to that mint pays a bounded <=8 s probe inline
	// (a latency change, not a correctness one), and the reachable-set callbacks
	// admit it once it recovers. Registration is sequential, so exactly one
	// AddMint is ever in flight and gonuts is never called concurrently.
	if !mintServesKeysets(canonical, registerMintKeysetTimeout) {
		log.Printf("TollWallet: mint %s did not answer a bounded keyset check in %s — deferring registration", canonical, registerMintKeysetTimeout)
		return
	}

	// Register the canonical form: gonuts keys its in-memory mint map by
	// url.Parse(url).String(), which preserves trailing slashes, so passing
	// a non-canonical URL here is exactly how duplicate per-mint entries
	// (and phantom duplicate balances) were created.
	if _, err := w.wallet.AddMint(canonical); err != nil {
		log.Printf("TollWallet: failed to register mint %s: %v", canonical, err)
		return
	}

	w.mu.Lock()
	w.registeredMints[canonical] = true
	w.mu.Unlock()
	log.Printf("TollWallet: registered mint %s", canonical)
}

// registerMintKeysetTimeout bounds ONE mint's pre-registration keyset check.
// Deliberately short: the reachable-only selection already ran a full probe, so
// a mint that does not answer quickly here is one AddMint would hang on.
var registerMintKeysetTimeout = 8 * time.Second

// mintServesKeysets reports whether mintURL answers a bounded GET /v1/keysets
// with a usable (non-empty) keyset list — the same usability signal the health
// tracker's probe uses, but with OUR OWN client so gonuts is only ever handed a
// mint that just answered.
func mintServesKeysets(mintURL string, timeout time.Duration) bool {
	client := &http.Client{Timeout: timeout}
	url := strings.TrimRight(mintURL, "/") + "/v1/keysets"
	resp, err := client.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	var body struct {
		Keysets []json.RawMessage `json:"keysets"`
	}
	return json.NewDecoder(resp.Body).Decode(&body) == nil && len(body.Keysets) > 0
}

func (w *TollWallet) ensureMintRegistered(mintURL string) {
	normalized := normalizeMintURL(mintURL)

	w.mu.Lock()
	if w.registeredMints[normalized] {
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()

	w.registerMint(mintURL)
}

func (w *TollWallet) Shutdown() error {
	if w.wallet != nil {
		return w.wallet.Shutdown()
	}
	return nil
}

// AcceptMint admits a configured mint into the accepted set at runtime.
// It exists because the set is otherwise frozen at wallet construction:
// a mint that was unreachable at boot (mint outage during router
// startup) would stay rejected forever even after it recovered. The
// health tracker calls this when a configured mint becomes reachable.
// Idempotent; registration with the underlying wallet is best-effort —
// Receive's ensureMintRegistered retries it on first use.
func (w *TollWallet) AcceptMint(mintURL string) error {
	mint := normalizeMintURL(mintURL)

	w.mintMu.Lock()
	if contains(w.acceptedMints, mint) {
		w.mintMu.Unlock()
		return nil
	}
	w.acceptedMints = append(w.acceptedMints, mint)
	w.mintMu.Unlock()

	if w.wallet != nil {
		w.registerMint(mint)
	}
	log.Printf("TollWallet.AcceptMint: admitted mint %s", mint)
	return nil
}

// NUT #00: `Carol` can send `(x, C)` to `Bob` who then checks that `k*hash_to_curve(x) == C` (**verification**), and if so treats it as a valid spend of a token, adding `x` to the list of spent secrets.
func (w *TollWallet) Receive(token cashu.Token) (uint64, error) {
	mint := token.Mint()

	if hasLockedProofs(token.Proofs()) {
		return 0, ErrLockedToken
	}

	swapToTrusted := false

	w.mintMu.RLock()
	accepted := w.acceptedMints
	w.mintMu.RUnlock()

	if !contains(accepted, mint) {
		if !w.allowAndSwapUntrustedMints {
			err := fmt.Errorf("Token rejected. Token for mint %s is not accepted and wallet does not allow swapping of untrusted mints. Accepted: %v", mint, accepted)
			return 0, err
		}
		swapToTrusted = true
	}

	w.ensureMintRegistered(mint)

	amountAfterSwap, err := w.wallet.Receive(token, swapToTrusted)
	if err != nil {
		// The upstream cashu library does not export a typed error for
		// "token already spent", so we match on the error string at this
		// boundary and wrap it with our own sentinel (ErrTokenAlreadySpent).
		// Callers should use errors.Is(err, ErrTokenAlreadySpent) — no
		// further string matching needed downstream. The patterns cover the
		// phrases mints actually use, and only work at all since the gonuts
		// bump: older versions swallowed the mint's rejection entirely
		// (empty "could not swap proofs: " errors), so this mapping could
		// never fire.
		if isAlreadySpentError(err) {
			return 0, fmt.Errorf("%w: %v", ErrTokenAlreadySpent, err)
		}
		// An unanswered money-moving request is not a failure verdict: the
		// mint may have taken the proofs. Callers must distinguish it from
		// every retryable/refusable class (tollgate #640).
		var ambiguous *client.AmbiguousOutcomeError
		if errors.As(err, &ambiguous) {
			return 0, fmt.Errorf("%w: %v", ErrOutcomeUnknown, err)
		}
		return 0, err
	}

	return amountAfterSwap, nil
}

// NUT #03: The swap operation is the most important component of the Cashu system. A swap operation consists of multiple inputs (`Proofs`) and outputs (`BlindedMessages`). Mints verify and invalidate the inputs and issue new promises (`BlindSignatures`). These are then used by the wallet to generate new `Proofs` (see [NUT-00][00]).
func (w *TollWallet) Send(amount uint64, mintUrl string, includeFees bool) (cashu.Token, error) {
	log.Printf("TollWallet.Send: attempting to send %d sats from mint %s (includeFees=%t)", amount, mintUrl, includeFees)

	proofs, err := w.wallet.Send(amount, mintUrl, includeFees)
	if err != nil {
		log.Printf("TollWallet.Send: wallet.Send failed: %v", err)
		return nil, fmt.Errorf("Failed to send %d to %s: %w", amount, mintUrl, err)
	}

	log.Printf("TollWallet.Send: received %d proofs from wallet.Send", len(proofs))

	// Validate proofs array is not empty
	if len(proofs) == 0 {
		log.Printf("TollWallet.Send: ERROR - received empty proofs array from wallet.Send")
		return nil, fmt.Errorf("wallet.Send returned empty proofs array for %d sats from %s", amount, mintUrl)
	}

	// Log proof details for debugging
	totalProofAmount := uint64(0)
	for i, proof := range proofs {
		totalProofAmount += proof.Amount
		log.Printf("TollWallet.Send: proof[%d]: amount=%d", i, proof.Amount)
	}
	log.Printf("TollWallet.Send: total proof amount=%d (requested=%d)", totalProofAmount, amount)

	token, err := cashu.NewTokenV4(proofs, mintUrl, cashu.Sat, true) // TODO: Support multi unit
	if err != nil {
		log.Printf("TollWallet.Send: NewTokenV4 failed: %v", err)
		return nil, fmt.Errorf("Failed to create token: %w", err)
	}

	log.Printf("TollWallet.Send: successfully created token")
	return token, nil
}

// Drain creates a token containing all available balance for a specific mint
// This is used for draining the wallet and does NOT include fees in the amount
// since we want to extract all available funds without triggering swaps
func (w *TollWallet) Drain(mintUrl string) (cashu.Token, uint64, error) {
	log.Printf("TollWallet.Drain: attempting to drain all funds from mint %s", mintUrl)

	// Get the current balance for this mint
	balance := w.GetBalanceByMint(mintUrl)
	if balance == 0 {
		log.Printf("TollWallet.Drain: no balance to drain from mint %s", mintUrl)
		return nil, 0, fmt.Errorf("no balance available for mint %s", mintUrl)
	}

	log.Printf("TollWallet.Drain: draining %d sats from mint %s (includeFees=false)", balance, mintUrl)

	// Use Send with includeFees=false to avoid trying to add fees to the amount
	// This ensures we only send what's available without triggering insufficient funds errors
	proofs, err := w.wallet.Send(balance, mintUrl, false)
	if err != nil {
		log.Printf("TollWallet.Drain: wallet.Send failed: %v", err)
		return nil, 0, fmt.Errorf("Failed to drain %d from %s: %w", balance, mintUrl, err)
	}

	log.Printf("TollWallet.Drain: received %d proofs from wallet.Send", len(proofs))

	// Validate proofs array is not empty
	if len(proofs) == 0 {
		log.Printf("TollWallet.Drain: ERROR - received empty proofs array from wallet.Send")
		return nil, 0, fmt.Errorf("wallet.Send returned empty proofs array for %d sats from %s", balance, mintUrl)
	}

	// Log proof details for debugging
	totalProofAmount := uint64(0)
	for i, proof := range proofs {
		totalProofAmount += proof.Amount
		log.Printf("TollWallet.Drain: proof[%d]: amount=%d", i, proof.Amount)
	}
	log.Printf("TollWallet.Drain: total proof amount=%d (balance was=%d)", totalProofAmount, balance)

	token, err := cashu.NewTokenV4(proofs, mintUrl, cashu.Sat, true)
	if err != nil {
		log.Printf("TollWallet.Drain: NewTokenV4 failed: %v", err)
		return nil, 0, fmt.Errorf("Failed to create token: %w", err)
	}

	log.Printf("TollWallet.Drain: successfully created drain token with %d sats", totalProofAmount)
	return token, totalProofAmount, nil
}

// SendWithOverpayment sends tokens with overpayment capability using gonuts SendWithOptions
func (w *TollWallet) SendWithOverpayment(amount uint64, mintUrl string, maxOverpaymentPercent uint64, MaxOverpaymentAbsolute uint64) (string, error) {
	// Set up send options with overpayment capability
	options := wallet.SendOptions{
		IncludeFees:            true,
		AllowOverpayment:       true,
		MaxOverpaymentPercent:  uint(maxOverpaymentPercent),
		MaxOverpaymentAbsolute: MaxOverpaymentAbsolute,
	}

	// Use the gonuts SendWithOptions method
	result, err := w.wallet.SendWithOptions(amount, mintUrl, options)
	if err != nil {
		return "", fmt.Errorf("failed to send with overpayment to %s: %w", mintUrl, err)
	}

	// Create token from the proofs
	token, err := cashu.NewTokenV4(result.Proofs, mintUrl, cashu.Sat, true)
	if err != nil {
		return "", fmt.Errorf("failed to create token: %w", err)
	}

	// Encode token to string
	tokenString, err := token.Serialize()
	if err != nil {
		return "", fmt.Errorf("failed to serialize token: %w", err)
	}

	log.Printf("Send successful with %d%% overpayment tolerance: requested=%d, overpayment=%d",
		maxOverpaymentPercent, result.RequestedAmount, result.Overpayment)

	return tokenString, nil
}

// NUT #04: To request a mint quote, the wallet of `Alice` makes a `POST /v1/mint/quote/{method}` request where `method` is the payment method requested (e.g., `bolt11`, `bolt12`, etc.). `method` **MUST** match `[a-z0-9_-]+`.
func (w *TollWallet) RequestMintQuote(amount uint64, mintURL string) (*nut04.PostMintQuoteBolt11Response, error) {
	w.ensureMintRegistered(mintURL)
	return w.wallet.RequestMint(amount, mintURL)
}

// NUT #04: To check the current accounting data of a mint quote, the wallet makes a `GET /v1/mint/quote/{method}/{quote_id}`.
func (w *TollWallet) GetMintQuoteState(quoteID string) (*nut04.PostMintQuoteBolt11Response, error) {
	if w.wallet == nil {
		return nil, ErrWalletNotInitialized
	}
	return w.wallet.MintQuoteState(quoteID)
}

// NUT #04: After requesting a mint quote and paying the request, the wallet proceeds with minting new tokens by calling the `POST /v1/mint/{method}` endpoint.
func (w *TollWallet) MintQuoteTokens(quoteID string) (uint64, error) {
	return w.wallet.MintTokens(quoteID)
}

func ParseToken(token string) (cashu.Token, error) {
	return cashu.DecodeToken(token)
}

// MintURLMatches reports whether two mint URLs identify the same logical
// mint. Comparison is canonical equality via normalizeMintURL, so registry
// keys and match results can never disagree (issue #375). Unparseable
// inputs fall back to trimmed string comparison.
func MintURLMatches(a, b string) bool {
	return normalizeMintURL(a) == normalizeMintURL(b)
}

// NormalizeMintURL returns the canonical form of a mint URL: the identity this
// wallet registers, keys its mint map by, and compares with (normalizeMintURL
// and MintURLMatches are the same function's two other faces). Any mint URL
// arriving from outside the module — a client, a config file, a wire message —
// must pass through here before it is used as a lookup key. The wallet keys a
// registered mint in canonical form ("<url>/"), so a verbatim pass-through of a
// spelling that differs only in its trailing slash missed the map entirely and
// answered "mint does not exist": that is how the captive portal's Lightning
// lane stopped selling time on a default install, whose accepted_mints[].url is
// written without the slash.
func NormalizeMintURL(raw string) string {
	return normalizeMintURL(raw)
}

// isAlreadySpentError reports whether err is a mint rejection for reusing
// spent secrets. Mint families phrase it differently — Nutshell-style
// "Token already spent", CDK-style "inputs have already been spent" — and
// the match is case-insensitive on purpose. The empty errors older gonuts
// versions produced (swallowed rejections) deliberately do NOT match.
func isAlreadySpentError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already been spent") ||
		strings.Contains(msg, "already spent")
}

func hasLockedProofs(proofs cashu.Proofs) bool {
	for _, proof := range proofs {
		secret, err := nut10.DeserializeSecret(proof.Secret)
		if err == nil && secret.Kind != nut10.AnyoneCanSpend {
			return true
		}
	}
	return false
}

func contains(slice []string, str string) bool {
	for _, item := range slice {
		if MintURLMatches(item, str) {
			return true
		}
	}
	return false
}

// GetBalance returns the current balance of the wallet
func (w *TollWallet) GetBalance() uint64 {
	balance := w.wallet.GetBalance()

	return balance
}

// GetBalanceByMint returns the balance of a specific mint in the wallet.
// The lookup tolerates historical non-canonical aliases already persisted
// in wallet DBs (e.g. a trailing-slash variant), matching by logical mint
// identity rather than exact string key.
func (w *TollWallet) GetBalanceByMint(mintUrl string) uint64 {
	balanceByMints := w.wallet.GetBalanceByMints()

	if balance, exists := balanceByMints[mintUrl]; exists {
		return balance
	}
	for url, balance := range balanceByMints {
		if MintURLMatches(url, mintUrl) {
			return balance
		}
	}
	return 0
}

// GetAllMintBalances returns a map of all logical mints and their balances
// in the wallet. Wallet DBs created before URL canonicalization can hold
// several URL aliases for one physical mint, each reporting the same
// keyset-backed balance. This view merges such alias groups into a single
// entry (representative: lexicographically smallest alias; balance: the
// group's maximum view) so callers — notably the wallet-drain loop — can
// never observe a phantom duplicate balance for one mint (issue #375).
// Read-side only: the underlying wallet DB is never rewritten.
func (w *TollWallet) GetAllMintBalances() map[string]uint64 {
	balanceByMints := w.wallet.GetBalanceByMints()

	type aliasGroup struct {
		representative string
		balance        uint64
	}
	groups := make(map[string]*aliasGroup, len(balanceByMints))
	for alias, balance := range balanceByMints {
		canonical := normalizeMintURL(alias)
		group, merged := groups[canonical]
		if !merged {
			groups[canonical] = &aliasGroup{representative: alias, balance: balance}
			continue
		}
		if alias < group.representative {
			group.representative = alias
		}
		if balance > group.balance {
			group.balance = balance
		}
	}

	balances := make(map[string]uint64, len(groups))
	for _, group := range groups {
		balances[group.representative] = group.balance
	}
	return balances
}

// NUT #05: To request a melt quote, the wallet of `Alice` makes a `POST /v1/melt/quote/{method}` request where `method` is the payment method requested (e.g., `bolt11`, `bolt12`, etc.). `method` **MUST** match `[a-z0-9_-]+`.

// MeltToLightning melts a token to a lightning invoice using LNURL
// It attempts to melt for the target amount, reducing by 5% each time if fees are too high
func (w *TollWallet) MeltToLightning(mintUrl string, targetAmount uint64, maxCost uint64, lnurl string) error {
	log.Printf("Attempting to melt %d sats to LNURL %s with max %d sats", targetAmount, lnurl, maxCost)

	// Start with the aimed payment amount
	currentAmount := targetAmount
	// Retry the melt up to 5 times.
	maxAttempts := 5
	attempts := 0

	var meltError error

	// Try to melt with reducing amounts if needed
	for attempts < maxAttempts {
		log.Printf("Attempt %d: Trying to melt %d sats", attempts+1, currentAmount)

		// Get a Lightning invoice from the LNURL
		invoice, err := lightning.GetInvoiceFromLightningAddress(lnurl, currentAmount)
		if err != nil {
			log.Printf("Error getting invoice: %v", err)
			meltError = err
			attempts++
			continue
		}

		// Try to pay the invoice using the wallet
		meltQuote, meltQuoteErr := w.wallet.RequestMeltQuote(invoice, mintUrl)

		if meltQuoteErr != nil {
			log.Printf("Error requesting melt quote for %s: %v", mintUrl, meltQuoteErr)
			meltError = meltQuoteErr
			attempts++
			continue
		}

		if meltQuote.Amount > maxCost {
			log.Printf("Melting %d to %s costs too much, reducing by 5%%", targetAmount, lnurl)
			meltError = fmt.Errorf("melt cost exceeds maximum allowed: %d > %d", meltQuote.Amount, maxCost)
			currentAmount = currentAmount - (currentAmount * 5 / 100) // Reduce by 5%
			attempts++
			continue
		}

		meltResult, meltErr := w.wallet.Melt(meltQuote.Quote)

		if meltErr != nil {
			log.Printf("Error melting quote %s for %s: %v", meltQuote.Quote, mintUrl, meltErr)
			meltError = meltErr
			attempts++
			continue
		}

		log.Printf("meltResult: %s", meltResult.State)
		log.Printf("Successfully melted %d sats with %d sats in fees", currentAmount, meltResult.FeeReserve)
		return nil

	}

	// If we get here, all attempts failed
	return fmt.Errorf("failed to melt after %d attempts: %w", attempts, meltError)
}

// mapNut05State converts a gonuts NUT-05 melt state string to the port's
// MintQuoteState representation.
func mapNut05State(state string) MintQuoteState {
	switch strings.ToUpper(state) {
	case "UNPAID":
		return StateUnpaid
	case "PENDING":
		return StatePending
	case "PAID":
		return StatePaid
	default:
		return StateUnknown
	}
}

// RequestMeltQuote asks the mint for a NUT-05 melt quote for a bolt11 invoice.
// It is the single-step primitive used by guarded closing-mint migration: the
// caller checks the fee reserve and persists the quote before calling Melt, and
// reconciles ambiguous outcomes with CheckMeltQuoteState instead of retrying.
func (w *TollWallet) RequestMeltQuote(invoice, mintURL string) (*MeltQuote, error) {
	normalized := normalizeMintURL(mintURL)
	w.ensureMintRegistered(normalized)
	resp, err := w.wallet.RequestMeltQuote(invoice, normalized)
	if err != nil {
		return nil, err
	}
	return &MeltQuote{
		QuoteID:    resp.Quote,
		Amount:     resp.Amount,
		FeeReserve: resp.FeeReserve,
		State:      mapNut05State(resp.State.String()),
		Expiry:     resp.Expiry,
	}, nil
}

// CheckMeltQuoteState queries the mint (NUT-05) for a previously persisted
// melt quote so an ambiguous or interrupted melt can be reconciled without
// sending a second melt request.
func (w *TollWallet) CheckMeltQuoteState(quoteID string) (*MeltQuote, error) {
	resp, err := w.wallet.CheckMeltQuoteState(quoteID)
	if err != nil {
		return nil, err
	}
	return &MeltQuote{
		QuoteID:    resp.Quote,
		Amount:     resp.Amount,
		FeeReserve: resp.FeeReserve,
		State:      mapNut05State(resp.State.String()),
		Expiry:     resp.Expiry,
	}, nil
}

// Melt executes a persisted melt quote. Callers must have persisted the quote
// intent before invoking it and must reconcile errors via CheckMeltQuoteState;
// the underlying wallet keeps input proofs pending on ambiguous failures.
func (w *TollWallet) Melt(quoteID string) (*MeltResult, error) {
	resp, err := w.wallet.Melt(quoteID)
	if err != nil {
		return nil, err
	}
	return &MeltResult{
		QuoteID:  resp.Quote,
		Paid:     strings.EqualFold(resp.State.String(), "PAID"),
		Preimage: resp.Preimage,
	}, nil
}

// CheckTokenSpent implements WalletPort: NUT-07 checkstate over every proof
// secret of the token, against the token's own mint. See the interface
// contract for the exact (any-spent ⇒ spent; all-unspent ⇒ unspent; pending
// or unreachable ⇒ error) semantics.
func (w *TollWallet) CheckTokenSpent(token cashu.Token) (bool, error) {
	if token == nil {
		return false, errors.New("CheckTokenSpent: nil token")
	}
	proofs := token.Proofs()
	if len(proofs) == 0 {
		return false, errors.New("CheckTokenSpent: token carries no proofs")
	}
	mintURL := token.Mint()

	ys := make([]string, 0, len(proofs))
	for _, p := range proofs {
		Y, err := crypto.HashToCurve([]byte(p.Secret))
		if err != nil {
			return false, fmt.Errorf("CheckTokenSpent: hash-to-curve of a proof secret: %w", err)
		}
		ys = append(ys, hex.EncodeToString(Y.SerializeCompressed()))
	}

	resp, err := client.PostCheckProofState(mintURL, nut07.PostCheckStateRequest{Ys: ys})
	if err != nil {
		return false, fmt.Errorf("CheckTokenSpent: %w", err)
	}

	anySpent := false
	// NUT-07 says states MUST match the request order — and more basically,
	// every answer must be ABOUT a Y we asked. Correlating by value (not
	// just counting, as before) means a mint answering for other Ys, or
	// answering the same Y twice to pad a short reply, is rejected instead
	// of silently deciding a pending intent (#834: the abandoned-vs-owed
	// reconciliation trusts this evidence).
	requested := make(map[string]bool, len(ys))
	for _, y := range ys {
		requested[y] = true
	}
	answered := make(map[string]bool, len(ys))
	for _, st := range resp.States {
		if !requested[st.Y] {
			return false, fmt.Errorf("CheckTokenSpent: mint answered for Y=%s, which was not asked about", st.Y)
		}
		if answered[st.Y] {
			return false, fmt.Errorf("CheckTokenSpent: mint answered twice for Y=%s", st.Y)
		}
		answered[st.Y] = true
		switch st.State {
		case nut07.Spent:
			anySpent = true
		case nut07.Unspent:
		case nut07.Pending:
			// The mint itself reports the state as not yet determined — that
			// is an ambiguous answer, not an unspent one.
			return false, fmt.Errorf("CheckTokenSpent: mint reports Y=%s PENDING — outcome undetermined", st.Y)
		default:
			return false, fmt.Errorf("CheckTokenSpent: mint reports unknown state %v for Y=%s", st.State, st.Y)
		}
	}
	if len(answered) < len(ys) {
		// The mint answered fewer distinct Ys than proofs were asked about.
		return false, fmt.Errorf("CheckTokenSpent: mint answered %d of %d proof states", len(answered), len(ys))
	}
	return anySpent, nil
}
