// Package addressplan builds a read-only, router-owned inventory of the
// router's IPv4 networks and reports collisions with upstream networks and
// operator-declared reserved ranges/gateways.
//
// It is deliberately side-effect free: Build() turns raw uci/ip command output
// into a Plan and never edits configuration. The setup script and the operator
// CLI remain the writers; this package is the single detector so the admin
// board, `tollgate network address-plan`, and tests all agree on the rules.
package addressplan

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// Entry is one row in the operator-facing address plan.
type Entry struct {
	Label     string `json:"label"`
	Role      string `json:"role"` // management | guest | lan | upstream | dhcp
	Interface string `json:"interface,omitempty"`
	Device    string `json:"device,omitempty"`
	Address   string `json:"address,omitempty"`
	CIDR      string `json:"cidr,omitempty"`
	Gateway   string `json:"gateway,omitempty"`
	Range     string `json:"range,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Source    string `json:"source,omitempty"`
}

// Reservation is an operator-declared range or gateway the router must avoid.
type Reservation struct {
	Kind  string `json:"kind"` // cidr | gateway
	Value string `json:"value"`
	Owner string `json:"owner,omitempty"`
}

// Conflict is one detected address-plan collision.
type Conflict struct {
	Code        string   `json:"code"`
	Severity    string   `json:"severity"` // error
	Message     string   `json:"message"`
	Subjects    []string `json:"subjects,omitempty"`
	Remediation string   `json:"remediation"`
}

// Plan is the complete read-only address plan returned by the module API.
type Plan struct {
	Clear        bool          `json:"clear"`
	Entries      []Entry       `json:"entries"`
	Reservations []Reservation `json:"reservations"`
	Conflicts    []Conflict    `json:"conflicts"`
}

// RawData is the command output Build() consumes. Tests feed fixtures here;
// Collect() fills it from uci/ip on the router.
type RawData struct {
	UCINetwork  string
	UCIDHCP     string
	UCITollgate string
	IPAddr      string
	IPRoute     string
	IP6Addr     string
	IP6Route    string
}

type uciSection struct {
	Type    string
	Options map[string][]string
}

type localNet struct {
	entry Entry
	ip    net.IP
	net   *net.IPNet
	ipInt uint32
}

type upstreamNet struct {
	entry Entry
	ips   []net.IP
	nets  []*net.IPNet
	gw    net.IP
}

type dhcpPool struct {
	entry    Entry
	startInt uint32
	endInt   uint32
	hasRange bool
	netLabel string
	net      *net.IPNet
}

type parsedReservation struct {
	res Reservation
	ip  net.IP
	net *net.IPNet
	err error
}

type analysis struct {
	locals       []localNet
	upstreams    []upstreamNet
	pools        []dhcpPool
	reservations []parsedReservation
	entries      []Entry
	conflicts    []Conflict
}

// Build parses raw uci/ip output and returns the address plan with collision
// analysis. It never fails: unparseable input simply yields an empty plan.
func Build(raw RawData) Plan {
	a := &analysis{entries: []Entry{}, conflicts: []Conflict{}}
	netCfg := parseUCI(raw.UCINetwork)
	dhcpCfg := parseUCI(raw.UCIDHCP)
	tollgateCfg := parseUCI(raw.UCITollgate)

	a.collectUCIInterfaces(netCfg)
	a.collectReservations(tollgateCfg)
	a.collectRuntime(raw.IPAddr, raw.IPRoute, raw.IP6Addr, raw.IP6Route, netCfg)
	a.collectDHCP(dhcpCfg, netCfg)
	a.detect()
	sort.SliceStable(a.conflicts, func(i, j int) bool {
		if a.conflicts[i].Code != a.conflicts[j].Code {
			return a.conflicts[i].Code < a.conflicts[j].Code
		}
		return a.conflicts[i].Message < a.conflicts[j].Message
	})
	return Plan{
		Clear:        len(a.conflicts) == 0,
		Entries:      a.entries,
		Reservations: reservationsOf(a.reservations),
		Conflicts:    a.conflicts,
	}
}

func reservationsOf(rs []parsedReservation) []Reservation {
	out := make([]Reservation, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.res)
	}
	return out
}

// parseUCI parses `uci show <config>` output into config-less section maps.
// Lists printed as repeated options or as multiple quoted values are handled.
func parseUCI(show string) map[string]*uciSection {
	sections := map[string]*uciSection{}
	for _, line := range strings.Split(show, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		rawVal := strings.TrimSpace(line[eq+1:])
		parts := strings.Split(key, ".")
		if len(parts) < 2 {
			continue
		}
		sectionName := parts[1]
		if strings.HasPrefix(sectionName, "@") {
			// Anonymous section names are stable only inside one uci run and
			// never carry the named lan/private/address_plan sections this
			// inventory reads; skip them rather than guessing.
			continue
		}
		sec, ok := sections[sectionName]
		if !ok {
			sec = &uciSection{Options: map[string][]string{}}
			sections[sectionName] = sec
		}
		if len(parts) == 2 {
			sec.Type = unquoteUCI(rawVal)
			continue
		}
		opt := strings.TrimSuffix(parts[2], "+")
		sec.Options[opt] = append(sec.Options[opt], parseUCIValues(rawVal)...)
	}
	return sections
}

func unquoteUCI(v string) string {
	vals := parseUCIValues(v)
	if len(vals) == 0 {
		return strings.TrimSpace(v)
	}
	return vals[0]
}

func parseUCIValues(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var vals []string
	var cur strings.Builder
	inQuote := false
	curHas := false
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch == '\'' {
			if inQuote && i+3 < len(raw) && raw[i+1] == '\\' && raw[i+2] == '\'' && raw[i+3] == '\'' {
				cur.WriteByte('\'')
				i += 3
				continue
			}
			inQuote = !inQuote
			curHas = true
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t') {
			if curHas {
				vals = append(vals, cur.String())
				cur.Reset()
				curHas = false
			}
			continue
		}
		cur.WriteByte(ch)
		curHas = true
	}
	if curHas {
		vals = append(vals, cur.String())
	}
	return vals
}

func firstOpt(sec *uciSection, name string) string {
	if sec == nil {
		return ""
	}
	if vals := sec.Options[name]; len(vals) > 0 {
		return vals[0]
	}
	return ""
}

func allOpts(sec *uciSection, name string) []string {
	if sec == nil {
		return nil
	}
	return sec.Options[name]
}

func netmaskToPrefix(mask string) int {
	ip := net.ParseIP(mask)
	if ip == nil {
		return 24
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return 24
	}
	ones, _ := net.IPMask(ip4).Size()
	if ones <= 0 {
		return 24
	}
	return ones
}

func parseAddressWithMask(addr, mask string) (net.IP, *net.IPNet, int, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, nil, 0, fmt.Errorf("empty address")
	}
	if strings.Contains(addr, "/") {
		ip, ipnet, err := net.ParseCIDR(addr)
		if err != nil || ip.To4() == nil {
			return nil, nil, 0, fmt.Errorf("invalid IPv4 CIDR %q", addr)
		}
		ones, _ := ipnet.Mask.Size()
		return ip.To4(), ipnet, ones, nil
	}
	ip := net.ParseIP(addr)
	if ip == nil || ip.To4() == nil {
		return nil, nil, 0, fmt.Errorf("invalid IPv4 address %q", addr)
	}
	ip4 := ip.To4()
	prefix := 24
	if mask != "" {
		prefix = netmaskToPrefix(mask)
	}
	ipnet := &net.IPNet{IP: ip4.Mask(net.CIDRMask(prefix, 32)), Mask: net.CIDRMask(prefix, 32)}
	return ip4, ipnet, prefix, nil
}

func ipToUint32(ip net.IP) uint32 {
	ip4 := ip.To4()
	if ip4 == nil {
		return 0
	}
	return uint32(ip4[0])<<24 | uint32(ip4[1])<<16 | uint32(ip4[2])<<8 | uint32(ip4[3])
}

func uint32ToIP(v uint32) string {
	return fmt.Sprintf("%d.%d.%d.%d", byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func ipInList(ip net.IP, list []net.IP) bool {
	for _, x := range list {
		if x.Equal(ip) {
			return true
		}
	}
	return false
}

func netOverlaps(a, b *net.IPNet) bool {
	if a == nil || b == nil {
		return false
	}
	return a.Contains(b.IP) || b.Contains(a.IP)
}

func ipInNet(ip net.IP, n *net.IPNet) bool {
	return ip != nil && n != nil && n.Contains(ip)
}

func (a *analysis) collectUCIInterfaces(sections map[string]*uciSection) {
	// Deterministic section order: lan, private, guest, then alphabetical.
	names := make([]string, 0, len(sections))
	for name := range sections {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		rank := func(n string) int {
			switch n {
			case "lan":
				return 0
			case "private":
				return 1
			case "guest":
				return 2
			default:
				return 3
			}
		}
		if rank(names[i]) != rank(names[j]) {
			return rank(names[i]) < rank(names[j])
		}
		return names[i] < names[j]
	})

	for _, name := range names {
		sec := sections[name]
		if sec.Type != "interface" {
			continue
		}
		ipAddr := firstOpt(sec, "ipaddr")
		if ipAddr == "" {
			// DHCP/static interfaces without a configured address are not
			// local subnets; runtime addresses are collected separately.
			if gw := firstOpt(sec, "gateway"); gw != "" {
				a.upstreams = append(a.upstreams, upstreamNet{
					entry: Entry{Label: "Upstream / WAN", Role: "upstream", Interface: name, Device: firstOpt(sec, "device"), Gateway: gw, Source: "uci"},
					gw:    net.ParseIP(gw).To4(),
				})
			}
			continue
		}
		ip, ipnet, prefix, err := parseAddressWithMask(ipAddr, firstOpt(sec, "netmask"))
		if err != nil {
			continue
		}
		device := firstOpt(sec, "device")
		if device == "" {
			device = firstOpt(sec, "ifname")
		}
		if device == "" {
			switch name {
			case "lan":
				device = "br-lan"
			case "private":
				device = "br-private"
			}
		}
		role := "lan"
		label := "LAN"
		switch name {
		case "lan":
			role = "guest"
			label = "Guest / LAN"
		case "private":
			role = "management"
			label = "Management / private"
		case "guest":
			role = "guest"
			label = "Guest"
		}
		entry := Entry{
			Label:     label,
			Role:      role,
			Interface: name,
			Device:    device,
			Address:   fmt.Sprintf("%s/%d", ip.String(), prefix),
			CIDR:      ipnet.String(),
			Detail:    "Router address " + ip.String(),
			Source:    "uci",
		}
		if gw := firstOpt(sec, "gateway"); gw != "" {
			entry.Gateway = gw
		}
		if gw := net.ParseIP(entry.Gateway).To4(); gw != nil {
			a.upstreams = append(a.upstreams, upstreamNet{
				entry: Entry{Label: "Upstream / WAN", Role: "upstream", Interface: name, Device: device, CIDR: ipnet.String(), Gateway: gw.String(), Source: "uci"},
				nets:  []*net.IPNet{ipnet},
				gw:    gw,
			})
		}
		if role == "lan" && name != "lan" && name != "private" && name != "guest" {
			if strings.HasPrefix(device, "br-") {
				entry.Label = "Local network"
			} else {
				entry.Label = "Upstream / WAN"
				entry.Role = "upstream"
				a.upstreams = append(a.upstreams, upstreamNet{
					entry: entry,
					ips:   []net.IP{ip},
					nets:  []*net.IPNet{ipnet},
					gw:    net.ParseIP(entry.Gateway).To4(),
				})
				continue
			}
		}
		a.entries = append(a.entries, entry)
		a.locals = append(a.locals, localNet{entry: entry, ip: ip, net: ipnet, ipInt: ipToUint32(ip)})

		if ip6Raw := firstOpt(sec, "ip6addr"); ip6Raw != "" {
			ip6, n6, err := net.ParseCIDR(strings.TrimSpace(strings.SplitN(ip6Raw, " ", 2)[0]))
			if err == nil && ip6.To4() == nil {
				ones, _ := n6.Mask.Size()
				entry6 := Entry{
					Label: label, Role: role, Interface: name, Device: device,
					Address: fmt.Sprintf("%s/%d", ip6.String(), ones), CIDR: n6.String(),
					Detail: "Router IPv6 address " + ip6.String(), Source: "uci",
				}
				if gw6 := net.ParseIP(firstOpt(sec, "gateway")); gw6 != nil && gw6.To4() == nil {
					entry6.Gateway = gw6.String()
				}
				a.entries = append(a.entries, entry6)
				a.locals = append(a.locals, localNet{entry: entry6, ip: ip6, net: n6})
				if role == "lan" && name != "lan" && name != "private" && name != "guest" && !strings.HasPrefix(device, "br-") {
					entry6.Label = "Upstream / WAN"
					entry6.Role = "upstream"
					a.entries[len(a.entries)-1] = entry6
					a.locals = a.locals[:len(a.locals)-1]
					a.upstreams = append(a.upstreams, upstreamNet{entry: entry6, ips: []net.IP{ip6}, nets: []*net.IPNet{n6}, gw: net.ParseIP(entry6.Gateway)})
				}
			}
		}
	}
}

func (a *analysis) collectReservations(sections map[string]*uciSection) {
	sec := sections["address_plan"]
	if sec == nil {
		return
	}
	seen := map[string]bool{}
	add := func(kind, raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		key := kind + ":" + raw
		if seen[key] {
			return
		}
		seen[key] = true
		pr := parsedReservation{res: Reservation{Kind: kind, Value: raw}}
		switch kind {
		case "cidr":
			_, n, err := net.ParseCIDR(raw)
			if err != nil {
				pr.err = fmt.Errorf("invalid reserved CIDR %q", raw)
			} else {
				pr.net = n
			}
		case "gateway":
			ip := net.ParseIP(raw)
			if ip == nil {
				pr.err = fmt.Errorf("invalid reserved gateway %q", raw)
			} else {
				if ip4 := ip.To4(); ip4 != nil {
					ip = ip4
					pr.net = &net.IPNet{IP: ip, Mask: net.CIDRMask(32, 32)}
				} else {
					pr.net = &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)}
				}
				pr.ip = ip
			}
		}
		a.reservations = append(a.reservations, pr)
	}
	for _, v := range allOpts(sec, "reserved_cidr") {
		add("cidr", v)
	}
	for _, v := range allOpts(sec, "reserved_gateway") {
		add("gateway", v)
	}
}

func (a *analysis) collectRuntime(ipAddrOut, routeOut, ip6AddrOut, ip6RouteOut string, netCfg map[string]*uciSection) {
	// Device names owned by local (LAN/private/guest) networks must not be
	// mistaken for upstream uplinks.
	localDevices := map[string]bool{"lo": true}
	for _, sec := range netCfg {
		if sec.Type != "interface" {
			continue
		}
		name := ""
		for n, s := range netCfg {
			if s == sec {
				name = n
				break
			}
		}
		if name == "private" || name == "lan" || name == "guest" {
			dev := firstOpt(sec, "device")
			if dev == "" {
				dev = firstOpt(sec, "ifname")
			}
			if dev == "" && name == "lan" {
				dev = "br-lan"
			}
			if dev == "" && name == "private" {
				dev = "br-private"
			}
			if dev != "" {
				localDevices[dev] = true
			}
		}
	}
	localDevices["br-lan"] = true
	localDevices["br-private"] = true

	type runtimeAddr struct {
		iface string
		ip    net.IP
		cidr  string
		net   *net.IPNet
	}
	var runtime []runtimeAddr
	seenRuntime := map[string]bool{}
	for _, line := range strings.Split(ipAddrOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		iface := strings.TrimSuffix(fields[1], ":")
		iface = strings.SplitN(iface, "@", 2)[0]
		for i := 0; i < len(fields)-1; i++ {
			if fields[i] != "inet" && fields[i] != "inet6" {
				continue
			}
			ip, n, err := net.ParseCIDR(fields[i+1])
			if err != nil {
				break
			}
			if fields[i] == "inet6" && (ip.To4() != nil || ip.IsLinkLocalUnicast()) {
				break
			}
			ones, _ := n.Mask.Size()
			addr := ip.String()
			if ip4 := ip.To4(); ip4 != nil {
				addr = ip4.String()
				ip = ip4
			}
			cidrStr := fmt.Sprintf("%s/%d", addr, ones)
			if localDevices[iface] || iface == "lo" {
				break
			}
			key := iface + "|" + cidrStr
			if !seenRuntime[key] {
				seenRuntime[key] = true
				runtime = append(runtime, runtimeAddr{iface: iface, ip: ip, cidr: cidrStr, net: n})
			}
			break
		}
	}

	// IPv6 runtime uplinks (skip link-local and local bridge devices).
	for _, line := range strings.Split(ip6AddrOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		iface := strings.TrimSuffix(fields[1], ":")
		iface = strings.SplitN(iface, "@", 2)[0]
		for i := 0; i < len(fields)-1; i++ {
			if fields[i] != "inet6" {
				continue
			}
			ip, n, err := net.ParseCIDR(fields[i+1])
			if err != nil || ip.To4() != nil || ip.IsLinkLocalUnicast() {
				break
			}
			if localDevices[iface] || iface == "lo" {
				break
			}
			ones, _ := n.Mask.Size()
			cidrStr := fmt.Sprintf("%s/%d", ip.String(), ones)
			key := iface + "|" + cidrStr
			if !seenRuntime[key] {
				seenRuntime[key] = true
				entry := Entry{Label: "Upstream / WAN", Role: "upstream", Device: iface, Address: cidrStr, CIDR: n.String(), Detail: "Runtime IPv6 uplink " + iface, Source: "runtime"}
				a.entries = append(a.entries, entry)
				a.upstreams = append(a.upstreams, upstreamNet{entry: entry, ips: []net.IP{ip}, nets: []*net.IPNet{n}})
			}
			break
		}
	}

	defaultGW := net.IP(nil)
	defaultDev := ""
	for _, line := range strings.Split(routeOut, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "default" {
			continue
		}
		for i := 0; i < len(fields)-1; i++ {
			switch fields[i] {
			case "via":
				defaultGW = net.ParseIP(fields[i+1]).To4()
			case "dev":
				defaultDev = fields[i+1]
			}
		}
		if defaultGW != nil || defaultDev != "" {
			break
		}
	}

	// Attach default route gateway to matching runtime uplink, or synthesize
	// one when the gateway's interface has no IPv4 address row.
	matchedDefault := false
	for _, r := range runtime {
		gw := ""
		if defaultDev == r.iface && defaultGW != nil {
			gw = defaultGW.String()
			matchedDefault = true
		}
		entry := Entry{
			Label:   "Upstream / WAN",
			Role:    "upstream",
			Device:  r.iface,
			Address: r.cidr,
			CIDR:    r.net.String(),
			Gateway: gw,
			Detail:  "Runtime uplink " + r.iface,
			Source:  "runtime",
		}
		a.entries = append(a.entries, entry)
		a.upstreams = append(a.upstreams, upstreamNet{entry: entry, ips: []net.IP{r.ip}, nets: []*net.IPNet{r.net}, gw: net.ParseIP(gw).To4()})
	}
	if defaultGW != nil && !matchedDefault {
		entry := Entry{
			Label:   "Upstream / WAN",
			Role:    "upstream",
			Device:  defaultDev,
			Gateway: defaultGW.String(),
			Detail:  "Default route via " + defaultGW.String(),
			Source:  "runtime",
		}
		a.entries = append(a.entries, entry)
		a.upstreams = append(a.upstreams, upstreamNet{entry: entry, gw: defaultGW})
	}
}

func (a *analysis) collectDHCP(sections map[string]*uciSection, netCfg map[string]*uciSection) {
	// Deterministic section order.
	names := make([]string, 0, len(sections))
	for name := range sections {
		names = append(names, name)
	}
	sort.Strings(names)
	// Map network interface names to their static section names to resolve the
	// DHCP pool's base subnet.
	bySection := map[string]*uciSection{}
	for name, sec := range netCfg {
		if sec.Type == "interface" {
			bySection[name] = sec
		}
	}
	for _, name := range names {
		sec := sections[name]
		if sec.Type != "dhcp" {
			continue
		}
		network := firstOpt(sec, "interface")
		if network == "" {
			network = name
		}
		startStr := firstOpt(sec, "start")
		limitStr := firstOpt(sec, "limit")
		if startStr == "" && limitStr == "" {
			continue
		}
		start, _ := strconv.Atoi(startStr)
		limit, _ := strconv.Atoi(limitStr)
		if start < 0 {
			start = 0
		}
		leasetime := firstOpt(sec, "leasetime")
		detail := fmt.Sprintf("start %d, limit %d", start, limit)
		if leasetime != "" {
			detail += ", lease " + leasetime
		}
		entry := Entry{
			Label:     "DHCP pool",
			Role:      "dhcp",
			Interface: network,
			Device:    "",
			Detail:    detail,
			Source:    "uci",
		}
		var subnet *net.IPNet
		// Find the local subnet for this interface (by section name first, then
		// by any local net whose interface matches).
		for _, l := range a.locals {
			if l.entry.Interface == network {
				if l.net != nil {
					subnet = l.net
					entry.Device = l.entry.Device
				}
				break
			}
		}
		if subnet != nil && limit > 0 {
			base := ipToUint32(subnet.IP)
			startInt := base + uint32(start)
			endInt := startInt + uint32(limit) - 1
			ones, _ := subnet.Mask.Size()
			size := uint32(1) << uint(32-ones)
			broadcast := base + size - 1
			entry.Range = fmt.Sprintf("%s - %s", uint32ToIP(startInt), uint32ToIP(endInt))
			pool := dhcpPool{entry: entry, startInt: startInt, endInt: endInt, hasRange: true, netLabel: network, net: subnet}
			if endInt >= broadcast || startInt < base {
				a.addConflict(Conflict{
					Code:        "dhcp-outside-subnet",
					Severity:    "error",
					Message:     fmt.Sprintf("DHCP pool on %s (%s) extends outside its subnet %s", network, entry.Range, subnet.String()),
					Subjects:    []string{"dhcp:" + network, subnet.String()},
					Remediation: "Reduce dhcp." + name + ".start/limit so the pool fits inside the interface subnet",
				})
			}
			a.pools = append(a.pools, pool)
		} else {
			if subnet == nil {
				entry.Detail += " (no matching static subnet)"
			}
			a.pools = append(a.pools, dhcpPool{entry: entry})
		}
		a.entries = append(a.entries, entry)
	}
}

func (a *analysis) addConflict(c Conflict) {
	a.conflicts = append(a.conflicts, c)
}

func (a *analysis) detect() {
	// 1. Invalid reservations.
	for _, r := range a.reservations {
		if r.err != nil {
			a.addConflict(Conflict{
				Code:        "invalid-reservation",
				Severity:    "error",
				Message:     r.err.Error(),
				Subjects:    []string{"reserved:" + r.res.Value},
				Remediation: "Correct the value in uci tollgate.address_plan (reserved_cidr / reserved_gateway)",
			})
		}
	}
	// 2. Local subnets overlapping each other or duplicating gateways.
	for i := 0; i < len(a.locals); i++ {
		for j := i + 1; j < len(a.locals); j++ {
			li, lj := a.locals[i], a.locals[j]
			if netOverlaps(li.net, lj.net) {
				a.addConflict(Conflict{
					Code:        "local-subnet-overlap",
					Severity:    "error",
					Message:     fmt.Sprintf("%s subnet %s overlaps %s subnet %s", li.entry.Label, li.entry.CIDR, lj.entry.Label, lj.entry.CIDR),
					Subjects:    []string{li.entry.Interface, lj.entry.Interface},
					Remediation: "Give each bridge/network a distinct subnet",
				})
			}
			if li.ip.Equal(lj.ip) {
				a.addConflict(Conflict{
					Code:        "duplicate-gateway",
					Severity:    "error",
					Message:     fmt.Sprintf("Router address %s is assigned to both %s and %s", li.ip.String(), li.entry.Label, lj.entry.Label),
					Subjects:    []string{li.entry.Interface, lj.entry.Interface},
					Remediation: "Assign one unique router address per bridge",
				})
			}
		}
	}
	// 3. Local subnets vs upstream nets/gateways.
	for _, l := range a.locals {
		for _, u := range a.upstreams {
			overlap := false
			for _, un := range u.nets {
				if netOverlaps(l.net, un) {
					overlap = true
					break
				}
			}
			gwInside := ipInNet(u.gw, l.net)
			if !overlap && !gwInside {
				continue
			}
			code := "local-upstream-overlap"
			if l.entry.Role == "management" {
				code = "management-upstream-overlap"
			}
			upLabel := u.entry.CIDR
			if upLabel == "" {
				upLabel = u.entry.Gateway
			}
			if upLabel == "" {
				upLabel = u.entry.Device
			}
			msg := fmt.Sprintf("%s subnet %s overlaps upstream network %s", l.entry.Label, l.entry.CIDR, upLabel)
			if gwInside && u.gw != nil {
				msg = fmt.Sprintf("%s subnet %s contains upstream gateway %s", l.entry.Label, l.entry.CIDR, u.gw.String())
			}
			subjects := []string{l.entry.Interface}
			if u.entry.Device != "" {
				subjects = append(subjects, "upstream:"+u.entry.Device)
			} else {
				subjects = append(subjects, "upstream:"+upLabel)
			}
			a.addConflict(Conflict{
				Code:        code,
				Severity:    "error",
				Message:     msg,
				Subjects:    subjects,
				Remediation: "Choose a subnet outside the upstream range (pin management with: tollgate network private set-address <a.b.c.1/24>)",
			})
		}
		// 4. Local subnets vs reserved CIDRs / gateways.
		for _, r := range a.reservations {
			if r.err != nil {
				continue
			}
			switch r.res.Kind {
			case "cidr":
				if netOverlaps(l.net, r.net) {
					a.addConflict(Conflict{
						Code:        "reserved-range-overlap",
						Severity:    "error",
						Message:     fmt.Sprintf("%s subnet %s overlaps reserved range %s", l.entry.Label, l.entry.CIDR, r.res.Value),
						Subjects:    []string{l.entry.Interface, "reserved:" + r.res.Value},
						Remediation: "Move the subnet or adjust the reservation (uci tollgate.address_plan.reserved_cidr)",
					})
				}
			case "gateway":
				if ipInNet(r.ip, l.net) {
					a.addConflict(Conflict{
						Code:        "reserved-gateway-overlap",
						Severity:    "error",
						Message:     fmt.Sprintf("%s subnet %s contains reserved gateway %s", l.entry.Label, l.entry.CIDR, r.res.Value),
						Subjects:    []string{l.entry.Interface, "reserved:" + r.res.Value},
						Remediation: "Choose a subnet that does not contain the reserved gateway, or update the reservation",
					})
				}
			}
		}
	}
	// 5. DHCP pools vs other subnets / upstream / reservations.
	for _, p := range a.pools {
		if !p.hasRange {
			continue
		}
		for _, l := range a.locals {
			if l.net == nil || l.net.IP.To4() == nil || l.entry.Interface == p.entry.Interface {
				continue
			}
			if p.startInt <= ipToUint32(l.net.IP)+uint32(netSize(l.net)-1) && ipToUint32(l.net.IP) <= p.endInt {
				a.addConflict(Conflict{
					Code:        "dhcp-overlap",
					Severity:    "error",
					Message:     fmt.Sprintf("DHCP pool on %s (%s) overlaps %s subnet %s", p.entry.Interface, p.entry.Range, l.entry.Label, l.entry.CIDR),
					Subjects:    []string{"dhcp:" + p.entry.Interface, l.entry.Interface},
					Remediation: "Move the DHCP pool or give the networks distinct subnets",
				})
			}
		}
		for _, u := range a.upstreams {
			for _, un := range u.nets {
				if un == nil || un.IP.To4() == nil {
					continue
				}
				base := ipToUint32(un.IP)
				end := base + uint32(netSize(un)-1)
				if p.startInt <= end && base <= p.endInt {
					a.addConflict(Conflict{
						Code:        "dhcp-overlap",
						Severity:    "error",
						Message:     fmt.Sprintf("DHCP pool on %s (%s) overlaps upstream network %s", p.entry.Interface, p.entry.Range, un.String()),
						Subjects:    []string{"dhcp:" + p.entry.Interface, "upstream:" + un.String()},
						Remediation: "Move the DHCP pool away from the upstream subnet",
					})
				}
			}
		}
		for _, r := range a.reservations {
			if r.err != nil || r.net == nil || r.net.IP.To4() == nil {
				continue
			}
			switch r.res.Kind {
			case "cidr":
				base := ipToUint32(r.net.IP)
				end := base + uint32(netSize(r.net)-1)
				if p.startInt <= end && base <= p.endInt {
					a.addConflict(Conflict{
						Code:        "dhcp-overlap",
						Severity:    "error",
						Message:     fmt.Sprintf("DHCP pool on %s (%s) overlaps reserved range %s", p.entry.Interface, p.entry.Range, r.res.Value),
						Subjects:    []string{"dhcp:" + p.entry.Interface, "reserved:" + r.res.Value},
						Remediation: "Move the DHCP pool or adjust the reservation",
					})
				}
			case "gateway":
				v := ipToUint32(r.ip)
				if v >= p.startInt && v <= p.endInt {
					a.addConflict(Conflict{
						Code:        "dhcp-overlap",
						Severity:    "error",
						Message:     fmt.Sprintf("DHCP pool on %s (%s) includes reserved gateway %s", p.entry.Interface, p.entry.Range, r.res.Value),
						Subjects:    []string{"dhcp:" + p.entry.Interface, "reserved:" + r.res.Value},
						Remediation: "Move the DHCP pool or adjust the reservation",
					})
				}
			}
		}
	}
}

func netSize(n *net.IPNet) int {
	if n == nil {
		return 0
	}
	ones, bits := n.Mask.Size()
	if bits == 0 {
		return 0
	}
	return 1 << uint(bits-ones)
}

// Summary returns a short human-readable status line.
func (p Plan) Summary() string {
	if p.Clear {
		return "Address plan is clear: no address conflicts detected"
	}
	return fmt.Sprintf("Address plan has %d address conflict(s)", len(p.Conflicts))
}
