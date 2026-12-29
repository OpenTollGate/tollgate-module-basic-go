package wireless_gateway_manager

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// advisoriesJSON is the shipped firmware-risk advisory table. It is embedded so
// that a router without internet access can still explain what it found; the
// table travels with the release and is reviewed like any other constant.
//
//go:embed advisories.json
var advisoriesJSON []byte

// BasisOUI is the only hint basis implemented today: the vendor prefix of the
// BSSID. It identifies the vendor, never the firmware. Anything stronger
// (a WPS model attribute from a probe response, a management-frame
// fingerprint) would be a new basis with its own evidence rules, and none of
// them may be inferred from a beacon alone.
const BasisOUI = "oui"

// FirmwareAdvisory is one row of advisories.json.
type FirmwareAdvisory struct {
	ID               string   `json:"id"`
	Vendor           string   `json:"vendor"`
	LikelyDriver     string   `json:"likely_driver"`
	AffectedVersions string   `json:"affected_versions"`
	FixedVersions    string   `json:"fixed_versions"`
	AdvisoryURL      string   `json:"advisory_url"`
	OpenWrtURL       string   `json:"openwrt_url"`
	OUIs             []string `json:"ouis"`
	Confidence       string   `json:"confidence"`
	Source           string   `json:"source"`
}

type advisoryFile struct {
	Version    int                `json:"version"`
	Updated    string             `json:"updated"`
	Note       string             `json:"note"`
	Advisories []FirmwareAdvisory `json:"advisories"`
}

// FirmwareRisk is the operator-facing hint attached to a scan result. It is
// advisory text plus links: nothing here changes selection, pricing, or access,
// and nothing is sent to a third party to obtain it.
type FirmwareRisk struct {
	ID               string `json:"id"`
	Vendor           string `json:"vendor"`
	LikelyDriver     string `json:"likely_driver"`
	AffectedVersions string `json:"affected_versions"`
	FixedVersions    string `json:"fixed_versions"`
	AdvisoryURL      string `json:"advisory_url"`
	OpenWrtURL       string `json:"openwrt_url"`
	Confidence       string `json:"confidence"`
	Basis            string `json:"basis"`
}

// AdvisoryLine is the one-line rendering an operator sees. It is worded as a
// likelihood, because that is all an OUI match supports.
func (r *FirmwareRisk) AdvisoryLine() string {
	if r == nil {
		return ""
	}
	return fmt.Sprintf(
		"likely %s firmware on this %s AP (%s), basis %s: %s — advisory %s, OpenWrt %s",
		r.LikelyDriver, r.Vendor, r.Confidence, r.Basis,
		r.AffectedVersions, r.AdvisoryURL, r.OpenWrtURL,
	)
}

var (
	advisoryOnce  sync.Once
	advisoryIndex map[string]FirmwareAdvisory
)

// parseAdvisories validates the table at load time. Duplicate OUI claims are
// refused rather than silently resolved by map order: two vendors claiming one
// prefix means the table is wrong, and the caller must see that.
func parseAdvisories(data []byte) ([]FirmwareAdvisory, error) {
	var f advisoryFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse advisories: %w", err)
	}
	if f.Version <= 0 {
		return nil, fmt.Errorf("parse advisories: version must be positive")
	}
	if len(f.Advisories) == 0 {
		return nil, fmt.Errorf("parse advisories: no rows")
	}
	return f.Advisories, nil
}

func buildAdvisoryIndex(rows []FirmwareAdvisory) (map[string]FirmwareAdvisory, error) {
	idx := make(map[string]FirmwareAdvisory, len(rows))
	for _, row := range rows {
		if row.AdvisoryURL == "" || row.OpenWrtURL == "" {
			return nil, fmt.Errorf("advisory %q: advisory_url and openwrt_url are required", row.ID)
		}
		if row.Confidence == "" {
			return nil, fmt.Errorf("advisory %q: confidence is required", row.ID)
		}
		if len(row.OUIs) == 0 {
			return nil, fmt.Errorf("advisory %q: no OUIs", row.ID)
		}
		for _, raw := range row.OUIs {
			oui := NormalizeOUI(raw)
			if oui == "" {
				return nil, fmt.Errorf("advisory %q: invalid OUI %q", row.ID, raw)
			}
			if other, dup := idx[oui]; dup {
				return nil, fmt.Errorf("advisory %q: OUI %s already claimed by %q", row.ID, oui, other.ID)
			}
			idx[oui] = row
		}
	}
	return idx, nil
}

// advisoryLookup returns the OUI index, or an empty index when the embedded
// table is unreadable. A malformed table must not panic a router daemon; the
// contract test is what keeps the table honest.
func advisoryLookup() map[string]FirmwareAdvisory {
	advisoryOnce.Do(func() {
		rows, err := parseAdvisories(advisoriesJSON)
		if err != nil {
			advisoryIndex = map[string]FirmwareAdvisory{}
			return
		}
		idx, err := buildAdvisoryIndex(rows)
		if err != nil {
			advisoryIndex = map[string]FirmwareAdvisory{}
			return
		}
		advisoryIndex = idx
	})
	return advisoryIndex
}

// NormalizeOUI returns the uppercased "AA:BB:CC" vendor prefix of a BSSID, or
// "" when the input does not carry three valid octets. It accepts colon-,
// hyphen- and bare-hex spellings because scan tools disagree.
func NormalizeOUI(bssid string) string {
	s := strings.TrimSpace(bssid)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "-", ":")

	var octets []string
	if strings.Contains(s, ":") {
		octets = strings.Split(s, ":")
	} else {
		if len(s) < 6 {
			return ""
		}
		octets = []string{s[0:2], s[2:4], s[4:6]}
	}
	if len(octets) < 3 {
		return ""
	}
	for _, o := range octets[:3] {
		if len(o) != 2 {
			return ""
		}
		if _, err := strconv.ParseUint(o, 16, 8); err != nil {
			return ""
		}
	}
	return strings.ToUpper(octets[0] + ":" + octets[1] + ":" + octets[2])
}

// AssessRisk answers "does this AP look like it might run a driver family with
// a published advisory?" from the scan record alone. It is pure: no I/O, no
// sockets, no frames, no third-party lookup. An OUI match is a heuristic, so
// the result is worded as a likelihood and carries its basis.
//
// TollGate peers are excluded on purpose: a peer runs OpenWrt, which is the
// documented remediation for the mt_wifi family, not an instance of the risk.
func AssessRisk(n NetworkInfo) *FirmwareRisk {
	if n.IsTollGate {
		return nil
	}
	oui := NormalizeOUI(n.BSSID)
	if oui == "" {
		return nil
	}
	row, ok := advisoryLookup()[oui]
	if !ok {
		return nil
	}
	return &FirmwareRisk{
		ID:               row.ID,
		Vendor:           row.Vendor,
		LikelyDriver:     row.LikelyDriver,
		AffectedVersions: row.AffectedVersions,
		FixedVersions:    row.FixedVersions,
		AdvisoryURL:      row.AdvisoryURL,
		OpenWrtURL:       row.OpenWrtURL,
		Confidence:       row.Confidence,
		Basis:            BasisOUI,
	}
}
