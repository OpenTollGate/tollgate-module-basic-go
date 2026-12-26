package capability_registry

import (
	"strings"
	"testing"
)

func TestSurfaceIsValidAndExcludesMoneySecrets(t *testing.T) {
	tools := ToolSurface()
	if err := ValidateSurface(tools); err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"drain", "fund", "ssl", "seed", "reveal-seed", "logs"} {
		for _, tool := range tools {
			joined := strings.ToLower(tool.Name + " " + tool.CLICommand + " " + strings.Join(tool.CLIArgs, " "))
			if strings.Contains(joined, banned) {
				t.Errorf("tool %q exposes banned capability %q", tool.Name, banned)
			}
		}
	}
}

func TestWritesAreOwnerTierAndReadsDefaultPublic(t *testing.T) {
	write, read := 0, 0
	for _, tool := range ToolSurface() {
		if tool.Write {
			write++
			if tool.ReadTier != ReadOwner {
				t.Errorf("write tool %q is not owner tier", tool.Name)
			}
			if len(tool.ArgNames) == 0 && tool.Name != "private_enable" && tool.Name != "private_disable" {
				t.Errorf("write tool %q has no documented argument names", tool.Name)
			}
		} else {
			read++
			if tool.ReadTier != ReadPublic {
				t.Errorf("read tool %q is not public by default (policy can still make reads owner-only)", tool.Name)
			}
		}
	}
	if write < 5 || read < 14 {
		t.Fatalf("surface shrank unexpectedly: reads=%d writes=%d", read, write)
	}
}

func TestNewCapabilitiesArePresent(t *testing.T) {
	for _, name := range []string{"transport_status", "stealth_status", "stealth_suggestions", "stealth_apply"} {
		if _, ok := ByName(name); !ok {
			t.Errorf("missing capability %q", name)
		}
	}
	tool, _ := ByName("stealth_apply")
	if !tool.Write || len(tool.ArgNames) != 1 || tool.ArgNames[0] != "ssid" {
		t.Errorf("stealth_apply contract = %+v", tool)
	}
}
