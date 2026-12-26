package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestReadPolicyPublicVsOwnerOnly(t *testing.T) {
	authz := NewAuthorizer("npub1maintainer")
	authz.maintainerHex = "aa"
	if err := authz.Authorize("bb", "status"); err != nil {
		t.Fatalf("default public read denied: %v", err)
	}
	authz.SetReadPolicy("owner_only")
	if err := authz.Authorize("bb", "status"); err == nil {
		t.Fatal("owner_only read allowed for non-owner")
	}
	if err := authz.Authorize("aa", "status"); err != nil {
		t.Fatalf("owner read denied: %v", err)
	}
	// Unknown policy fails closed, not open.
	authz.SetReadPolicy("everyone")
	if authz.ReadPolicy() != "owner" {
		t.Fatalf("unknown policy resolved to %q", authz.ReadPolicy())
	}
	if err := authz.Authorize("bb", "transport_status"); err == nil {
		t.Fatal("fails-closed read allowed non-owner")
	}
}

func TestNewCapabilitiesReachSocketAndStealthApplyNeedsArg(t *testing.T) {
	var calls []CLIMessage
	bridge := &FakeBridge{fn: func(m CLIMessage) (CLIResponse, error) {
		calls = append(calls, m)
		return CLIResponse{Success: true, Message: "ok", Timestamp: time.Now()}, nil
	}}
	d := NewDispatcher(NewAuthorizer(""), bridge)

	// Read tools are reachable without a maintainer when policy is public.
	for _, name := range []string{"transport_status", "stealth_status", "stealth_suggestions"} {
		params, _ := json.Marshal(map[string]interface{}{"name": name, "arguments": map[string]interface{}{}})
		resp := d.Dispatch("anyone", JSONRPCRequest{JSONRPC: "2.0", ID: float64(1), Method: "tools/call", Params: params})
		if resp.Error != nil {
			t.Fatalf("%s errored: %+v", name, resp.Error)
		}
	}
	if len(calls) != 3 {
		t.Fatalf("socket calls = %d, want 3", len(calls))
	}
	// stealth_apply is write/owner-only and rejects missing arg after authz.
	authz := NewAuthorizer("npub1maintainer")
	authz.maintainerHex = "aa"
	d = NewDispatcher(authz, bridge)
	params, _ := json.Marshal(map[string]interface{}{"name": "stealth_apply", "arguments": map[string]interface{}{}})
	resp := d.Dispatch("aa", JSONRPCRequest{JSONRPC: "2.0", ID: float64(2), Method: "tools/call", Params: params})
	if resp.Error == nil || !strings.Contains(resp.Error.Message, "explicit ssid") {
		t.Fatalf("missing arg error = %+v", resp.Error)
	}
	params, _ = json.Marshal(map[string]interface{}{"name": "stealth_apply", "arguments": map[string]interface{}{"ssid": "WLAN-7F3A"}})
	resp = d.Dispatch("aa", JSONRPCRequest{JSONRPC: "2.0", ID: float64(3), Method: "tools/call", Params: params})
	if resp.Error != nil {
		t.Fatalf("owner stealth_apply errored: %+v", resp.Error)
	}
	last := calls[len(calls)-1]
	if last.Command != "network" || strings.Join(last.Args, " ") != "stealth apply WLAN-7F3A" {
		t.Fatalf("dispatched message = %+v", last)
	}
}

func TestReadPolicyFromConfigPayload(t *testing.T) {
	if got := ReadPolicyFromConfigPayload(map[string]interface{}{"config": map[string]interface{}{"cvm_read_policy": "owner_only"}}); got != "owner_only" {
		t.Fatalf("nested policy = %q", got)
	}
	if got := ReadPolicyFromConfigPayload(map[string]interface{}{"cvm_read_policy": "public"}); got != "public" {
		t.Fatalf("flat policy = %q", got)
	}
	if got := ReadPolicyFromConfigPayload(map[string]interface{}{}); got != "public" {
		t.Fatalf("default policy = %q", got)
	}
}
