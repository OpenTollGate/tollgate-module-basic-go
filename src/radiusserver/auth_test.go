package radiusserver

import (
	"crypto/md5"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

var testSecret = []byte("nas-shared-secret")

var testRequestAuth = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

const testStationID = "AA-BB-CC-DD-EE-FF"

var fixedNow = time.Unix(1_700_000_000, 0)

type mockRedeemer struct {
	amount uint64
	err    error
	calls  int
}

func (m *mockRedeemer) Receive(token string) (uint64, error) {
	m.calls++
	if m.err != nil {
		return 0, m.err
	}
	return m.amount, nil
}

type mockGranter struct {
	result GrantResult
	err    error
	calls  int
	got    GrantRequest
}

func (m *mockGranter) GrantRadiusCredit(req GrantRequest) (GrantResult, error) {
	m.calls++
	m.got = req
	if m.err != nil {
		return GrantResult{}, m.err
	}
	return m.result, nil
}

func newTestAuthenticator() (*Authenticator, *mockRedeemer, *mockGranter) {
	redeemer := &mockRedeemer{amount: 8}
	granter := &mockGranter{result: GrantResult{
		Metric:          "milliseconds",
		PaidThroughUnix: fixedNow.Add(10 * time.Minute).Unix(),
	}}
	return &Authenticator{
		Redeemer: redeemer,
		Granter:  granter,
		Mints:    mustTestPolicy(nil),
		Now:      func() time.Time { return fixedNow },
		Fingerprint: func(token string) string {
			return "fingerprint"
		},
	}, redeemer, granter
}

func mustTestPolicy(t *testing.T) *MintPolicy {
	if t != nil {
		t.Helper()
	}
	p, err := NewMintPolicy("")
	if err != nil {
		panic(err)
	}
	return p
}

// testCredentialToken is a valid token from the default-allowed test mint.
func testCredentialToken(t *testing.T) string {
	t.Helper()
	return buildTestToken(t, referenceMint, "sat", "", []testProof{
		{amount: 8, secret: strings.Repeat("s", 32)},
	})
}

// buildAccessRequest assembles a PAP request the way a NAS would, hiding the
// password with the request authenticator.
func buildAccessRequest(t *testing.T, username, password, stationID string) *Packet {
	t.Helper()
	hidden, err := HideUserPassword(testSecret, testRequestAuth, []byte(password))
	if err != nil {
		t.Fatalf("HideUserPassword: %v", err)
	}
	req := &Packet{Code: CodeAccessRequest, Identifier: 9, Authenticator: testRequestAuth}
	req.SetAttribute(AttrUserPassword, hidden)
	if username != "" {
		req.SetString(AttrUserName, username)
	}
	if stationID != "" {
		req.SetString(AttrCallingStationID, stationID)
	}
	return req
}

func TestAcceptTimeMeteredSession(t *testing.T) {
	a, redeemer, granter := newTestAuthenticator()
	token := testCredentialToken(t)
	req := buildAccessRequest(t, "any-user", token, testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if resp.Code != CodeAccessAccept || resp.Identifier != req.Identifier {
		t.Fatalf("response = code %d id %d", resp.Code, resp.Identifier)
	}
	if v, ok := resp.Uint32Attribute(AttrSessionTimeout); !ok || v != 600 {
		t.Fatalf("Session-Timeout = %d (ok=%v), want 600", v, ok)
	}
	if _, ok := resp.Attribute(AttrReplyMessage); ok {
		t.Fatal("Accept should not carry a failure Reply-Message")
	}
	if redeemer.calls != 1 || granter.calls != 1 {
		t.Fatalf("redeemer/granter calls = %d/%d, want 1/1", redeemer.calls, granter.calls)
	}
	// The grant seam gets the normalized MAC, the redeemed amount and the
	// token's own mint and unit — never the token itself.
	want := GrantRequest{
		MAC:       "aa:bb:cc:dd:ee:ff",
		MintURL:   referenceMint,
		Unit:      "sat",
		Amount:    8,
		Reference: "fingerprint",
	}
	if granter.got != want {
		t.Fatalf("grant request = %+v, want %+v", granter.got, want)
	}
	verifyResponseSignature(t, resp, req, testSecret)
}

// verifyResponseSignature recomputes RFC 2865 §3's Response Authenticator
// independently of the code under test.
func verifyResponseSignature(t *testing.T, resp, req *Packet, secret []byte) {
	t.Helper()
	raw, err := resp.Encode()
	if err != nil {
		t.Fatalf("Encode response: %v", err)
	}
	want := md5.Sum(appendSeries(raw[:4], req.Authenticator[:], raw[HeaderLen:], secret))
	if resp.Authenticator != want {
		t.Fatal("Response Authenticator is not valid for the NAS secret")
	}
}

func TestAcceptBytesMetricOmitsSessionTimeout(t *testing.T) {
	a, _, granter := newTestAuthenticator()
	granter.result = GrantResult{Metric: "bytes"}
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if resp.Code != CodeAccessAccept {
		t.Fatalf("code = %d, want Access-Accept", resp.Code)
	}
	if _, ok := resp.Attribute(AttrSessionTimeout); ok {
		t.Fatal("byte-metered session must not advertise a time horizon")
	}
}

func TestSessionTimeoutClampedAtZero(t *testing.T) {
	a, _, granter := newTestAuthenticator()
	granter.result.PaidThroughUnix = fixedNow.Add(-time.Minute).Unix()
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if v, ok := resp.Uint32Attribute(AttrSessionTimeout); !ok || v != 0 {
		t.Fatalf("Session-Timeout = %d (ok=%v), want 0 for an expired horizon", v, ok)
	}
}

func TestSessionTimeoutUsesWallClockWhenNowIsNil(t *testing.T) {
	a, _, granter := newTestAuthenticator()
	a.Now = nil
	granter.result.PaidThroughUnix = time.Now().Add(time.Hour).Unix()
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	v, ok := resp.Uint32Attribute(AttrSessionTimeout)
	if !ok || v < 3590 || v > 3600 {
		t.Fatalf("Session-Timeout = %d (ok=%v), want about 3600", v, ok)
	}
}

func TestTokenInUsernameIsAccepted(t *testing.T) {
	a, _, _ := newTestAuthenticator()
	req := buildAccessRequest(t, testCredentialToken(t), "not-a-token", testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if resp.Code != CodeAccessAccept {
		t.Fatalf("code = %d, want Access-Accept for a token in User-Name", resp.Code)
	}
}

func TestSplitTokenIsReassembled(t *testing.T) {
	a, _, granter := newTestAuthenticator()
	// A long secret makes the token too big for one attribute while keeping
	// the mint inside the allowlist.
	token := buildTestToken(t, referenceMint, "sat", "", []testProof{
		{amount: 8, secret: strings.Repeat("s", 300)},
	})
	if FitsAttribute(token) {
		t.Fatal("fixture must be too long for a single attribute")
	}
	head, tail, err := SplitToken(token)
	if err != nil {
		t.Fatalf("SplitToken: %v", err)
	}
	req := buildAccessRequest(t, tail, head, testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if resp.Code != CodeAccessAccept || granter.got.Amount != 8 {
		t.Fatalf("split token was not redeemed: code=%d grant=%+v", resp.Code, granter.got)
	}
}

func TestReplayAndRedemptionFailuresReject(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
	}{
		{"replayed token", ErrTokenSpent},
		{"transient redemption failure", errors.New("mint unreachable")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, redeemer, granter := newTestAuthenticator()
			redeemer.err = tt.err
			req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

			resp, err := a.HandleAccessRequest(req, testSecret)
			if err != nil {
				t.Fatalf("HandleAccessRequest: %v", err)
			}
			if resp.Code != CodeAccessReject {
				t.Fatalf("code = %d, want Access-Reject", resp.Code)
			}
			if granter.calls != 0 {
				t.Fatal("a refused redemption must not reach the grant seam")
			}
			if _, ok := resp.Attribute(AttrSessionTimeout); ok {
				t.Fatal("Reject must not carry Session-Timeout")
			}
			if msg, ok := resp.StringAttribute(AttrReplyMessage); !ok || msg == "" {
				t.Fatal("Reject should carry a static Reply-Message")
			}
			verifyResponseSignature(t, resp, req, testSecret)
		})
	}
}

// TestGrantFailureAfterRedemptionRejects is the lost-payment guard: the token
// is spent, so an Accept would be a lie about a session that does not exist.
func TestGrantFailureAfterRedemptionRejects(t *testing.T) {
	a, redeemer, granter := newTestAuthenticator()
	granter.err = errors.New("valve unavailable")
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if resp.Code != CodeAccessReject {
		t.Fatalf("code = %d, want Access-Reject after a failed grant", resp.Code)
	}
	if redeemer.calls != 1 || granter.calls != 1 {
		t.Fatalf("redeemer/granter calls = %d/%d; the redemption did happen", redeemer.calls, granter.calls)
	}
}

func TestZeroAmountRedemptionRejects(t *testing.T) {
	a, redeemer, granter := newTestAuthenticator()
	redeemer.amount = 0
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

	resp, err := a.HandleAccessRequest(req, testSecret)
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if resp.Code != CodeAccessReject || granter.calls != 0 {
		t.Fatalf("zero-value redemption: code=%d grants=%d", resp.Code, granter.calls)
	}
}

func TestNilFingerprintRecordsNoReference(t *testing.T) {
	a, _, granter := newTestAuthenticator()
	a.Fingerprint = nil
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

	if _, err := a.HandleAccessRequest(req, testSecret); err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if granter.got.Reference != "" {
		t.Fatalf("reference = %q, want empty with no fingerprint wired", granter.got.Reference)
	}
}

func TestMalformedRequestsReject(t *testing.T) {
	foreignMintToken := buildTestToken(t, "https://mint.example.com", "sat", "", []testProof{
		{amount: 8, secret: "s"},
	})
	for _, tt := range []struct {
		name      string
		mutate    func(req *Packet)
		username  string
		password  string
		stationID string
	}{
		{name: "missing User-Password", mutate: func(req *Packet) { req.Attributes = nil }},
		{name: "undecodable User-Password", mutate: func(req *Packet) {
			req.SetAttribute(AttrUserPassword, []byte{1, 2, 3})
		}},
		{name: "missing Calling-Station-Id", password: "placeholder"},
		{name: "invalid Calling-Station-Id", password: "placeholder", stationID: "../../etc"},
		{name: "no token in either field", username: "user", password: "hunter2", stationID: testStationID},
		{name: "undecodable token", password: TokenV4Prefix + "AAAA", stationID: testStationID},
		{name: "mint outside the allowlist", password: foreignMintToken, stationID: testStationID},
		{name: "split with a bad tail", username: "not base 64!", password: TokenV4Prefix + strings.Repeat("a", TokenSplitLen-len(TokenV4Prefix)), stationID: testStationID},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, redeemer, granter := newTestAuthenticator()
			password := tt.password
			if password == "" || password == "placeholder" {
				password = testCredentialToken(t)
			}
			req := buildAccessRequest(t, tt.username, password, tt.stationID)
			if tt.mutate != nil {
				tt.mutate(req)
			}

			resp, err := a.HandleAccessRequest(req, testSecret)
			if err != nil {
				t.Fatalf("HandleAccessRequest: %v", err)
			}
			if resp.Code != CodeAccessReject {
				t.Fatalf("code = %d, want Access-Reject", resp.Code)
			}
			if granter.calls != 0 {
				t.Fatal("a malformed request reached the grant seam")
			}
			if tt.name != "mint outside the allowlist" && redeemer.calls != 0 {
				t.Fatal("a malformed request reached the wallet")
			}
		})
	}
}

func TestWrongSecretCannotRevealCredential(t *testing.T) {
	a, redeemer, _ := newTestAuthenticator()
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)

	resp, err := a.HandleAccessRequest(req, []byte("the-wrong-secret"))
	if err != nil {
		t.Fatalf("HandleAccessRequest: %v", err)
	}
	if resp.Code != CodeAccessReject {
		t.Fatalf("code = %d, want Access-Reject with the wrong secret", resp.Code)
	}
	if redeemer.calls != 0 {
		t.Fatal("a request hidden under the wrong secret was redeemed")
	}
}

func TestServerMisconfigurationIsAnError(t *testing.T) {
	a, _, _ := newTestAuthenticator()
	if _, err := a.HandleAccessRequest(nil, testSecret); err == nil {
		t.Fatal("nil request did not error")
	}
	nonRequest := &Packet{Code: CodeAccountingRequest}
	if _, err := a.HandleAccessRequest(nonRequest, testSecret); err == nil {
		t.Fatal("non-Access-Request did not error")
	}
	a.Redeemer = nil
	req := buildAccessRequest(t, "", testCredentialToken(t), testStationID)
	if _, err := a.HandleAccessRequest(req, testSecret); err == nil {
		t.Fatal("nil redeemer did not error")
	}
	a, _, _ = newTestAuthenticator()
	a.Granter = nil
	if _, err := a.HandleAccessRequest(req, testSecret); err == nil {
		t.Fatal("nil granter did not error")
	}
}

func TestRespondSignErrorPropagates(t *testing.T) {
	a, _, _ := newTestAuthenticator()
	req := &Packet{Code: CodeAccessRequest, Identifier: 1, Authenticator: testRequestAuth}
	// An over-long Reply-Message makes the response unencodable, which is the
	// only way signing can fail; the error must not become an empty reply.
	if _, err := a.respond(req, CodeAccessReject, testSecret, strings.Repeat("x", MaxAttributeLen+1), nil); err == nil {
		t.Fatal("respond did not propagate the signing error")
	}
}

func TestExtractToken(t *testing.T) {
	token := testCredentialToken(t)
	if got, err := ExtractToken("", token); err != nil || got != token {
		t.Fatalf("password token: %v", err)
	}
	if got, err := ExtractToken(token, "other"); err != nil || got != token {
		t.Fatalf("username token wins: %v", err)
	}
	if _, err := ExtractToken("user", "password"); err == nil {
		t.Fatal("no token did not error")
	}
	// A 200-octet password without the V4 prefix is not a split head.
	if _, err := ExtractToken("tail", strings.Repeat("a", TokenSplitLen)); err == nil {
		t.Fatal("a prefixless 200-octet password was treated as a split")
	}
}

func TestNormalizeMAC(t *testing.T) {
	for _, valid := range []string{
		"AA-BB-CC-DD-EE-FF", "aa:bb:cc:dd:ee:ff", "AABBCCDDEEFF", "aabb.ccdd.eeff",
	} {
		got, ok := NormalizeMAC(valid)
		if !ok || got != "aa:bb:cc:dd:ee:ff" {
			t.Fatalf("NormalizeMAC(%q) = %q, %v", valid, got, ok)
		}
	}
	for _, invalid := range []string{
		"", "aa:bb:cc:dd:ee", "aa:bb:cc:dd:ee:ff:00", "../../etc/passwd",
		"aa bb cc dd ee ff", "zz:bb:cc:dd:ee:ff", "aa:bb:cc:dd:ee:ff\n",
	} {
		if _, ok := NormalizeMAC(invalid); ok {
			t.Fatalf("NormalizeMAC(%q) accepted an invalid station id", invalid)
		}
	}
}

func TestMintPolicyConstruction(t *testing.T) {
	p, err := NewMintPolicy("")
	if err != nil {
		t.Fatalf("default policy: %v", err)
	}
	for _, allowed := range []string{
		"https://testnut.cashu.exchange", "https://testnut.cashu.space/",
	} {
		if !p.Allow(allowed) {
			t.Fatalf("default policy refused the test mint %q", allowed)
		}
	}
	if p.Allow("https://mint.example.com/") {
		t.Fatal("default policy accepted a non-test mint")
	}

	custom, err := NewMintPolicy(`^https://ci\.mint\.example\.net$`)
	if err != nil {
		t.Fatalf("custom policy: %v", err)
	}
	if !custom.Allow("https://ci.mint.example.net") {
		t.Fatal("custom policy refused its own mint")
	}

	if _, err := NewMintPolicy("("); err == nil {
		t.Fatal("an invalid regex did not error")
	}
	for _, widened := range []string{".*", `^https://`, `test|.*`} {
		if _, err := NewMintPolicy(widened); err == nil {
			t.Fatalf("pattern %q widened redemption beyond test mints and was accepted", widened)
		}
	}
}

func TestMintPolicyAllowFailsClosed(t *testing.T) {
	var nilPolicy *MintPolicy
	if nilPolicy.Allow(referenceMint) {
		t.Fatal("nil policy allowed a mint")
	}
	if (&MintPolicy{}).Allow(referenceMint) {
		t.Fatal("policy without a pattern allowed a mint")
	}

	// Built directly (not via NewMintPolicy) so the SSRF host checks can be
	// exercised on URLs the constructor's widening guard would refuse.
	p := &MintPolicy{pattern: regexp.MustCompile(`^https?://`)}
	for _, refused := range []string{
		"://not-a-url",
		"ftp://testnut.cashu.exchange",
		"https://",
		"https://127.0.0.1:3338/",
		"https://10.1.2.3/",
		"https://192.168.1.1/",
		"https://169.254.0.1/",
		"https://0.0.0.0/",
		"https://[fe80::1]/",
		"https://[ff02::1]/",
		"https://localhost:3338/",
		"https://localhost./",
		"https://wallet.localhost/",
		"https://mint.local/",
		"https://mint.internal/",
	} {
		if p.Allow(refused) {
			t.Fatalf("Allow(%q) = true, want refusal", refused)
		}
	}
	if !p.Allow("https://8.8.8.8/") {
		t.Fatal("a public address literal was refused")
	}
	if !p.Allow(referenceMint) {
		t.Fatal("the test mint was refused by a permissive pattern")
	}
}
