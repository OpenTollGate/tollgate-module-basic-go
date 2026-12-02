package mintoverlap

import "testing"

func TestMintIdentityPreservesTransport(t *testing.T) {
	if Normalise("http://mint.example") == Normalise("https://mint.example") {
		t.Fatal("HTTP and HTTPS collapsed")
	}
	if Normalise("http://mint.example:443") == Normalise("http://mint.example") {
		t.Fatal("non-default HTTP port collapsed")
	}
	if Normalise("http://mint.example:80") != Normalise("http://mint.example") {
		t.Fatal("default HTTP port differs")
	}
}

func TestMintIdentityRejectsAmbiguousURLs(t *testing.T) {
	for _, s := range []string{"https://user:pass@mint.example", "https://mint.example?key=secret", "https://mint.example#fragment", "https://", "https://mint.example:bad"} {
		if got := Normalise(s); got != "" {
			t.Fatalf("accepted %q as %q", s, got)
		}
	}
}
