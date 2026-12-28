package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func mustJSON(t *testing.T, v interface{}) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return json.RawMessage(b)
}

// TestDispatchToolsList: tools/list answers with the surface, no socket call.
func TestDispatchToolsList(t *testing.T) {
	d := NewDispatcher(NewAuthorizer(""), nil)
	resp := d.Dispatch("someone", JSONRPCRequest{JSONRPC: "2.0", ID: float64(1), Method: "tools/list"})
	if resp.Error != nil {
		t.Fatalf("tools/list errored: %+v", resp.Error)
	}
	var result struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("result: %v", err)
	}
	if len(result.Tools) != len(ToolSurface()) {
		t.Fatalf("tools/list returned %d tools, surface has %d", len(result.Tools), len(ToolSurface()))
	}
	found := false
	for _, tool := range result.Tools {
		if tool.Name == "wallet_balance" {
			found = true
		}
		if tool.Name == "drain" || tool.Name == "fund" {
			t.Fatalf("banned tool %q in tools/list output", tool.Name)
		}
	}
	if !found {
		t.Fatal("wallet_balance missing from tools/list")
	}
}

// TestDispatchCall: a permitted read tool reaches the bridge and returns the
// service's CLIResponse as the JSON-RPC result.
func TestDispatchCall(t *testing.T) {
	called := ""
	bridge := &FakeBridge{fn: func(msg CLIMessage) (CLIResponse, error) {
		called = msg.Command
		return CLIResponse{Success: true, Data: map[string]interface{}{"balance_sats": 5}}, nil
	}}
	d := NewDispatcher(NewAuthorizer(""), bridge)

	params, _ := json.Marshal(map[string]interface{}{"name": "wallet_balance"})
	resp := d.Dispatch("anyone", JSONRPCRequest{JSONRPC: "2.0", ID: float64(2), Method: "tools/call", Params: params})
	if resp.Error != nil {
		t.Fatalf("tools/call errored: %+v", resp.Error)
	}
	if called != "wallet" {
		t.Fatalf("bridge saw command %q, want wallet (tool maps to CLI command)", called)
	}
	var cliResp CLIResponse
	if err := json.Unmarshal(resp.Result, &cliResp); err != nil {
		t.Fatalf("result should carry the CLIResponse: %v", err)
	}
	if !cliResp.Success {
		t.Fatal("CLIResponse not successful")
	}
}

// TestDispatchAuthzRefusal: a stranger's write-tool call is refused with an
// authz error code AND the tool never reaches the bridge.
//
// The tool must be a REAL write tool: using one that is absent from the
// surface would still produce an error (unknown tool), so the test would pass
// while proving nothing about the maintainer gate.
func TestDispatchAuthzRefusal(t *testing.T) {
	bridgeCalled := false
	bridge := &FakeBridge{fn: func(msg CLIMessage) (CLIResponse, error) {
		bridgeCalled = true
		return CLIResponse{Success: true}, nil
	}}
	const maintainer = "npub1nng5mxkdh2mu593twukfr7j3fk5wxfy0v8ujf0e5g8nwwtzlphhqksqpew"
	d := NewDispatcher(NewAuthorizer(maintainer), bridge)

	// Assert the premise: this tool must actually be on the surface and be a
	// write tool, or the refusal below is not evidence of the maintainer gate.
	var target *Tool
	for i := range ToolSurface() {
		if ToolSurface()[i].Name == "private_disable" {
			target = &ToolSurface()[i]
			break
		}
	}
	if target == nil || !target.Write {
		t.Fatal("private_disable must be a real write tool for this test to mean anything")
	}

	params, _ := json.Marshal(map[string]interface{}{"name": "private_disable"})
	resp := d.Dispatch("npub1stranger", JSONRPCRequest{JSONRPC: "2.0", ID: float64(3), Method: "tools/call", Params: params})
	if resp.Error == nil {
		t.Fatal("stranger's private_disable succeeded")
	}
	if resp.Error.Code != ErrAuthz {
		t.Fatalf("error code %d, want ErrAuthz %d", resp.Error.Code, ErrAuthz)
	}
	if !strings.Contains(resp.Error.Message, "maintainer-only") {
		t.Fatalf("refusal %q must be the maintainer gate, not an unknown-tool error", resp.Error.Message)
	}
	if bridgeCalled {
		t.Fatal("refused call reached the bridge — the gate must short-circuit BEFORE dispatch")
	}
}

// The maintainer's write call goes through, and its arguments are forwarded.
func TestDispatchMaintainerWrite(t *testing.T) {
	var got CLIMessage
	bridge := &FakeBridge{fn: func(msg CLIMessage) (CLIResponse, error) {
		got = msg
		return CLIResponse{Success: true, Message: "set"}, nil
	}}
	const maintainer = "npub1nng5mxkdh2mu593twukfr7j3fk5wxfy0v8ujf0e5g8nwwtzlphhqksqpew"
	maintainerHex, err := maintainerHexFromNpub(maintainer)
	if err != nil {
		t.Fatalf("fixture maintainer npub undecodable: %v", err)
	}
	d := NewDispatcher(NewAuthorizer(maintainer), bridge)

	params, _ := json.Marshal(map[string]interface{}{"name": "config_set", "arguments": map[string]interface{}{"key": "log_level", "value": "debug"}})
	resp := d.Dispatch(strings.ToLower(maintainerHex), JSONRPCRequest{JSONRPC: "2.0", ID: float64(4), Method: "tools/call", Params: params})
	if resp.Error != nil {
		t.Fatalf("maintainer's config_set refused: %+v", resp.Error)
	}
	if got.Command != "config" {
		t.Fatalf("bridge saw %q, want config", got.Command)
	}
	// The service parses args as: subcommand, key, value (handleConfigSet
	// reads args[1], args[2] — verified in src/cli/config.go).
	if len(got.Args) != 3 || got.Args[0] != "set" || got.Args[1] != "log_level" || got.Args[2] != "debug" {
		t.Fatalf("bridge args %v, want [set log_level debug]", got.Args)
	}
}

// Unknown method → JSON-RPC method-not-found, not a crash.
func TestDispatchUnknownMethod(t *testing.T) {
	d := NewDispatcher(NewAuthorizer(""), nil)
	resp := d.Dispatch("x", JSONRPCRequest{JSONRPC: "2.0", ID: float64(5), Method: "bogus/method"})
	if resp.Error == nil || resp.Error.Code != ErrMethodNF {
		t.Fatalf("bogus method: %+v", resp.Error)
	}
}

// tools/call with missing name → params error.
func TestDispatchCallNoName(t *testing.T) {
	d := NewDispatcher(NewAuthorizer(""), nil)
	resp := d.Dispatch("x", JSONRPCRequest{JSONRPC: "2.0", ID: float64(6), Method: "tools/call", Params: json.RawMessage(`{}`)})
	if resp.Error == nil || resp.Error.Code != ErrParams {
		t.Fatalf("empty params: %+v", resp.Error)
	}
}

var _ = mustJSON

func TestDispatchConfigApplyMapsToCLIAndIsMaintainerOnly(t *testing.T) {
	const maintainer = "npub1nng5mxkdh2mu593twukfr7j3fk5wxfy0v8ujf0e5g8nwwtzlphhqksqpew"
	const stranger = "npub1hw6amg8p24ne08c9gdq8hhpqx0t0pwanpae9z25crn7m9uy7yarse465gr"
	maintainerHex, err := maintainerHexFromNpub(maintainer)
	if err != nil {
		t.Fatal(err)
	}
	var called CLIMessage
	bridge := &FakeBridge{fn: func(msg CLIMessage) (CLIResponse, error) {
		called = msg
		return CLIResponse{Success: true}, nil
	}}
	d := NewDispatcher(NewAuthorizer(maintainer), bridge)
	params, _ := json.Marshal(map[string]interface{}{"name": "config_apply", "arguments": map[string]interface{}{}})
	req := JSONRPCRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: params}
	if resp := d.Dispatch(stranger, req); resp.Error == nil {
		t.Fatal("stranger allowed config_apply")
	}
	if called.Command != "" {
		t.Fatalf("refused config_apply reached bridge: %#v", called)
	}
	if resp := d.Dispatch(maintainerHex, req); resp.Error != nil {
		t.Fatalf("maintainer refused config_apply: %+v", resp.Error)
	}
	if called.Command != "config" || len(called.Args) != 1 || called.Args[0] != "apply" {
		t.Fatalf("config_apply mapped to %#v, want config apply", called)
	}
}

func TestDispatchConfigSetRequiresConfirmationForRiskFields(t *testing.T) {
	const maintainer = "npub1nng5mxkdh2mu593twukfr7j3fk5wxfy0v8ujf0e5g8nwwtzlphhqksqpew"
	maintainerHex, err := maintainerHexFromNpub(maintainer)
	if err != nil {
		t.Fatal(err)
	}
	var calls []CLIMessage
	bridge := &FakeBridge{fn: func(msg CLIMessage) (CLIResponse, error) {
		calls = append(calls, msg)
		return CLIResponse{Success: true}, nil
	}}
	d := NewDispatcher(NewAuthorizer(maintainer), bridge)

	call := func(args map[string]interface{}) JSONRPCResponse {
		params, _ := json.Marshal(map[string]interface{}{"name": "config_set", "arguments": args})
		return d.Dispatch(maintainerHex, JSONRPCRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: params})
	}
	for _, key := range []string{"closing_mint_migration.auto_migrate", "mining.enabled"} {
		resp := call(map[string]interface{}{"key": key, "value": "true"})
		if resp.Error == nil {
			t.Fatalf("%s accepted without confirmation", key)
		}
		if len(calls) != 0 {
			t.Fatalf("unconfirmed %s reached bridge: %#v", key, calls)
		}
		resp = call(map[string]interface{}{"key": key, "value": "true", "confirm": true})
		if resp.Error != nil {
			t.Fatalf("confirmed %s refused: %+v", key, resp.Error)
		}
		if len(calls) != 1 || len(calls[0].Args) != 3 || calls[0].Args[0] != "set" || calls[0].Args[1] != key || calls[0].Args[2] != "true" {
			t.Fatalf("confirmed %s mapped wrong: %#v", key, calls)
		}
		calls = nil
	}
	resp := call(map[string]interface{}{"key": "log_level", "value": "debug"})
	if resp.Error != nil || len(calls) != 1 {
		t.Fatalf("ordinary key wrongly required confirmation: %+v %#v", resp.Error, calls)
	}
}
