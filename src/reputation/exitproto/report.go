package exitproto

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/nbd-wtf/go-nostr"
)

const (
	// ReportT is the t tag of every report.
	ReportT = "fips-exit-report"
	// NamedT is the t tag of every name.
	NamedT = "fips-exit-named"
	// ReportLifetime is how long a report is kept from its date: 90 days.
	ReportLifetime = 90 * 86_400
	// Day is a day in seconds.
	Day = 86_400
	// Shown is how far back the reports a client shows go: 30 days.
	Shown = 30 * Day
	// MaxSkew is how far ahead of a reader's clock an event may be dated.
	MaxSkew = 600
	// NameProofPrefix is what a name's proof signs before the two keys.
	NameProofPrefix = "fips-exit-named-v1"
)

// Problem is what a report says went wrong.
type Problem string

const (
	ProblemUnreachable Problem = "unreachable"
	ProblemNotServed   Problem = "not-served"
	ProblemBroken      Problem = "broken"
	ProblemAdvertWrong Problem = "advert-wrong"
)

// ProblemOrder is the order problems are listed in a summary.
var ProblemOrder = []Problem{ProblemUnreachable, ProblemNotServed, ProblemBroken, ProblemAdvertWrong}

// ParseProblem maps the problem tag's word.
func ParseProblem(word string) (Problem, error) {
	for _, p := range ProblemOrder {
		if string(p) == word {
			return p, nil
		}
	}
	return "", fmt.Errorf("report: unknown problem %q", word)
}

// Report is a buyer's report of a problem with an exit.
type Report struct {
	Exit    [32]byte
	Problem Problem
	Tokens  []Token
}

// ReportDTag is the d tag of a report of exit.
func ReportDTag(exit [32]byte) string {
	return fmt.Sprintf("%s:%s", ReportT, hex.EncodeToString(exit[:]))
}

// ReadReport checks and reads a kind-30078 report event, dated at now.
func ReadReport(ev *nostr.Event, now uint64) (*Report, error) {
	if ev == nil {
		return nil, fmt.Errorf("report: event is nil")
	}
	if ev.Kind != 30078 {
		return nil, fmt.Errorf("report: kind %d, want 30078", ev.Kind)
	}
	if ev.Content != "" {
		return nil, fmt.Errorf("report: content is not empty")
	}
	ok, err := ev.CheckSignature()
	if err != nil || !ok {
		return nil, fmt.Errorf("report: bad signature")
	}
	tags := make([][]string, 0, len(ev.Tags))
	for _, tag := range ev.Tags {
		tags = append(tags, tag)
	}
	return ReadReportTags(tags, uint64(ev.CreatedAt), now)
}

// ReadReportTags checks and reads a report's tags dated createdAt, read at
// now. The caller has checked the kind, signature and empty content.
func ReadReportTags(tags [][]string, createdAt, now uint64) (*Report, error) {
	if createdAt > now+MaxSkew {
		return nil, fmt.Errorf("report: dated more than %d seconds ahead", MaxSkew)
	}
	var (
		d       string
		hasD    bool
		exit    [32]byte
		hasP    bool
		hasT    bool
		problem Problem
		hasProb bool
		expires uint64
		hasExp  bool
		tokens  []Token
		seen    = map[string]struct{}{}
	)
	for _, tag := range tags {
		switch {
		case len(tag) == 2 && tag[0] == "d" && !hasD:
			d, hasD = tag[1], true
		case len(tag) == 2 && tag[0] == "p" && !hasP:
			key, err := hex32(tag[1])
			if err != nil {
				return nil, fmt.Errorf("report: bad exit key: %w", err)
			}
			exit, hasP = key, true
		case len(tag) == 2 && tag[0] == "t" && tag[1] == ReportT && !hasT:
			hasT = true
		case len(tag) == 2 && tag[0] == "problem" && !hasProb:
			p, err := ParseProblem(tag[1])
			if err != nil {
				return nil, err
			}
			problem, hasProb = p, true
		case len(tag) == 4 && tag[0] == "token" && len(tokens) < MaxTokens:
			token, err := ParseToken(tag[1], tag[2], tag[3])
			if err != nil {
				return nil, err
			}
			dup := hex.EncodeToString(token.Key[:]) + ":" + hex.EncodeToString(token.Nonce[:])
			if _, ok := seen[dup]; ok {
				return nil, fmt.Errorf("report: token shown twice")
			}
			seen[dup] = struct{}{}
			tokens = append(tokens, token)
		case len(tag) == 2 && tag[0] == "expiration" && !hasExp:
			n, err := parseNumber(tag[1], 20)
			if err != nil {
				return nil, fmt.Errorf("report: bad expiration %q", tag[1])
			}
			expires, hasExp = n, true
		default:
			return nil, fmt.Errorf("report: unexpected tag %q", tag[0])
		}
	}
	if !hasD || !hasP || !hasT || !hasProb || !hasExp {
		return nil, fmt.Errorf("report: missing d, p, t, problem or expiration")
	}
	if len(tokens) == 0 || len(tokens) > MaxTokens {
		return nil, fmt.Errorf("report: %d tokens, want 1..%d", len(tokens), MaxTokens)
	}
	if expires != createdAt+ReportLifetime {
		return nil, fmt.Errorf("report: expiration is not its date's")
	}
	if expires <= now {
		return nil, fmt.Errorf("report: expired")
	}
	if d != ReportDTag(exit) {
		return nil, fmt.Errorf("report: d tag does not name the exit")
	}
	return &Report{Exit: exit, Problem: problem, Tokens: tokens}, nil
}

// Weight is what a report weighs as signed by author, in sat: the
// denominations of its tokens that check against a certificate of any period,
// each token once. A token of one of the exit's keys that does not check makes
// the whole report weigh nothing; a token of a key the reader does not have
// counts for nothing.
func (r *Report) Weight(author [32]byte, certificates []*Certificate) uint64 {
	return r.weight(author, certificates, false)
}

// ShownWeight is what a reader shows: as Weight, but nothing at all where a
// token of one of the exit's keys does not check. A buyer's tokens all check;
// one that does not is forged, and the report with it.
func (r *Report) ShownWeight(author [32]byte, certificates []*Certificate) uint64 {
	return r.weight(author, certificates, true)
}

func (r *Report) weight(author [32]byte, certificates []*Certificate, strict bool) uint64 {
	keys := keyMap(certificates)
	seen := make(map[string]struct{})
	var weight uint64
	for _, token := range r.Tokens {
		key, ok := keys[token.Key]
		if !ok {
			continue
		}
		if !VerifyToken(r.Exit, author, key, token) {
			if strict {
				return 0
			}
			continue
		}
		id := hex.EncodeToString(token.Key[:]) + ":" + hex.EncodeToString(token.Nonce[:])
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		weight += key.Sat
	}
	return weight
}

func keyMap(certificates []*Certificate) map[[32]byte]*Key {
	keys := make(map[[32]byte]*Key)
	for _, cert := range certificates {
		for _, key := range cert.Keys {
			keys[key.ID] = key
		}
	}
	return keys
}

// ReadReportEvent is a report read from its event: its author (the report
// key), date and id, for the newest of an author to replace the others.
type ReadReportEvent struct {
	Author    [32]byte
	CreatedAt uint64
	ID        [32]byte
	Report    *Report
}

// Summary is what an exit's reports come to.
type Summary struct {
	Count     int             `json:"count"`
	Sat       uint64          `json:"sat"`
	ByProblem map[Problem]int `json:"by_problem"`
	Authors   [][32]byte      `json:"-"`
}

// SummaryOf counts the reports of exit at now, from the last Shown days, the
// newest of each report key, that weigh anything. Certificates are the exit's
// own, of any period.
func SummaryOf(exit [32]byte, reports []ReadReportEvent, certificates []*Certificate, now uint64) Summary {
	newest := make(map[[32]byte]ReadReportEvent)
	for _, read := range reports {
		if read.Report == nil || read.Report.Exit != exit {
			continue
		}
		kept, ok := newest[read.Author]
		if !ok || newer(read, kept) {
			newest[read.Author] = read
		}
	}
	summary := Summary{ByProblem: make(map[Problem]int)}
	for _, read := range newest {
		if read.CreatedAt+Shown <= now {
			continue
		}
		weight := read.Report.ShownWeight(read.Author, certificates)
		if weight == 0 {
			continue
		}
		summary.Count++
		summary.Sat += weight
		summary.Authors = append(summary.Authors, read.Author)
		summary.ByProblem[read.Report.Problem]++
	}
	return summary
}

// newer reports whether a replaces b: the later date, or the same date and
// the lower id.
func newer(a, b ReadReportEvent) bool {
	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt > b.CreatedAt
	}
	return strings.Compare(hex.EncodeToString(a.ID[:]), hex.EncodeToString(b.ID[:])) < 0
}

// Problems returns the summary's problems, the most said first, then in
// ProblemOrder.
func (s Summary) Problems() []Problem {
	out := make([]Problem, 0, len(s.ByProblem))
	for p := range s.ByProblem {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if s.ByProblem[out[i]] != s.ByProblem[out[j]] {
			return s.ByProblem[out[i]] > s.ByProblem[out[j]]
		}
		return problemIndex(out[i]) < problemIndex(out[j])
	})
	return out
}

func problemIndex(p Problem) int {
	for i, candidate := range ProblemOrder {
		if candidate == p {
			return i
		}
	}
	return len(ProblemOrder)
}

// Name is a reporter's name put to a report.
type Name struct {
	Report [32]byte
	Exit   [32]byte
	Proof  [64]byte
}

// ReadName checks and reads a kind-30078 name event.
func ReadName(ev *nostr.Event) (*Name, error) {
	if ev == nil || ev.Kind != 30078 || ev.Content != "" {
		return nil, fmt.Errorf("name: not a kind-30078 empty event")
	}
	ok, err := ev.CheckSignature()
	if err != nil || !ok {
		return nil, fmt.Errorf("name: bad signature")
	}
	tags := make([][]string, 0, len(ev.Tags))
	for _, tag := range ev.Tags {
		tags = append(tags, tag)
	}
	return ReadNameTags(tags)
}

// ReadNameTags checks and reads a name's tags. The caller has checked the
// kind, signature and empty content.
func ReadNameTags(tags [][]string) (*Name, error) {
	var (
		d     string
		hasD  bool
		exit  [32]byte
		hasP  bool
		hasT  bool
		a     string
		hasA  bool
		proof [64]byte
		hasPr bool
	)
	for _, tag := range tags {
		switch {
		case len(tag) == 2 && tag[0] == "d" && !hasD:
			d, hasD = tag[1], true
		case len(tag) == 2 && tag[0] == "p" && !hasP:
			key, err := hex32(tag[1])
			if err != nil {
				return nil, err
			}
			exit, hasP = key, true
		case len(tag) == 2 && tag[0] == "t" && tag[1] == NamedT && !hasT:
			hasT = true
		case len(tag) == 2 && tag[0] == "a" && !hasA:
			a, hasA = tag[1], true
		case len(tag) == 2 && tag[0] == "proof" && !hasPr:
			raw, err := hex.DecodeString(tag[1])
			if err != nil || len(raw) != 64 {
				return nil, fmt.Errorf("name: proof is not 64 hex bytes")
			}
			copy(proof[:], raw)
			hasPr = true
		default:
			return nil, fmt.Errorf("name: unexpected tag %q", tag[0])
		}
	}
	if !hasD || !hasP || !hasT || !hasA || !hasPr {
		return nil, fmt.Errorf("name: missing d, p, t, a or proof")
	}
	report, err := parseNamedReportD(d)
	if err != nil {
		return nil, err
	}
	wantA := fmt.Sprintf("30078:%s:%s", hex.EncodeToString(report[:]), ReportDTag(exit))
	if a != wantA {
		return nil, fmt.Errorf("name: a tag does not address this report")
	}
	return &Name{Report: report, Exit: exit, Proof: proof}, nil
}

func parseNamedReportD(d string) ([32]byte, error) {
	prefix := NamedT + ":"
	if !strings.HasPrefix(d, prefix) {
		return [32]byte{}, fmt.Errorf("name: d tag is not a name")
	}
	return hex32(strings.TrimPrefix(d, prefix))
}

// Verify checks the proof: the report key's BIP-340 signature of the
// reporter's key and the exit's key.
func (n *Name) Verify(reporter [32]byte) bool {
	digest := NameDigest(reporter, n.Exit)
	pub, err := schnorr.ParsePubKey(n.Report[:])
	if err != nil {
		return false
	}
	sig, err := schnorr.ParseSignature(n.Proof[:])
	if err != nil {
		return false
	}
	return sig.Verify(digest[:], pub)
}

// NameDigest is what a name's proof signs.
func NameDigest(reporter, exit [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte(NameProofPrefix))
	h.Write(reporter[:])
	h.Write(exit[:])
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}
