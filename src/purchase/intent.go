// Package purchase wraps an external buy tool without ever risking a second
// spend for one intent.
//
// The rule this package enforces is narrow and absolute:
//
//	A hard timeout is not a failure. It is an unknown, and an unknown is
//	resolved by asking, never by buying again.
//
// The existing tool (fips-exit-pay) already refuses to spend the same token
// twice and reports "not-yet", "try-again" and "under-way" as waiting states
// with exit code 3. This package relies on that property but does not assume
// it blindly: the intent is written to durable storage before the tool is
// invoked, so a crash between the write and the call leaves a recoverable
// record rather than a lost token.
package purchase

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// State is the lifecycle of one purchase intent. The zero value is
// StateUnknown, which is deliberately not a "safe to retry" state.
type State string

const (
	// StateUnknown means the record exists but its outcome was never learned.
	StateUnknown State = ""
	// StateReserved means intent is durable and the tool has not answered.
	StateReserved State = "reserved"
	// StateSettled means the exit confirmed a paid package.
	StateSettled State = "settled"
	// StateRefused means the exit said no and nothing was spent.
	StateRefused State = "refused"
	// StateReconcile means an answer was lost; the token's fate must be asked.
	StateReconcile State = "reconcile"
)

// Intent is the durable record written before the buy tool runs.
type Intent struct {
	// ID is derived from the token identity, not from time, so the same token
	// retried is the same intent rather than a second purchase.
	ID string `json:"id"`
	// TokenDigest is a hash of the token. The token itself is never stored
	// here: this record must stay safe to read and to ship to support.
	TokenDigest string `json:"token_digest"`
	// ExitNpub is the exit the intent is against.
	ExitNpub string `json:"exit_npub"`
	// Package is the package id.
	Package string `json:"package"`
	// MintURL and Unit are bounds the exit must accept.
	MintURL string `json:"mint_url"`
	Unit    string `json:"unit"`
	// PriceSat is the price observed at reservation time.
	PriceSat int64 `json:"price_sat"`
	// CreatedAt is when the intent became durable.
	CreatedAt time.Time `json:"created_at"`
	// State is the last known state.
	State State `json:"state"`
	// Attempts counts tool invocations, so a runaway loop is visible.
	Attempts int `json:"attempts"`
	// LastError is the last tool message, redacted by the caller.
	LastError string `json:"last_error,omitempty"`
	// SettledAt is when a settlement was confirmed.
	SettledAt *time.Time `json:"settled_at,omitempty"`
}

// DigestOf returns the stable identity of a token.
//
// It must not be a hash of the raw bytes. A Cashu token is JSON, and JSON key
// order, whitespace and the order of a `proofs` array are not semantic: the
// same money can arrive re-serialised by a different wallet and would then
// look like a different token, defeating the double-spend guard. Instead the
// document is canonicalised — keys sorted, whitespace removed, proofs sorted
// by a stable key — and the hash is taken over that.
//
// A body that is not JSON is hashed as-is, which is still stable. Two
// different non-JSON bodies do not collide, so the guard degrades to
// byte identity rather than to nothing.
func DigestOf(token []byte) string {
	sum := sha256.Sum256(canonicalBytes(token))
	return hex.EncodeToString(sum[:])
}

// canonicalBytes returns a deterministic encoding of a JSON token, or the
// input unchanged when it is not JSON.
func canonicalBytes(token []byte) []byte {
	trimmed := bytes.TrimSpace(token)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return token
	}
	var doc map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return token
	}
	// A trailing second document means this is not one token.
	if dec.More() {
		return token
	}
	for k, v := range doc {
		if k == "proofs" {
			doc[k] = canonicalProofs(v)
			continue
		}
		doc[k] = canonicalValue(v)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return token
	}
	return out
}

// canonicalProofs sorts a proofs array so proof order cannot change identity.
//
// Each proof is canonicalised first, then the list is sorted by the canonical
// bytes of the proof. Sorting after canonicalisation means the sort key is
// itself stable across encoders.
func canonicalProofs(raw json.RawMessage) json.RawMessage {
	var proofs []json.RawMessage
	if err := json.Unmarshal(raw, &proofs); err != nil {
		return canonicalValue(raw)
	}
	canon := make([][]byte, len(proofs))
	for i, p := range proofs {
		canon[i] = canonicalObject(p)
	}
	sort.Slice(canon, func(i, j int) bool { return bytes.Compare(canon[i], canon[j]) < 0 })
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i, p := range canon {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(p)
	}
	buf.WriteByte(']')
	return json.RawMessage(buf.Bytes())
}

// canonicalValue re-encodes a nested JSON value with sorted keys, so that a
// nested object cannot change identity by key order. Go's encoder already
// sorts map keys, which is what makes this deterministic.
func canonicalValue(raw json.RawMessage) json.RawMessage {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return json.RawMessage(out)
}

// canonicalObject canonicalises one object, returning raw bytes unchanged when
// it is not an object.
func canonicalObject(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return trimmed
	}
	var m map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return trimmed
	}
	for k, v := range m {
		m[k] = canonicalValue(v)
	}
	out, err := json.Marshal(m)
	if err != nil {
		return trimmed
	}
	return out
}

// NewIntent builds a reserved intent for a token and the terms it was quoted.
func NewIntent(token []byte, exitNpub, pkg, mintURL, unit string, priceSat int64, now time.Time) (Intent, error) {
	if len(token) == 0 {
		return Intent{}, fmt.Errorf("purchase: empty token")
	}
	if exitNpub == "" || pkg == "" {
		return Intent{}, fmt.Errorf("purchase: exit and package are required")
	}
	if priceSat < 0 {
		return Intent{}, fmt.Errorf("purchase: negative price")
	}
	d := DigestOf(token)
	return Intent{
		// The first 16 hex characters of the digest are enough to make an id
		// unique in practice while staying readable in a log line.
		ID:          d[:16],
		TokenDigest: d,
		ExitNpub:    exitNpub,
		Package:     pkg,
		MintURL:     mintURL,
		Unit:        unit,
		PriceSat:    priceSat,
		CreatedAt:   now.UTC(),
		State:       StateReserved,
	}, nil
}

// ErrNotSettled means a record exists but does not prove a paid package.
var ErrNotSettled = errors.New("purchase: not settled")

// ErrWouldDoubleSpend means this token already has a record that is not known
// to be spent. Invoking the tool again would be a second spend for one intent.
var ErrWouldDoubleSpend = errors.New("purchase: intent already exists")

// Journal is the durable intent store. One file per intent, named by id, so a
// crash corrupts at most one record.
type Journal struct {
	Dir string
}

func (j Journal) path(id string) string { return filepath.Join(j.Dir, "intent-"+id+".json") }

// Check reports whether this token may be sent now.
//
// It returns (exists, settled, err):
//   - no record: safe to create one and send.
//   - record settled: the purchase already happened; do not send again.
//   - record reserved/reconcile/unknown: the token's fate is not known; the
//     only allowed action is to ask the exit, not to buy.
func (j Journal) Check(token []byte) (exists bool, settled bool, err error) {
	id := DigestOf(token)[:16]
	b, err := os.ReadFile(j.path(id))
	if err != nil {
		if os.IsNotExist(err) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("purchase: check: %w", err)
	}
	var in Intent
	if err := json.Unmarshal(b, &in); err != nil {
		// An unreadable record is not permission to retry: the token may
		// have been spent by the very run that wrote it.
		return true, false, fmt.Errorf("purchase: unreadable intent %s: %w", id, err)
	}
	return true, in.State == StateSettled, nil
}

// Create writes the intent durably. It refuses if any record for the token
// already exists, which is what makes a retry with the same token safe to
// reject without consulting the network.
func (j Journal) Create(in Intent) error {
	if j.Dir == "" {
		return fmt.Errorf("purchase: no journal directory")
	}
	if in.ID == "" || in.TokenDigest == "" {
		return fmt.Errorf("purchase: incomplete intent")
	}
	if err := os.MkdirAll(j.Dir, 0o700); err != nil {
		return fmt.Errorf("purchase: mkdir: %w", err)
	}
	b, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("purchase: marshal: %w", err)
	}
	// O_EXCL: if two processes race for the same token, exactly one wins and
	// the other learns the intent already exists.
	f, err := os.OpenFile(j.path(in.ID), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return ErrWouldDoubleSpend
		}
		return fmt.Errorf("purchase: create: %w", err)
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		// Do not leave a half-written record that would look like a claim.
		_ = os.Remove(j.path(in.ID))
		return fmt.Errorf("purchase: write: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(j.path(in.ID))
		return fmt.Errorf("purchase: sync: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("purchase: close: %w", err)
	}
	if d, err := os.Open(j.Dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Update rewrites a record atomically. State transitions are the caller's
// business; this only guarantees the write is not torn.
func (j Journal) Update(in Intent) error {
	if j.Dir == "" || in.ID == "" {
		return fmt.Errorf("purchase: incomplete intent")
	}
	b, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("purchase: marshal: %w", err)
	}
	tmp, err := os.CreateTemp(j.Dir, ".intent-*.tmp")
	if err != nil {
		return fmt.Errorf("purchase: temp: %w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, j.path(in.ID))
}

// Load reads one intent by id.
func (j Journal) Load(id string) (Intent, error) {
	b, err := os.ReadFile(j.path(id))
	if err != nil {
		return Intent{}, err
	}
	var in Intent
	if err := json.Unmarshal(b, &in); err != nil {
		return Intent{}, err
	}
	return in, nil
}

// Pending lists intents that are not known to be settled or refused. These are
// the records a startup must reconcile before it sells anything.
func (j Journal) Pending() ([]Intent, error) {
	ents, err := os.ReadDir(j.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Intent
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if len(name) < 13 || name[:7] != "intent-" {
			continue
		}
		in, err := j.Load(name[7 : len(name)-5])
		if err != nil {
			// An unreadable record still blocks: it is listed as pending so
			// a human sees it rather than it silently vanishing.
			out = append(out, Intent{ID: name[7 : len(name)-5], State: StateUnknown, LastError: "unreadable record"})
			continue
		}
		switch in.State {
		case StateSettled, StateRefused:
		default:
			out = append(out, in)
		}
	}
	return out, nil
}

// Outcome is what one invocation of the buy tool told us. The zero value is
// Ambiguous so that an unparsed response never reads as success or as failure.
type Outcome struct {
	// Kind is the interpreted result.
	Kind Kind
	// Detail is the tool's own message, already redacted.
	Detail string
	// ExitCode is the tool's process exit code, kept for diagnosis.
	ExitCode int
	// Package is filled from a settled response.
	Package string
	// SettledAt is when the tool said the package was granted.
	SettledAt time.Time
}

// Kind interprets a tool result. The waiting states are the tool's own words:
// "not-yet", "try-again" and "under-way" all mean the token was received but
// the exit has not finished deciding.
type Kind string

const (
	// KindAmbiguous means nothing usable was learned. Never a licence to resend.
	KindAmbiguous Kind = ""
	// KindSettled means a paid package was granted.
	KindSettled Kind = "settled"
	// KindRefused means the exit refused and nothing was spent.
	KindRefused Kind = "refused"
	// KindWaiting means the exit has the token and has not decided yet.
	KindWaiting Kind = "waiting"
	// KindAlreadyBought means the same token had already bought this package;
	// the tool says so explicitly and it is a success, not a duplicate charge.
	KindAlreadyBought Kind = "already-bought"
)

// Interpret maps the tool's exit code and JSON body onto a Kind.
//
// Exit codes: 0 done, 1 failed, 2 usage, 3 not decided yet.
// A 0 with no `package` is not a settlement; a 3 is not a failure.
func Interpret(exitCode int, body []byte) Outcome {
	o := Outcome{ExitCode: exitCode, Kind: KindAmbiguous}
	var parsed map[string]any
	_ = json.Unmarshal(bytesTrim(body), &parsed)
	if s, ok := parsed["code"].(string); ok {
		switch s {
		case "not-yet", "try-again", "under-way":
			// The tool's waiting codes appear with a non-zero exit; keep the
			// code as the authority so a body alone cannot claim success.
			if exitCode != 0 {
				o.Kind = KindWaiting
				o.Detail = s
				return o
			}
		}
	}
	switch exitCode {
	case 0:
		pkg, _ := parsed["package"].(map[string]any)
		id, _ := pkg["id"].(string)
		if id == "" {
			// Exit 0 without a package is a usage-shaped answer, not a sale.
			o.Detail = "exit 0 without a package"
			return o
		}
		o.Package = id
		if again, _ := parsed["again"].(bool); again {
			o.Kind = KindAlreadyBought
		} else {
			o.Kind = KindSettled
		}
		if s, ok := parsed["paid_sat"].(float64); ok {
			o.Detail = fmt.Sprintf("paid %d sat", int64(s))
		}
		return o
	case 1:
		// A generic CLI failure is not authoritative evidence of non-spend.
		// Keep the intent unresolved until reconciliation establishes its fate.
		o.Kind = KindAmbiguous
		if s, ok := parsed["code"].(string); ok {
			o.Detail = s
		}
		return o
	case 3:
		o.Kind = KindWaiting
		o.Detail = "not decided yet"
		return o
	}
	return o
}

func bytesTrim(b []byte) []byte {
	for len(b) > 0 {
		switch b[0] {
		case ' ', '\t', '\r', '\n':
			b = b[1:]
			continue
		}
		break
	}
	return b
}
