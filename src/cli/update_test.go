package cli

// The `version` command's update block is the only place an operator or the
// admin board learns whether this router is behind its release channel. Every
// assertion here exists because the failure it prevents is silent and
// long-lived:
//
//   - a failed check rendered as "up to date" would tell every operator, on
//     every router, that nothing needs attention while the source is
//     unreadable — the worst possible outcome for this feature;
//   - an unorderable version pair (a branch build, the dev sentinel) rendered
//     as "up to date" is the same lie with a different cause;
//   - a default path that fetches live would send every monitoring poll to
//     GitHub and rate-limit a fleet behind one NAT.
//
// None of these need a router: the provider seam is an interface, so a fake
// records exactly which method the command called.

import (
	"encoding/json"
	"strings"
	"testing"
)

// fakeUpdateProvider records which method the CLI asked for, so a test can
// prove the cached path did not go to the network.
type fakeUpdateProvider struct {
	status   UpdateStatus
	checked  UpdateStatus
	statusN  int
	checkedN int
}

func (f *fakeUpdateProvider) UpdateStatus() UpdateStatus {
	f.statusN++
	return f.status
}

func (f *fakeUpdateProvider) CheckForUpdate() UpdateStatus {
	f.checkedN++
	return f.checked
}

// The rendering rules are the point of updateSummary, so each rule gets its
// own case. The two UNKNOWN cases are the ones that must never degrade into
// "up to date".
func TestUpdateSummaryRenderingRules(t *testing.T) {
	cases := []struct {
		name       string
		status     UpdateStatus
		provider   bool
		wantParts  []string
		wantAbsent []string
	}{
		{
			name:       "no provider at all says so instead of up to date",
			status:     UpdateStatus{},
			provider:   false,
			wantParts:  []string{"unavailable"},
			wantAbsent: []string{"up to date"},
		},
		{
			name: "a failed check is UNKNOWN, never up to date",
			status: UpdateStatus{
				Current: "v0.6.0-rc4", Channel: "stable", CheckedAt: "2026-12-10T10:00:00Z",
				Error: "release source unreachable: dial tcp: no route to host",
			},
			provider:   true,
			wantParts:  []string{"UNKNOWN", "release source unreachable", "channel stable"},
			wantAbsent: []string{"up to date", "update available"},
		},
		{
			name:       "never checked says not run yet",
			status:     UpdateStatus{Channel: "alpha"},
			provider:   true,
			wantParts:  []string{"not run yet", "channel alpha", "tollgate version --check"},
			wantAbsent: []string{"up to date", "update available"},
		},
		{
			name: "an unorderable installed version is UNKNOWN, never up to date",
			status: UpdateStatus{
				Current: "main.1234.abcd123", Latest: "v0.6.0", Comparable: false,
				Channel: "stable", CheckedAt: "2026-12-10T10:00:00Z",
			},
			provider:   true,
			wantParts:  []string{"UNKNOWN", "not a release marker", "main.1234.abcd123"},
			wantAbsent: []string{"up to date", "update available"},
		},
		{
			name: "an update available names both versions",
			status: UpdateStatus{
				Current: "v0.6.0-rc4", Latest: "v0.6.0", UpdateAvailable: true, Comparable: true,
				Channel: "stable", CheckedAt: "2026-12-10T10:00:00Z",
			},
			provider:   true,
			wantParts:  []string{"update available", "v0.6.0-rc4", "v0.6.0", "channel stable"},
			wantAbsent: []string{"up to date"},
		},
		{
			name: "up to date is the only case that may say so",
			status: UpdateStatus{
				Current: "v0.6.0", Latest: "v0.6.0", UpdateAvailable: false, Comparable: true,
				Channel: "stable", CheckedAt: "2026-12-10T10:00:00Z",
			},
			provider:   true,
			wantParts:  []string{"up to date", "v0.6.0", "channel stable"},
			wantAbsent: []string{"UNKNOWN", "update available"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := updateSummary(tc.status, tc.provider)
			for _, want := range tc.wantParts {
				if !strings.Contains(got, want) {
					t.Errorf("summary %q does not mention %q", got, want)
				}
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(got, absent) {
					t.Errorf("summary %q must not contain %q", got, absent)
				}
			}
		})
	}
}

// A blank channel must render as the default the router actually uses, not as
// an empty string that reads like "no channel configured".
func TestUpdateSummaryDefaultsBlankChannelToStable(t *testing.T) {
	got := updateSummary(UpdateStatus{Current: "v0.6.0", Latest: "v0.6.0", Comparable: true}, true)
	if !strings.Contains(got, "channel stable") {
		t.Fatalf("summary %q must name the effective channel, got no \"channel stable\"", got)
	}
}

// The cached path must not fetch. This is the assertion that keeps a fleet of
// routers from rate-limiting itself: `tollgate version` is polled by
// monitoring, and a live fetch on every poll is exactly what the 60
// requests/hour JSON API limit punishes.
func TestCachedUpdateStatusDefaultDoesNotFetch(t *testing.T) {
	p := &fakeUpdateProvider{status: UpdateStatus{Current: "v0.6.0", Latest: "v0.6.0", Comparable: true}}
	s := &CLIServer{updateProvider: p}

	got, present := s.cachedUpdateStatus(false)
	if !present {
		t.Fatal("a wired provider must report as present")
	}
	if p.statusN != 1 || p.checkedN != 0 {
		t.Fatalf("cached path called UpdateStatus %d times and CheckForUpdate %d times; it must only read the cache", p.statusN, p.checkedN)
	}
	if got.Latest != "v0.6.0" {
		t.Fatalf("cached status = %+v, want the provider's cached value", got)
	}
}

// The forced path must ask the provider for a live check.
func TestCachedUpdateStatusForcedDoesFetch(t *testing.T) {
	p := &fakeUpdateProvider{checked: UpdateStatus{Current: "v0.6.0-rc4", Latest: "v0.6.0", UpdateAvailable: true, Comparable: true}}
	s := &CLIServer{updateProvider: p}

	got, present := s.cachedUpdateStatus(true)
	if !present {
		t.Fatal("a wired provider must report as present")
	}
	if p.checkedN != 1 || p.statusN != 0 {
		t.Fatalf("forced path called CheckForUpdate %d times and UpdateStatus %d times; it must force one live check", p.checkedN, p.statusN)
	}
	if !got.UpdateAvailable {
		t.Fatalf("forced status = %+v, want the live answer", got)
	}
}

// No provider must be reported as absent rather than as an empty "up to date"
// answer, so the renderer can say the check is unavailable.
func TestCachedUpdateStatusWithoutProviderIsAbsent(t *testing.T) {
	s := &CLIServer{}
	if _, present := s.cachedUpdateStatus(false); present {
		t.Fatal("without a provider the status must report as absent")
	}
	if _, present := s.cachedUpdateStatus(true); present {
		t.Fatal("without a provider a forced check must also report as absent")
	}
}

// The setter is the only way the daemon hands the checker to the CLI server, so
// it must actually take effect on the instance it is called on.
func TestSetUpdateStatusProviderWiresTheServer(t *testing.T) {
	s := &CLIServer{}
	if _, present := s.cachedUpdateStatus(false); present {
		t.Fatal("precondition: a fresh server has no provider")
	}

	p := &fakeUpdateProvider{status: UpdateStatus{Current: "v0.6.0", Latest: "v0.6.1", Comparable: true}}
	s.SetUpdateStatusProvider(p)
	if s.updateProvider != p {
		t.Fatal("SetUpdateStatusProvider did not store the provider")
	}
	got, present := s.cachedUpdateStatus(false)
	if !present {
		t.Fatal("after wiring, the status must report as present")
	}
	if got.Latest != "v0.6.1" {
		t.Fatalf("wired status = %+v, want the provider's cached answer", got)
	}
}

// `version` keeps its flat build fields and gains exactly one nested block.
// The rpcd bridge reads the flat keys, so losing them would break the existing
// contract test's consumers.
func TestHandleVersionCommandKeepsBuildFieldsAndAddsUpdateBlock(t *testing.T) {
	s := &CLIServer{updateProvider: &fakeUpdateProvider{
		status: UpdateStatus{Current: "v0.6.0-rc4", Latest: "v0.6.0", UpdateAvailable: true, Comparable: true, Channel: "stable", CheckedAt: "2026-12-10T10:00:00Z"},
	}}

	resp := s.handleVersionCommand(nil)
	if !resp.Success {
		t.Fatalf("version failed: %s", resp.Error)
	}
	data, ok := resp.Data.(map[string]interface{})
	if !ok {
		t.Fatalf("version data must be a map, got %T", resp.Data)
	}
	for _, key := range []string{"version", "commit", "build_time", "go_version", "openwrt_version"} {
		if _, present := data[key]; !present {
			t.Errorf("version data lost its %q field", key)
		}
	}
	update, ok := data["update"].(UpdateStatus)
	if !ok {
		t.Fatalf("version data has no update block, got %T", data["update"])
	}
	if !update.UpdateAvailable || update.Latest != "v0.6.0" {
		t.Fatalf("update block = %+v, want the provider's cached answer", update)
	}
	if !strings.Contains(resp.Message, "update available") {
		t.Fatalf("message must carry the update summary, got %q", resp.Message)
	}
}

// The JSON the CLI prints is what the board consumes; the block must survive
// encoding with its documented key names.
func TestUpdateStatusJSONKeys(t *testing.T) {
	blob, err := json.Marshal(UpdateStatus{
		Current: "v0.6.0", Latest: "v0.6.1", UpdateAvailable: true, Comparable: true,
		Channel: "stable", CheckedAt: "2026-12-10T10:00:00Z", Error: "",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(blob, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"current", "latest", "update_available", "comparable", "channel", "checked_at"} {
		if _, present := decoded[key]; !present {
			t.Errorf("encoded update block is missing %q: %s", key, string(blob))
		}
	}
	// error is omitempty on purpose: a successful check must not carry an
	// empty error key that a board would have to special-case.
	if _, present := decoded["error"]; present {
		t.Errorf("a successful check must omit the error key: %s", string(blob))
	}
}

// The flag parser is the seam between the CLI socket client and the daemon: it
// decides whether a request triggers an outbound fetch. Only an explicit truthy
// value may do that.
func TestUpdateCheckRequested(t *testing.T) {
	cases := []struct {
		name  string
		flags map[string]string
		want  bool
	}{
		{"absent", nil, false},
		{"empty map", map[string]string{}, false},
		{"true", map[string]string{"check": "true"}, true},
		{"one", map[string]string{"check": "1"}, true},
		{"yes", map[string]string{"check": "yes"}, true},
		{"mixed case", map[string]string{"check": " TRUE "}, true},
		{"false", map[string]string{"check": "false"}, false},
		{"empty value", map[string]string{"check": ""}, false},
		{"garbage", map[string]string{"check": "please"}, false},
		{"unrelated flag", map[string]string{"json": "true"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := updateCheckRequested(tc.flags); got != tc.want {
				t.Fatalf("updateCheckRequested(%v) = %v, want %v", tc.flags, got, tc.want)
			}
		})
	}
}

// End to end over the command: a request carrying the check flag must leave the
// provider having been asked for a live check, and one without it must not.
func TestHandleVersionCommandHonoursTheCheckFlag(t *testing.T) {
	cached := &fakeUpdateProvider{status: UpdateStatus{Current: "v0.6.0", Latest: "v0.6.0", Comparable: true}}
	s := &CLIServer{updateProvider: cached}

	s.handleVersionCommand(nil)
	if cached.checkedN != 0 {
		t.Fatalf("a plain `version` performed %d live checks; it must stay on the cached path", cached.checkedN)
	}

	live := &fakeUpdateProvider{checked: UpdateStatus{Current: "v0.6.0", Latest: "v0.6.2", UpdateAvailable: true, Comparable: true}}
	s = &CLIServer{updateProvider: live}
	resp := s.handleVersionCommand(map[string]string{"check": "true"})
	if live.checkedN != 1 {
		t.Fatalf("`version --check` performed %d live checks, want exactly 1", live.checkedN)
	}
	if !strings.Contains(resp.Message, "v0.6.2") {
		t.Fatalf("message must report the freshly checked release, got %q", resp.Message)
	}
}

// displayOrUnknown exists so the renderer never prints a bare empty field that
// reads as a value.
func TestDisplayOrUnknown(t *testing.T) {
	if got := displayOrUnknown(""); got != "unknown" {
		t.Fatalf("displayOrUnknown(\"\") = %q, want unknown", got)
	}
	if got := displayOrUnknown("  "); got != "unknown" {
		t.Fatalf("displayOrUnknown(whitespace) = %q, want unknown", got)
	}
	if got := displayOrUnknown("v0.6.0"); got != "v0.6.0" {
		t.Fatalf("displayOrUnknown must pass a real value through, got %q", got)
	}
}
