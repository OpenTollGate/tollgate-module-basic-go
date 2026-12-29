// RADIUS Accounting-Request handling: session accounting, not authorization.
//
// ────────────────────────────────────────────────────────────────────────
// Attribution: derived from tollgate-auth by Amperstrand (MIT License,
// Copyright (c) 2025 Amperstrand), https://github.com/Amperstrand/tollgate-auth
//
// What is derived: the Acct-Status-Type → event mapping in
// internal/ledger/accounting_parser.go (Start/1, Stop/2, Interim-Update/3) and
// the ledger entry schema in internal/ledger/models.go — the field names
// (event_type, mac, acct_session_id, input_octets, output_octets, session_time,
// nas_ip, nas_id, terminate_cause) and the event strings
// (accounting_start/update/stop) are kept identical on purpose, so an
// operator's existing ledger tooling reads entries from either deployment
// without a translation layer.
//
// What is deliberately NOT copied: tollgate-auth receives accounting from
// FreeRADIUS' exec module as pre-parsed strings. This server reads the raw
// RFC 2866 datagram itself, so it additionally verifies the Request
// Authenticator (B1's VerifyRequestAuthenticator) and refuses a request whose
// status type, subject or framing it cannot trust. Accounting-On/Off (7/8) are
// NAS-lifecycle events with no session subject and are out of scope here.
//
// # MIT License
//
// # Copyright (c) 2025 Amperstrand
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.
//
// The combined work is distributed under this repository's GPLv3 license.
// See NOTICE and docs/radius-attribution.md (plan item A0).
// ────────────────────────────────────────────────────────────────────────
//
// What accounting is NOT, here: it never grants, top-ups or revokes a session
// and never touches the valve. Per docs/architecture/radius-ledger-seam-decision.md
// (A1 §4.2) re-authorization is the controller's job; this layer only records
// what the NAS reports. Nothing in this file logs: the shared secret is used
// only to verify and sign, and no token exists on the accounting path.
package radiusserver

import (
	"fmt"
	"net"
	"strconv"
	"time"
)

// Acct-Status-Type values (RFC 2866 §5.1) this handler records.
const (
	AcctStatusStart   = 1
	AcctStatusStop    = 2
	AcctStatusInterim = 3
)

// Accounting event types. These strings match the existing ledger's
// vocabulary exactly; changing one is a schema break, not a refactor.
const (
	EventAccountingStart  = "accounting_start"
	EventAccountingUpdate = "accounting_update"
	EventAccountingStop   = "accounting_stop"
)

// AccountingEntry is one recorded accounting event, shaped to the existing
// ledger's JSON schema. The integer fields are int64 so they match the
// ledger's consumers even though the wire values are 32-bit; omitempty keeps
// absent optional counters out of the record, as the reference does.
type AccountingEntry struct {
	Timestamp      string `json:"timestamp"`
	EventType      string `json:"event_type"`
	MAC            string `json:"mac"`
	AcctSessionID  string `json:"acct_session_id,omitempty"`
	InputOctets    int64  `json:"input_octets,omitempty"`
	OutputOctets   int64  `json:"output_octets,omitempty"`
	SessionTime    int64  `json:"session_time,omitempty"`
	NASIP          string `json:"nas_ip,omitempty"`
	NASID          string `json:"nas_id,omitempty"`
	TerminateCause string `json:"terminate_cause,omitempty"`
}

// AccountingSink persists accounting entries. Injected, so the decision path
// stays free of file I/O and testable without a router. JSONLLedger is the
// production implementation.
type AccountingSink interface {
	Record(entry AccountingEntry) error
}

// AccountingHandler answers Accounting-Requests (plan item B4).
type AccountingHandler struct {
	Sink AccountingSink
	// Now supplies the entry timestamp. Nil means time.Now.
	Now func() time.Time
}

// HandleAccountingRequest verifies raw's Request Authenticator, records one
// ledger entry, and returns the signed Accounting-Response.
//
// The error contract is deliberately different from Access-Request handling:
// a bad authenticator, an undecodable datagram, an unsupported status type or
// an unusable subject all return an error and NO response, because RFC 2866 §3
// requires an unauthenticated accounting request to be silently discarded and
// a half-recorded session would be worse than a retransmission. The listener
// logs the error (without the secret) and drops. A nil handler or sink is a
// server misconfiguration and also an error.
func (h *AccountingHandler) HandleAccountingRequest(raw []byte, secret []byte) (*Packet, error) {
	if h == nil || h.Sink == nil {
		return nil, fmt.Errorf("radius: accounting handler is not wired (sink is required)")
	}
	pkt, err := Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("radius: undecodable Accounting-Request: %w", err)
	}
	if pkt.Code != CodeAccountingRequest {
		return nil, fmt.Errorf("radius: HandleAccountingRequest called for code %d", pkt.Code)
	}
	// RFC 2866 §3: the authenticator is MD5 over the packet with the field
	// zeroed, plus the secret. B1's VerifyRequestAuthenticator recomputes it
	// over the raw datagram, so a forged length or tampered attribute fails.
	if !VerifyRequestAuthenticator(raw, secret) {
		return nil, fmt.Errorf("radius: Accounting-Request failed Request Authenticator verification")
	}
	status, ok := pkt.Uint32Attribute(AttrAcctStatusType)
	if !ok {
		return nil, fmt.Errorf("radius: Accounting-Request has no Acct-Status-Type")
	}
	event, ok := accountingEventType(status)
	if !ok {
		return nil, fmt.Errorf("radius: unsupported Acct-Status-Type %d", status)
	}
	stationID, ok := pkt.StringAttribute(AttrCallingStationID)
	if !ok {
		return nil, fmt.Errorf("radius: Accounting-Request has no Calling-Station-Id")
	}
	mac, ok := NormalizeMAC(stationID)
	if !ok {
		return nil, fmt.Errorf("radius: Accounting-Request Calling-Station-Id is not a MAC address")
	}

	entry := AccountingEntry{
		Timestamp:      h.now().UTC().Format(time.RFC3339),
		EventType:      event,
		MAC:            mac,
		AcctSessionID:  firstString(pkt, AttrAcctSessionID),
		InputOctets:    optionalUint32(pkt, AttrAcctInputOctets),
		OutputOctets:   optionalUint32(pkt, AttrAcctOutputOctets),
		SessionTime:    optionalUint32(pkt, AttrAcctSessionTime),
		NASIP:          nasIPString(pkt),
		NASID:          firstString(pkt, AttrNASIdentifier),
		TerminateCause: terminateCauseString(pkt),
	}
	if err := h.Sink.Record(entry); err != nil {
		// Do not answer: the NAS retransmits, and the operator sees the sink
		// failure. An Accounting-Response for an unrecorded session would
		// acknowledge data that is already lost.
		return nil, fmt.Errorf("radius: recording accounting entry: %w", err)
	}

	return signedResponse(CodeAccountingResponse, pkt.Identifier, pkt.Authenticator, secret, nil)
}

// accountingEventType maps the wire status value to the ledger's event
// string. Unknown values (including Accounting-On/Off) are refused rather
// than recorded as something they are not.
func accountingEventType(status uint32) (string, bool) {
	switch status {
	case AcctStatusStart:
		return EventAccountingStart, true
	case AcctStatusStop:
		return EventAccountingStop, true
	case AcctStatusInterim:
		return EventAccountingUpdate, true
	default:
		return "", false
	}
}

func (h *AccountingHandler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func firstString(pkt *Packet, typ byte) string {
	s, _ := pkt.StringAttribute(typ)
	return s
}

func optionalUint32(pkt *Packet, typ byte) int64 {
	v, ok := pkt.Uint32Attribute(typ)
	if !ok {
		return 0
	}
	return int64(v)
}

// nasIPString renders NAS-IP-Address (RFC 2865 §5.4). A malformed-length
// value is dropped rather than stringified, so a truncated address can never
// become a misleading ledger field.
func nasIPString(pkt *Packet) string {
	v, ok := pkt.Attribute(AttrNASIPAddress)
	if !ok || len(v) != net.IPv4len {
		return ""
	}
	return net.IP(v).String()
}

// terminateCauseString keeps the numeric Acct-Terminate-Cause (RFC 2866 §5.15)
// as a decimal string, matching the reference ledger's string-typed field.
func terminateCauseString(pkt *Packet) string {
	cause, ok := pkt.Uint32Attribute(AttrAcctTerminateCause)
	if !ok {
		return ""
	}
	return strconv.FormatUint(uint64(cause), 10)
}
