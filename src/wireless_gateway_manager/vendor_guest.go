package wireless_gateway_manager

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/sirupsen/logrus"
)

// AdvertisementFromSignedEvent parses the fields the pre-association vendor
// IE hint carries out of the signed kind-10021 event served on :2121. The IE
// remains an unsigned hint: the signed event is the authority for price,
// mint, and pubkey, and a failed parse must not block the portal.
func AdvertisementFromSignedEvent(raw []byte) (TollGateAdvertisement, error) {
	var event struct {
		Kind    int        `json:"kind"`
		Pubkey  string     `json:"pubkey"`
		Content string     `json:"content"`
		Tags    [][]string `json:"tags"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return TollGateAdvertisement{}, fmt.Errorf("parse signed advertisement: %w", err)
	}
	if event.Kind != 10021 {
		return TollGateAdvertisement{}, fmt.Errorf("advertisement kind %d, want 10021", event.Kind)
	}
	adv := TollGateAdvertisement{Version: 1, HasInternet: true}
	if pk, err := hex.DecodeString(strings.TrimSpace(event.Pubkey)); err == nil && len(pk) > 0 {
		adv.Pubkey = pk
	}
	for _, tag := range event.Tags {
		if len(tag) < 2 {
			continue
		}
		switch tag[0] {
		case "step_size":
			var v uint64
			if _, err := fmt.Sscanf(tag[1], "%d", &v); err == nil && v > 0 && v <= 0xffff {
				adv.StepSize = uint16(v)
			}
		case "price_per_step":
			// price_per_step cashu <price> <unit> <mint> [min_purchase_steps]
			if len(tag) >= 5 {
				var v uint64
				if _, err := fmt.Sscanf(tag[2], "%d", &v); err == nil && v > 0 && v <= 0xffff {
					adv.PricePerStep = uint16(v)
				}
				if adv.MintURL == "" {
					adv.MintURL = tag[4]
				}
			}
		}
	}
	return adv, nil
}

type uciSection struct {
	name    string
	options map[string]string
}

func (c *Connector) wirelessIfaces() ([]uciSection, error) {
	out, err := c.ExecuteUCI("show", "wireless")
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	var sections []uciSection
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), "'\"")
		if !strings.HasPrefix(key, "wireless.") {
			continue
		}
		rest := strings.TrimPrefix(key, "wireless.")
		if !strings.Contains(rest, ".") {
			if val == "wifi-iface" {
				index[rest] = len(sections)
				sections = append(sections, uciSection{name: rest, options: map[string]string{}})
			}
			continue
		}
		dot := strings.IndexByte(rest, '.')
		sec, opt := rest[:dot], rest[dot+1:]
		if i, ok := index[sec]; ok {
			sections[i].options[opt] = val
		}
	}
	return sections, nil
}

func isGuestSection(sec uciSection) bool {
	if sec.options["mode"] != "ap" {
		return false
	}
	name := strings.TrimSpace(sec.options["name"])
	network := strings.TrimSpace(sec.options["network"])
	if strings.HasPrefix(sec.name, "private_radio") || network == "private" {
		return false
	}
	return sec.name == "tollgate" || sec.name == "tollgate_2g_open" || sec.name == "tollgate_5g_open" ||
		name == "tollgate" || name == "tollgate_2g_open" || name == "tollgate_5g_open" ||
		(network != "" && network != "private" && (network == "tollgate" || strings.HasPrefix(network, "tollgate_")))
}

func isPrivateSection(sec uciSection) bool {
	return strings.HasPrefix(sec.name, "private_radio") || strings.TrimSpace(sec.options["network"]) == "private"
}

// stripTollGateVendorIE removes any previous TollGate element from a UCI
// vendor_elements hex string, preserving foreign elements byte-for-byte.
func stripTollGateVendorIE(rawHex string) (string, error) {
	rawHex = strings.ReplaceAll(strings.TrimSpace(rawHex), ":", "")
	rawHex = strings.ReplaceAll(rawHex, " ", "")
	if rawHex == "" {
		return "", nil
	}
	b, err := hex.DecodeString(rawHex)
	if err != nil {
		return "", fmt.Errorf("invalid vendor_elements hex: %w", err)
	}
	var kept []byte
	for off := 0; off+2 <= len(b); {
		elemID := b[off]
		l := int(b[off+1])
		if off+2+l > len(b) {
			return "", fmt.Errorf("truncated vendor element at offset %d", off)
		}
		ie := b[off : off+2+l]
		ours := elemID == 0xDD && l >= 4 && fmt.Sprintf("%02x%02x%02x", ie[2], ie[3], ie[4]) == tollgateOUI && ie[5] == tollgateElemTypeByte
		if !ours {
			kept = append(kept, ie...)
		}
		off += 2 + l
	}
	return hex.EncodeToString(kept), nil
}

// GuestAPTarget is one hostapd interface resolved as a TollGate guest AP.
type GuestAPTarget struct {
	Interface string
	Section   string
	SSID      string
}

// resolveGuestTargets maps guest UCI sections to hostapd ubus interface names.
// Explicit ifname matches are preferred; when OpenWrt did not persist ifname,
// the interface's own get_status ssid is matched against the guest/private UCI
// SSIDs. If neither signal can resolve any interface, fallbackAll is true so
// the caller can preserve the pre-existing "apply to hostapd" behaviour rather
// than silently never advertising; production logs that limitation.
func (v *VendorElementProcessor) resolveGuestTargets(hostapdIfaces []string) (targets []GuestAPTarget, sectionByIface map[string]uciSection, fallbackAll bool) {
	sections, err := v.connector.wirelessIfaces()
	if err != nil || len(sections) == 0 {
		return nil, nil, true
	}
	guestIf := map[string]uciSection{}
	privateIf := map[string]bool{}
	guestSSIDs := map[string][]uciSection{}
	privateSSIDs := map[string]bool{}
	for _, s := range sections {
		if isGuestSection(s) {
			if ifn := strings.TrimSpace(s.options["ifname"]); ifn != "" {
				guestIf[ifn] = s
			}
			if ssid := strings.TrimSpace(s.options["ssid"]); ssid != "" {
				guestSSIDs[ssid] = append(guestSSIDs[ssid], s)
			}
		}
		if isPrivateSection(s) {
			if ifn := strings.TrimSpace(s.options["ifname"]); ifn != "" {
				privateIf[ifn] = true
			}
			if ssid := strings.TrimSpace(s.options["ssid"]); ssid != "" {
				privateSSIDs[ssid] = true
			}
		}
	}
	sectionByIface = map[string]uciSection{}
	for _, full := range hostapdIfaces {
		suffix := strings.TrimPrefix(full, "hostapd.")
		if sec, ok := guestIf[suffix]; ok {
			targets = append(targets, GuestAPTarget{Interface: full, Section: sec.name, SSID: sec.options["ssid"]})
			sectionByIface[full] = sec
			continue
		}
		if privateIf[suffix] {
			continue
		}
	}
	if len(targets) > 0 {
		return targets, sectionByIface, false
	}
	// No explicit ifname matched. Try get_status ssid matching; if that works
	// for even one interface, use it and skip private/unmatched interfaces.
	statusResolved := false
	for _, full := range hostapdIfaces {
		out, err := v.connector.ExecuteUbus("call", full, "get_status")
		if err != nil {
			continue
		}
		var st struct {
			SSID string `json:"ssid"`
			Phy  string `json:"phy"`
		}
		if json.Unmarshal([]byte(out), &st) != nil || st.SSID == "" {
			continue
		}
		if privateSSIDs[st.SSID] {
			continue
		}
		if candidates := guestSSIDs[st.SSID]; len(candidates) > 0 {
			// Two guest APs often share one SSID (2.4 + 5 GHz). Match the
			// hostapd status phy ("phy0") to the UCI device ("radio0") so both
			// sections are persisted, not whichever map entry won last.
			chosen := candidates[0]
			for _, c := range candidates {
				dev := strings.TrimSpace(c.options["device"])
				if st.Phy != "" && strings.HasSuffix(st.Phy, strings.TrimPrefix(dev, "radio")) {
					chosen = c
					break
				}
			}
			targets = append(targets, GuestAPTarget{Interface: full, Section: chosen.name, SSID: st.SSID})
			sectionByIface[full] = chosen
			statusResolved = true
		}
	}
	if statusResolved {
		return targets, sectionByIface, false
	}
	return nil, sectionByIface, true
}

// SetGuestAPVendorElements persists the merged elements into the guest AP UCI
// sections and applies them at runtime to guest hostapd interfaces only. The
// private management AP is never written. On a host where guest targets cannot
// be resolved (unit-test host with no UCI), it falls back to the legacy
// SetLocalAPVendorElements behaviour and logs that the guest-only filter was
// unavailable.
func (v *VendorElementProcessor) SetGuestAPVendorElements(elements map[string]string) error {
	if v.disabled {
		logger.Debug("SetGuestAPVendorElements: vendor-IE discovery disabled; not writing")
		return nil
	}
	v.loadConfiguredVendorElements()
	output, err := v.connector.ExecuteUbus("list")
	if err != nil {
		return fmt.Errorf("ubus list failed, cannot determine hostapd interfaces: %w", err)
	}
	var hostapdIfaces []string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "hostapd.") {
			hostapdIfaces = append(hostapdIfaces, line)
		}
	}
	if len(hostapdIfaces) == 0 {
		logger.Warn("SetGuestAPVendorElements: no hostapd interfaces found")
		return nil
	}
	targets, sectionByIface, fallbackAll := v.resolveGuestTargets(hostapdIfaces)
	if fallbackAll {
		logger.Warn("SetGuestAPVendorElements: could not map guest UCI sections to hostapd interfaces; applying to all hostapd interfaces as before (guest-only filtering unavailable)")
		return v.SetLocalAPVendorElements(elements)
	}
	if len(targets) == 0 {
		logger.Warn("SetGuestAPVendorElements: no guest hostapd interfaces resolved; private AP left untouched")
		return nil
	}

	// Persist per guest section, preserving existing foreign elements and
	// replacing only our own previous IE.
	persisted := map[string]bool{}
	for _, t := range targets {
		sec := sectionByIface[t.Interface]
		if sec.name == "" || persisted[sec.name] {
			continue
		}
		prev, err := v.connector.ExecuteUCI("get", "wireless."+sec.name+".vendor_elements")
		if err != nil {
			prev = ""
		}
		foreign, err := stripTollGateVendorIE(prev)
		if err != nil {
			logger.WithError(err).WithField("section", sec.name).Warn("SetGuestAPVendorElements: keeping existing vendor_elements unparsed; not overwriting")
			continue
		}
		merged := mergeElementsHex(foreign, elements)
		persisted[sec.name] = true
		if _, err := v.connector.ExecuteUCI("set", "wireless."+sec.name+".vendor_elements="+merged); err != nil {
			return fmt.Errorf("persist vendor_elements on %s: %w", sec.name, err)
		}
	}
	if len(persisted) > 0 {
		if _, err := v.connector.ExecuteUCI("commit", "wireless"); err != nil {
			return fmt.Errorf("commit wireless vendor_elements: %w", err)
		}
	}

	// Apply the merged payload to the resolved guest interfaces only.
	merged := make(map[string]string, len(v.foreignElements)+len(elements))
	for k, val := range v.foreignElements {
		merged[k] = val
	}
	for k, val := range elements {
		merged[k] = val
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	combined := ""
	for _, k := range keys {
		combined += merged[k]
	}
	payload, _ := json.Marshal(map[string]string{"vendor_elements": combined})
	var attempted, failed int
	for _, t := range targets {
		attempted++
		if _, err := v.connector.ExecuteUbus("call", t.Interface, "set_vendor_elements", string(payload)); err != nil {
			failed++
			logger.WithError(err).WithField("interface", t.Interface).Warn("SetGuestAPVendorElements: set_vendor_elements failed")
			continue
		}
		// hostapd's runtime setter changes the in-memory element set, but does
		// not necessarily rebuild the beacon/probe-response template on every
		// driver. Force that rebuild explicitly. This is guest-only: the private
		// management AP is never selected by resolveGuestTargets.
		if _, err := v.connector.ExecuteUbus("call", t.Interface, "update_beacon"); err != nil {
			failed++
			logger.WithError(err).WithField("interface", t.Interface).Warn("SetGuestAPVendorElements: update_beacon failed")
		}
	}
	if attempted > 0 && failed == attempted {
		return fmt.Errorf("failed to set vendor elements on all %d guest hostapd interface(s)", attempted)
	}
	if v.applied == nil {
		v.applied = map[string]string{}
	}
	for k, val := range merged {
		v.applied[k] = val
	}
	if failed > 0 {
		return fmt.Errorf("set vendor elements on %d of %d guest hostapd interface(s)", attempted-failed, attempted)
	}
	return nil
}

func mergeElementsHex(foreignHex string, elements map[string]string) string {
	merged := map[string]string{}
	if foreignHex != "" {
		merged["foreign"] = foreignHex
	}
	for k, val := range elements {
		merged[k] = val
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(merged[k])
	}
	return b.String()
}

// EmitTollGateVendorIE encodes the advertisement and pushes it to guest
// hostapd interfaces (persisting guest-only UCI vendor_elements). It is a
// no-op when vendor-IE discovery is disabled. A nil processor is inert.
func EmitTollGateVendorIE(processor *VendorElementProcessor, adv TollGateAdvertisement) error {
	if processor == nil || processor.disabled {
		return nil
	}
	ieHex, truncated, err := EncodeTollGateVendorIE(adv)
	if err != nil {
		return fmt.Errorf("failed to encode vendor IE: %w", err)
	}
	if truncated {
		logger.WithFields(logrus.Fields{
			"mint_url_len": len(adv.MintURL),
			"pubkey_len":   len(adv.Pubkey),
		}).Warn("EmitTollGateVendorIE: body exceeded the 255-byte cap — mint TLV dropped; the signed advertisement on :2121 remains authoritative")
	}
	elements := map[string]string{"tollgate": ieHex}
	return processor.SetGuestAPVendorElements(elements)
}
