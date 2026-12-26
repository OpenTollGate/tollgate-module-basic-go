package main

import (
	"fmt"
	"strings"
	"sync"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/capability_registry"
)

// Tool is one CVM tool backed by one CLI socket command. The canonical list
// lives in capability_registry, shared with the admin portal/CLI so the
// surfaces cannot drift. The security boundary is unchanged: additions are
// security decisions, money/secret operations are structurally excluded.
type Tool struct {
	Name        string
	Description string
	CLICommand  string
	CLIArgs     []string
	ArgNames    []string
	Write       bool
	ReadTier    string
}

// ToolSurface returns the complete, enumerable tool list from the canonical
// capability registry.
func ToolSurface() []Tool {
	reg := capability_registry.ToolSurface()
	out := make([]Tool, 0, len(reg))
	for _, t := range reg {
		out = append(out, Tool{
			Name: t.Name, Description: t.Description,
			CLICommand: t.CLICommand, CLIArgs: t.CLIArgs,
			ArgNames: t.ArgNames, Write: t.Write, ReadTier: t.ReadTier,
		})
	}
	return out
}

// Authorizer decides who may call what. Authorization is identity-based: the
// caller is the npub that signed the request event (the CVM layer refuses
// unsigned/invalid signatures before this), so Authorize only answers "is
// this identity allowed this tool".
//
// Reads are open to any signed caller — a maintainer's dashboard, a monitoring
// probe, a curious customer. Writes require the maintainer npub. An unclaimed
// router (empty maintainer_npub) has no write path at all: with no maintainer
// configured there is nobody to authorize, and allowing writes would mean
// allowing them to everyone.
type Authorizer struct {
	mu sync.RWMutex
	// maintainerNpub is the config field's bech32 spelling, kept verbatim for
	// reporting and for the 15 s poll's change detection (which compares
	// against the config form).
	maintainerNpub string
	// maintainerHex is the SAME key decoded to the hex form the wire carries:
	// a NIP-01 caller identity (the gift-wrap seal author) is always hex, so
	// the write gate must compare hex against hex — comparing the config's
	// bech32 npub against the caller's hex could never match, leaving every
	// write tool permanently refused for the legitimate maintainer.
	maintainerHex string
	// readPolicy is "public" (any signed caller, the historic default) or
	// "owner_only" (maintainer only), loaded from cvm_read_policy.
	readPolicy string
	byName     map[string]Tool
}

func NewAuthorizer(maintainerNpub string) *Authorizer {
	byName := make(map[string]Tool, len(ToolSurface()))
	for _, tool := range ToolSurface() {
		byName[tool.Name] = tool
	}
	a := &Authorizer{maintainerNpub: maintainerNpub, readPolicy: capability_registry.ReadPublic, byName: byName}
	a.maintainerHex = canonicalMaintainerHex(maintainerNpub)
	return a
}

// SetReadPolicy updates the read tier at runtime (config poll). Unknown values
// fail closed to owner_only rather than silently widening reads.
func (a *Authorizer) SetReadPolicy(policy string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "", "public":
		a.readPolicy = capability_registry.ReadPublic
	case "owner_only":
		a.readPolicy = capability_registry.ReadOwner
	default:
		a.readPolicy = capability_registry.ReadOwner
	}
}

// ReadPolicy reports the active read tier.
func (a *Authorizer) ReadPolicy() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.readPolicy
}

// canonicalMaintainerHex decodes the config-form npub into the hex pubkey the
// wire compares against. Empty input (the unclaimed router) canonicalizes to
// empty. A malformed value canonicalizes to empty as well — fail-closed: an
// unparseable maintainer authorizes nobody, which is the same state as no
// maintainer at all (the config path's ValidateMaintainerNpub refuses
// malformed values before they can reach here; this is the belt to that
// braces).
func canonicalMaintainerHex(npub string) string {
	if npub == "" {
		return ""
	}
	hex, err := maintainerHexFromNpub(npub)
	if err != nil {
		return ""
	}
	return strings.ToLower(hex)
}

// SetMaintainer re-points authorization. It exists because resolving the
// maintainer ONCE at boot is a real defect (found by audit): a maintainer who
// hands a router over with `config set maintainer_npub <new>` would leave the
// OLD key holding full write authority — including further config_set — until
// the process restarted, silently and indefinitely. The inverse is as bad:
// unclaiming a router left a live write path, contradicting the claim gate.
func (a *Authorizer) SetMaintainer(npub string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.maintainerNpub = npub
	a.maintainerHex = canonicalMaintainerHex(npub)
}

// Maintainer reports the identity currently authorized for writes.
func (a *Authorizer) Maintainer() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.maintainerNpub
}

// Authorize returns nil when callerNpub may invoke toolName.
// Every refusal is an error string — silence is the failure mode.
func (a *Authorizer) Authorize(callerNpub, toolName string) error {
	tool, ok := a.byName[toolName]
	if !ok {
		return fmt.Errorf("unknown tool %q — tools/list returns the available surface", toolName)
	}
	a.mu.RLock()
	maintainerHex := a.maintainerHex
	readPolicy := a.readPolicy
	a.mu.RUnlock()
	needsOwner := tool.Write || tool.ReadTier == capability_registry.ReadOwner || readPolicy == capability_registry.ReadOwner
	if !needsOwner {
		return nil
	}
	if maintainerHex == "" {
		if tool.Write {
			return fmt.Errorf("router is unclaimed (maintainer_npub empty): no write tools are authorized until a maintainer claims it")
		}
		return fmt.Errorf("tool %q is owner-only and the router is unclaimed", toolName)
	}
	if strings.ToLower(callerNpub) != maintainerHex {
		return fmt.Errorf("tool %q is maintainer-only", toolName)
	}
	return nil
}
