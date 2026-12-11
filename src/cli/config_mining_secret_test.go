package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager"
)

func TestMiningPasswordSaveKeepsBlankAndAcceptsReplacement(t *testing.T) {
	withTempNftablesDir(t)
	s := newConfigCLIServer(t)
	const original = "fixture-original-mining-password"
	if err := config_manager.SetDotPath(s.configManager, "mining.stratum_password", original); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, incoming, want string }{
		{"blank keeps stored", "", original},
		{"replacement", "fixture-replacement-mining-password", "fixture-replacement-mining-password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := s.configManager.GetConfig()
			cfg.Mining.StratumPassword = tc.incoming
			payload, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			resp := s.handleConfigSave(string(payload))
			if !resp.Success {
				t.Fatalf("save: %s", resp.Error)
			}
			if got := s.configManager.GetConfig().Mining.StratumPassword; got != tc.want {
				t.Errorf("stored password = %q, want %q", got, tc.want)
			}
			if tc.incoming == "" && !strings.Contains(resp.Message, "mining.stratum_password") {
				t.Errorf("missing kept-secret report: %s", resp.Message)
			}
			encoded, err := json.Marshal(s.handleConfigGet())
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), tc.want) {
				t.Error("config get exposed the mining password")
			}
		})
	}
}
