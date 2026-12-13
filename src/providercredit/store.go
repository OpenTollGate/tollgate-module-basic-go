package providercredit

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"
)

// RecordState is the durable lifecycle of one provider invoice purchase.
type RecordState string

const (
	// StateRecordCreated is written once the provider has handed out an
	// invoice. It is an open state: no second invoice may be created.
	RecordCreated RecordState = "created"
	// RecordCreditPending means the provider says paid but the observed
	// balance delta is still short. Open, no grant, retried on each poll.
	RecordCreditPending RecordState = "credit_pending"
	// RecordGranting is the point of no return. It is durable BEFORE the
	// grant call, so a restart can never re-grant.
	RecordGranting RecordState = "granting"
	// RecordGranted is terminal success; re-polls are no-ops.
	RecordGranted RecordState = "granted"
	// RecordGrantFailed is terminal failure; an operator must reconcile.
	RecordGrantFailed RecordState = "grant_failed"
	// RecordExpired is terminal; the invoice can no longer be paid.
	RecordExpired RecordState = "expired"
)

// Record is the durable purchase record for one provider invoice.
type Record struct {
	ID                    string      `json:"id"`
	CreatedAt             time.Time   `json:"created_at"`
	AmountMicroUSD        uint64      `json:"amount_micro_usd"`
	BalanceBeforeMicroUSD uint64      `json:"balance_before_micro_usd"`
	MacAddress            string      `json:"mac_address"`
	AllotmentBytes        uint64      `json:"allotment_bytes"`
	State                 RecordState `json:"state"`
	Reason                string      `json:"reason,omitempty"`
	UpdatedAt             time.Time   `json:"updated_at"`
}

// Open reports whether the record holds the single-flight invoice slot. The
// spec scopes that to the two states a customer is still waiting in. A
// "granting" record is not open in this sense: it is an unresolved grant that
// must be reconciled (see Manager.reconcileGranting), and keeping it in the
// slot would refuse every future sale on a router whose customer never polled
// again.
func (r Record) Open() bool {
	return r.State == RecordCreated || r.State == RecordCreditPending
}

// transitionTable is the complete set of legal state changes.
//
// The created→expired, created→credit_pending, created→granting,
// credit_pending→granting, granting→granted and granting→grant_failed edges are
// the spec's diagram. credit_pending→expired is additionally permitted because
// without it a settled-but-short invoice whose status later expires would hold
// the single-flight slot forever, leaving the customer permanently refused
// (ErrInvoiceOpen) with no operator-free way out.
var transitionTable = map[RecordState][]RecordState{
	RecordCreated:       {RecordCreditPending, RecordGranting, RecordExpired},
	RecordCreditPending: {RecordGranting, RecordExpired},
	RecordGranting:      {RecordGranted, RecordGrantFailed},
	RecordExpired:       nil,
	RecordGranted:       nil,
	RecordGrantFailed:   nil,
}

// AllowedTransition reports whether from→to is a legal purchase transition.
func AllowedTransition(from, to RecordState) bool {
	for _, allowed := range transitionTable[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

func knownState(s RecordState) bool {
	_, ok := transitionTable[s]
	return ok
}

const (
	maxStoreBytes   = 1 << 20
	maxStoreRecords = 512
	storeFileName   = "provider_topup_state.json"
)

// Store is the durable, single-writer purchase store. Every mutation writes a
// full snapshot to a temporary file in the same directory, fsyncs it, renames
// it over the state file and fsyncs the directory, so a power loss leaves
// either the previous snapshot or the new one, never a torn file.
type Store struct {
	mu     sync.Mutex
	dir    string
	path   string
	lock   *os.File
	data   snapshot
	digest [32]byte
	closed bool
	now    func() time.Time
}

type snapshot struct {
	Format  int               `json:"format"`
	Records map[string]Record `json:"records"`
}

// OpenStore opens (or creates) the store at path. The file must not be a
// symlink and must be 0600; the directory is created 0700.
func OpenStore(path string) (*Store, error) {
	return openStore(path, syncDirectory)
}

func openStore(path string, syncDir func(string) error) (*Store, error) {
	if path == "" {
		return nil, ErrStoreRefused
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, ErrStoreRefused
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, ErrStoreRefused
	}
	if syncDir(dir) != nil {
		return nil, ErrStoreRefused
	}
	fd, err := syscall.Open(abs+".lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, ErrStoreRefused
	}
	lock := os.NewFile(uintptr(fd), "providercredit-lock")
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, ErrStoreRefused
	}
	s := &Store{
		dir:  dir,
		path: abs,
		lock: lock,
		data: snapshot{Format: 1, Records: map[string]Record{}},
		now:  time.Now,
	}
	if err := s.load(); err != nil {
		lock.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	st, err := os.Lstat(s.path)
	if os.IsNotExist(err) {
		return s.persist(s.data, true)
	}
	if err != nil {
		return ErrStoreRefused
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return ErrStoreRefused
	}
	f, err := os.OpenFile(s.path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ErrStoreRefused
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxStoreBytes+1))
	if err != nil || len(b) > maxStoreBytes {
		return ErrStoreRefused
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s.data); err != nil {
		return ErrStoreRefused
	}
	var more any
	if err := dec.Decode(&more); err != io.EOF {
		return ErrStoreRefused
	}
	if s.data.Format != 1 || s.data.Records == nil || len(s.data.Records) > maxStoreRecords {
		return ErrStoreRefused
	}
	for id, rec := range s.data.Records {
		if id != rec.ID || !validStoredRecord(rec) {
			return ErrStoreRefused
		}
	}
	s.digest = sha256.Sum256(b)
	return nil
}

func validStoredRecord(r Record) bool {
	if r.ID == "" || r.MacAddress == "" || !knownState(r.State) || r.AmountMicroUSD == 0 {
		return false
	}
	if r.CreatedAt.IsZero() || r.UpdatedAt.Before(r.CreatedAt) {
		return false
	}
	// A record that is past the point of no return must name an allotment
	// worth granting; a granted record must too.
	if (r.State == RecordGranting || r.State == RecordGranted) && r.AllotmentBytes == 0 {
		return false
	}
	return true
}

func (s *Store) ready() error {
	if s.closed {
		return ErrStoreRefused
	}
	st, err := os.Lstat(s.path)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm() != 0600 {
		return ErrStoreRefused
	}
	return nil
}

func (s *Store) persist(data snapshot, initial bool) error {
	if !initial && s.ready() != nil {
		return ErrStoreRefused
	}
	b, err := json.Marshal(data)
	if err != nil || len(b) > maxStoreBytes {
		return ErrStoreRefused
	}
	f, err := os.CreateTemp(s.dir, ".provider-topup-")
	if err != nil {
		return ErrStoreRefused
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, s.path)
	}
	if err == nil {
		err = syncDirectory(s.dir)
	}
	if err != nil {
		return ErrStoreRefused
	}
	s.digest = sha256.Sum256(b)
	s.data = data
	return nil
}

func syncDirectory(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func (s *Store) copyData() snapshot {
	out := snapshot{Format: 1, Records: make(map[string]Record, len(s.data.Records))}
	for k, v := range s.data.Records {
		out.Records[k] = v
	}
	return out
}

// Close releases the single-writer lock. It is safe to call twice.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	_ = syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
	return s.lock.Close()
}

// Get returns one record.
func (s *Store) Get(id string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready() != nil {
		return Record{}, ErrStoreRefused
	}
	rec, ok := s.data.Records[id]
	if !ok {
		return Record{}, ErrRecordNotFound
	}
	return rec, nil
}

// List returns every record, ordered by ID, for operator inspection.
func (s *Store) List() ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready() != nil {
		return nil, ErrStoreRefused
	}
	out := make([]Record, 0, len(s.data.Records))
	for _, rec := range s.data.Records {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// OpenRecord returns the record holding the invoice slot, if one exists, in
// a deterministic order so a store with several historical records always
// answers the same way.
func (s *Store) OpenRecord() (Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.openRecordLocked()
}

func (s *Store) openRecordLocked() (Record, bool, error) {
	if s.ready() != nil {
		return Record{}, false, ErrStoreRefused
	}
	var found Record
	var have bool
	for _, rec := range s.data.Records {
		if rec.Open() && (!have || rec.ID < found.ID) {
			found, have = rec, true
		}
	}
	return found, have, nil
}

// GrantingRecord returns a record left in "granting", if any. At most one such
// record can exist in practice; the smallest ID is returned for determinism.
func (s *Store) GrantingRecord() (Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready() != nil {
		return Record{}, false, ErrStoreRefused
	}
	var found Record
	var have bool
	for _, rec := range s.data.Records {
		if rec.State == RecordGranting && (!have || rec.ID < found.ID) {
			found, have = rec, true
		}
	}
	return found, have, nil
}

// Create writes a new record. It refuses a duplicate ID, a state other than
// created, and any record that fails validation.
func (s *Store) Create(rec Record) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready() != nil {
		return Record{}, ErrStoreRefused
	}
	if rec.State != RecordCreated || rec.ID == "" || rec.MacAddress == "" || rec.AmountMicroUSD == 0 {
		return Record{}, ErrStoreRefused
	}
	if _, exists := s.data.Records[rec.ID]; exists {
		return Record{}, ErrStoreRefused
	}
	if len(s.data.Records) >= maxStoreRecords {
		return Record{}, ErrStoreRefused
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = s.now().UTC()
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = rec.CreatedAt
	}
	if !validStoredRecord(rec) {
		return Record{}, ErrStoreRefused
	}
	d := s.copyData()
	d.Records[rec.ID] = rec
	if err := s.persist(d, false); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// advanceLocked is a compare-and-swap on the record's state. The caller holds
// the store lock. It refuses an illegal edge or a stale expected state.
func (s *Store) advanceLocked(id string, expect RecordState, to RecordState, mutate func(*Record)) (Record, error) {
	rec, ok := s.data.Records[id]
	if !ok {
		return Record{}, ErrRecordNotFound
	}
	if rec.State != expect || !AllowedTransition(rec.State, to) {
		return Record{}, ErrStoreRefused
	}
	rec.State = to
	if mutate != nil {
		mutate(&rec)
	}
	rec.UpdatedAt = eventTime(rec, s.now())
	if !validStoredRecord(rec) {
		return Record{}, ErrStoreRefused
	}
	d := s.copyData()
	d.Records[id] = rec
	if err := s.persist(d, false); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// Advance performs a single legal transition, durably, before returning.
func (s *Store) Advance(id string, expect, to RecordState, mutate func(*Record)) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready() != nil {
		return Record{}, ErrStoreRefused
	}
	return s.advanceLocked(id, expect, to, mutate)
}

// eventTime keeps audit timestamps monotonic under a backward clock step: a
// pre-NTP boot must not make a newer record look older than its predecessor.
func eventTime(rec Record, proposed time.Time) time.Time {
	proposed = proposed.UTC()
	if proposed.Before(rec.CreatedAt) {
		proposed = rec.CreatedAt
	}
	if proposed.Before(rec.UpdatedAt) {
		proposed = rec.UpdatedAt
	}
	return proposed
}

// String renders a record for operator output. It never contains a credential:
// the store holds none.
func (r Record) String() string {
	return fmt.Sprintf("%s state=%s amount_micro_usd=%d allotment_bytes=%d mac=%s reason=%s",
		r.ID, r.State, r.AmountMicroUSD, r.AllotmentBytes, r.MacAddress, r.Reason)
}
