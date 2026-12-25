package cli

import (
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/transportmode"
)

func TestTransportStatusDefaultsToFailover(t *testing.T) {
	s := newConfigCLIServer(t)
	resp := s.handleTransportCommand([]string{"status"})
	if !resp.Success {
		t.Fatalf("transport status failed: %s", resp.Error)
	}
	plan, ok := resp.Data.(transportmode.Plan)
	if !ok {
		t.Fatalf("data type %T", resp.Data)
	}
	if plan.Mode != transportmode.ModeFailover || !plan.Feasible || plan.FallbackMode != transportmode.ModeFailover {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.ApplyMPTCP || plan.ApplyFIPS || plan.ApplyUDPCarrier {
		t.Fatalf("default plan enables optional layers: %+v", plan)
	}
}

func TestTransportStatusMptcpWithoutBondFallsBack(t *testing.T) {
	s := newConfigCLIServer(t)
	if r := s.handleConfigSet("transport_mode", "mptcp"); !r.Success {
		t.Fatalf("set transport_mode: %s", r.Error)
	}
	resp := s.handleTransportCommand([]string{"status"})
	plan := resp.Data.(transportmode.Plan)
	if plan.Mode != transportmode.ModeFailover || plan.Feasible {
		t.Fatalf("mptcp without bond/proxy should fall back, got %+v", plan)
	}
}

func TestTransportStatusMptcpFipsAlwaysReportsExperimentalFallback(t *testing.T) {
	s := newConfigCLIServer(t)
	if r := s.handleConfigSet("transport_mode", "mptcp_fips"); !r.Success {
		t.Fatalf("set transport_mode: %s", r.Error)
	}
	if r := s.handleConfigSet("fips_underlay", "mptcp_udp_carrier"); !r.Success {
		t.Fatalf("set fips_underlay: %s", r.Error)
	}
	resp := s.handleTransportCommand([]string{"status"})
	plan := resp.Data.(transportmode.Plan)
	if plan.Feasible || plan.Mode != transportmode.ModeFailover {
		t.Fatalf("mptcp_fips must wait for a validated carrier, got %+v", plan)
	}
}
