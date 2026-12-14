package openwifi_source

import (
	"strings"
	"testing"
)

func TestPublishEntryValidate(t *testing.T) {
	cases := []struct {
		name string
		e    PublishEntry
		ok   bool
	}{
		{"open guest network", PublishEntry{SSID: "!TollGate-AB12", Geohash: "ezjmq", Security: "None", Captive: true}, true},
		{"empty security means open", PublishEntry{SSID: "Cafe", Geohash: "ezjmq"}, true},
		{"missing ssid", PublishEntry{Geohash: "ezjmq", Security: "None"}, false},
		{"missing geohash", PublishEntry{SSID: "Cafe", Security: "None"}, false},
		{"unusable geohash", PublishEntry{SSID: "Cafe", Geohash: "ez", Security: "None"}, false},
		{"wpa network refuses", PublishEntry{SSID: "Cafe", Geohash: "ezjmq", Security: "WPA2"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.e.Validate()
			if c.ok && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
			if !c.ok && err == nil {
				t.Fatal("Validate() = nil, want refusal")
			}
		})
	}
}

// The builder must be incapable of expressing a credential: publishing a
// password requires a venue's explicit consent, and there is no code path here
// that can produce one at all.
func TestPublishEntryTagsCarryNoCredential(t *testing.T) {
	e := PublishEntry{SSID: "!TollGate-AB12", Geohash: "ezjmq", Security: "None", Captive: true}
	tags := e.Tags(0)

	var names []string
	for _, tag := range tags {
		if len(tag) == 0 {
			t.Fatal("empty tag")
		}
		names = append(names, tag[0])
		if strings.EqualFold(tag[0], "password") {
			t.Fatal("a password tag was produced")
		}
	}

	if got := strings.Join(names, ","); got != "ssid,g,g,g,g,g,security,c,h" {
		t.Fatalf("tag names = %q", got)
	}
	if tags[0][1] != "!TollGate-AB12" {
		t.Errorf("ssid tag = %q", tags[0][1])
	}
	// Per-precision geohashes, coarsest first.
	wantG := []string{"e", "ez", "ezj", "ezjm", "ezjmq"}
	for i, want := range wantG {
		if tags[1+i][1] != want {
			t.Errorf("geohash[%d] = %q, want %q", i, tags[1+i][1], want)
		}
	}
	if tags[6][1] != "None" {
		t.Errorf("security = %q", tags[6][1])
	}
	if tags[7][1] != "true" || tags[8][1] != "false" {
		t.Errorf("flags = %q/%q", tags[7][1], tags[8][1])
	}
}

func TestPublishEntryTagsHonourPrecision(t *testing.T) {
	e := PublishEntry{SSID: "Cafe", Geohash: "ezjmq", Security: "None"}
	tags := e.Tags(2)
	var gs []string
	for _, tag := range tags {
		if tag[0] == "g" {
			gs = append(gs, tag[1])
		}
	}
	if strings.Join(gs, ",") != "e,ez" {
		t.Fatalf("geohashes = %v", gs)
	}
	// A precision longer than the geohash is clamped, not padded.
	if got := len(e.Tags(99)); got != len(e.Tags(0)) {
		t.Fatalf("over-long precision changed the tag count: %d vs %d", got, len(e.Tags(0)))
	}
}

func TestCanPublishVenue(t *testing.T) {
	rec := ConsentRecord{SSID: "Cafe", Publish: PublishAllow}

	t.Run("venue allowed and operator opted in", func(t *testing.T) {
		ok, reason := CanPublishVenue(rec, true)
		if !ok || reason != ReasonPublishAllowed {
			t.Fatalf("got %v/%s", ok, reason)
		}
	})

	t.Run("operator did not opt in", func(t *testing.T) {
		ok, reason := CanPublishVenue(rec, false)
		if ok || reason != ReasonPublishOperatorOpt {
			t.Fatalf("got %v/%s", ok, reason)
		}
	})

	t.Run("explicit deny", func(t *testing.T) {
		denied := rec
		denied.Publish = PublishDeny
		if ok, reason := CanPublishVenue(denied, true); ok || reason != ReasonPublishDenied {
			t.Fatalf("got %v/%s", ok, reason)
		}
	})

	t.Run("no record publishes nothing", func(t *testing.T) {
		if ok, reason := CanPublishVenue(ConsentRecord{}, true); ok || reason != ReasonPublishNoRecord {
			t.Fatalf("got %v/%s", ok, reason)
		}
	})

	t.Run("silence denies publication", func(t *testing.T) {
		// A record that names the venue but says nothing about publish must
		// not be read as permission: publication is replicated and
		// effectively irreversible.
		silent := ConsentRecord{SSID: "Cafe"}
		if ok, reason := CanPublishVenue(silent, true); ok || reason != ReasonPublishDenied {
			t.Fatalf("got %v/%s", ok, reason)
		}
	})
}

func TestParseConsentRecordPublishPolicy(t *testing.T) {
	cases := []struct {
		body string
		want PublishPolicy
	}{
		{`{"ssid":"Cafe","publish":"allow"}`, PublishAllow},
		{`{"ssid":"Cafe","publish":"deny"}`, PublishDeny},
		{`{"ssid":"Cafe"}`, PublishDeny},
	}
	for _, c := range cases {
		rec, err := ParseConsentRecord([]byte(c.body))
		if err != nil {
			t.Fatalf("ParseConsentRecord(%s): %v", c.body, err)
		}
		if rec.Publish != c.want {
			t.Errorf("%s: Publish = %q, want %q", c.body, rec.Publish, c.want)
		}
	}

	if _, err := ParseConsentRecord([]byte(`{"ssid":"Cafe","publish":"sure"}`)); err == nil {
		t.Fatal("an unknown publish policy must be refused")
	}
}

func TestRetractionTags(t *testing.T) {
	tags := RetractionTags([]string{"abc", "", "abc", " def "})
	if len(tags) != 3 {
		t.Fatalf("tags = %v, want two e tags plus k", tags)
	}
	if tags[0][0] != "e" || tags[0][1] != "abc" {
		t.Errorf("first tag = %v", tags[0])
	}
	if tags[1][0] != "e" || tags[1][1] != "def" {
		t.Errorf("second tag = %v", tags[1])
	}
	if tags[2][0] != "k" || tags[2][1] != "38787" {
		t.Errorf("kind tag = %v", tags[2])
	}
}
