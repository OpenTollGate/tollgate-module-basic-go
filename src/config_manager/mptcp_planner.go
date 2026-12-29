package config_manager

import (
	"fmt"
	"net"
	"sort"
	"strings"
)

// MPTCPPlan is a pure, reviewable description of the state a later runtime
// applier may reconcile. It never runs a command, opens a socket, or changes
// routes. Owned endpoints are the only kernel state a future applier may alter;
// endpoints not named here remain foreign and must be preserved.
type MPTCPPlan struct {
	Enabled           bool                `json:"enabled"`
	EndpointReference string              `json:"endpoint_reference,omitempty"`
	ProxyMode         string              `json:"proxy_mode,omitempty"`
	SelectedUplinks   []string            `json:"selected_uplinks,omitempty"`
	Routes            []MPTCPRoutePlan    `json:"routes,omitempty"`
	Rules             []MPTCPRulePlan     `json:"rules,omitempty"`
	Endpoints         []MPTCPEndpointPlan `json:"endpoints,omitempty"`
	Proxy             *MPTCPProxyPlan     `json:"proxy,omitempty"`
	Reasons           []string            `json:"reasons,omitempty"`
}

type MPTCPRoutePlan struct {
	Table int    `json:"table"`
	Mark  string `json:"mark"`
	Kind  string `json:"kind"`
}

type MPTCPRulePlan struct {
	Mark     string `json:"mark"`
	Table    int    `json:"table"`
	OwnerTag string `json:"owner_tag"`
}

type MPTCPEndpointPlan struct {
	Interface string `json:"interface"`
	Address   string `json:"address,omitempty"`
	OwnerTag  string `json:"owner_tag"`
}

type MPTCPProxyPlan struct {
	Mode       string `json:"mode"`
	SocksPort  int    `json:"socks_port,omitempty"`
	TproxyPort int    `json:"tproxy_port,omitempty"`
}

const mptcpPlanOwner = "tollgate-mptcp-bonding"

// ValidateMPTCPBondingIntent checks only configuration relationships. The
// credential is deliberately required only when enabled and never copied into
// a plan. Runtime checks and all OpenWrt mutation belong to PR 3.
func ValidateMPTCPBondingIntent(c MPTCPBondingConfig, multiWAN *MultiWANConfig) error {
	if !c.Enabled {
		return nil
	}
	if strings.TrimSpace(c.Server) == "" {
		return fmt.Errorf("mptcp_bonding.server is required when enabled")
	}
	if _, _, err := net.SplitHostPort(c.Server); err != nil {
		return fmt.Errorf("mptcp_bonding.server must be host:port: %w", err)
	}
	if strings.TrimSpace(c.Method) == "" {
		return fmt.Errorf("mptcp_bonding.method is required when enabled")
	}
	if strings.TrimSpace(c.Password) == "" {
		return fmt.Errorf("mptcp_bonding.password must be set when enabled")
	}
	if len(c.Uplinks) < 2 {
		return fmt.Errorf("mptcp_bonding requires at least two selected uplinks")
	}
	seen := map[string]bool{}
	for _, uplink := range c.Uplinks {
		name := strings.TrimSpace(uplink.Interface)
		if name == "" || seen[name] {
			return fmt.Errorf("mptcp_bonding uplinks must have unique non-empty interfaces")
		}
		seen[name] = true
		if addr := strings.TrimSpace(uplink.Address); addr != "" && net.ParseIP(addr) == nil {
			return fmt.Errorf("mptcp_bonding uplink %q address must be a bare IP", name)
		}
	}
	if c.Policy != "guest_only" && c.Policy != "all" {
		return fmt.Errorf("mptcp_bonding.policy must be guest_only or all")
	}
	if c.Transport != "" && c.Transport != "advertised-address" && c.Transport != "proxy-terminated" {
		return fmt.Errorf("mptcp_bonding.transport must be advertised-address or proxy-terminated")
	}
	if c.Policy == "guest_only" {
		if _, _, err := net.ParseCIDR(c.SteeringCIDR); err != nil {
			return fmt.Errorf("mptcp_bonding.steering_cidr is required and must be CIDR for guest_only")
		}
	}
	if c.Subflows < 0 || (c.Subflows > 0 && c.Subflows < len(c.Uplinks)) {
		return fmt.Errorf("mptcp_bonding.subflows must cover all selected uplinks")
	}
	if c.FwMark == "" || c.FwMarkTable < 1 {
		return fmt.Errorf("mptcp_bonding.fwmark and fwmark_table are required when enabled")
	}
	if c.SocksPort < 1 || c.SocksPort > 65535 || c.TproxyPort < 1 || c.TproxyPort > 65535 || c.SocksPort == c.TproxyPort {
		return fmt.Errorf("mptcp_bonding proxy ports must be distinct valid ports")
	}
	if multiWAN != nil {
		if !multiWAN.Enabled || multiWAN.Engine != "mptcp_bond" {
			return fmt.Errorf("enabled mptcp_bonding requires enabled multi_wan.engine=mptcp_bond")
		}
		declared := map[string]bool{}
		for _, uplink := range multiWAN.Uplinks {
			declared[uplink.ID] = true
		}
		for _, uplink := range c.Uplinks {
			if !declared[uplink.Interface] {
				return fmt.Errorf("mptcp_bonding uplink %q is not declared by multi_wan", uplink.Interface)
			}
		}
	}
	return nil
}

// BuildMPTCPPlan returns a no-op plan for disabled bonding and rejects every
// incomplete enabled declaration. Addresses absent from config remain explicit
// runtime-discovery placeholders; no endpoint command is implied for them.
// ValidateNetworkIntent collects pure optional-network declaration validation in
// one place for config load, dot-path writes, and wholesale saves.
func ValidateNetworkIntent(c Config) error {
	if err := ValidateTransportIntent(c); err != nil {
		return err
	}
	return ValidateMPTCPBondingIntent(c.MPTCPBonding, c.MultiWAN)
}

func BuildMPTCPPlan(c MPTCPBondingConfig, multiWAN *MultiWANConfig) (MPTCPPlan, error) {
	plan := MPTCPPlan{Enabled: c.Enabled}
	if err := ValidateMPTCPBondingIntent(c, multiWAN); err != nil {
		return plan, err
	}
	if !c.Enabled {
		return plan, nil
	}
	plan.EndpointReference, plan.ProxyMode = c.Server, "local_proxy"
	for _, uplink := range c.Uplinks {
		plan.SelectedUplinks = append(plan.SelectedUplinks, uplink.Interface)
		plan.Endpoints = append(plan.Endpoints, MPTCPEndpointPlan{Interface: uplink.Interface, Address: uplink.Address, OwnerTag: mptcpPlanOwner})
	}
	sort.Strings(plan.SelectedUplinks)
	plan.Routes = []MPTCPRoutePlan{{Table: c.FwMarkTable, Mark: c.FwMark, Kind: "bonded-default"}}
	plan.Rules = []MPTCPRulePlan{{Mark: c.FwMark, Table: c.FwMarkTable, OwnerTag: mptcpPlanOwner}}
	plan.Proxy = &MPTCPProxyPlan{Mode: "local_proxy", SocksPort: c.SocksPort, TproxyPort: c.TproxyPort}
	return plan, nil
}
