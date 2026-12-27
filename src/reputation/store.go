package reputation

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	bucketUpstreams = "upstreams"

	sessionRetention = 365 * 24 * time.Hour
	packageRetention = 90 * 24 * time.Hour
	maxSessions      = 50
	maxPackages      = 50
	maxUpstreams     = 200
)

// Store is the durable per-upstream history. It keeps the working set in
// memory and writes only on Flush (session end, hourly tick, Close), because
// the router's flash should not see a write per usage poll.
type Store struct {
	path string
	db   *bolt.DB

	mu        sync.Mutex
	upstreams map[string]*Upstream
	dirty     map[string]struct{}
}

// Open loads (or creates) the history database at path. The file is 0600 and
// is not the wallet database: exactly one process owns it.
func Open(path string) (*Store, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("reputation: open %s: %w", path, err)
	}
	s := &Store{
		path:      path,
		db:        db,
		upstreams: make(map[string]*Upstream),
		dirty:     make(map[string]struct{}),
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists([]byte(bucketUpstreams))
		return err
	}); err != nil {
		db.Close()
		return nil, fmt.Errorf("reputation: create bucket: %w", err)
	}
	if err := db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(bucketUpstreams)).ForEach(func(k, v []byte) error {
			var u Upstream
			if err := json.Unmarshal(v, &u); err != nil {
				return fmt.Errorf("reputation: decode %q: %w", string(k), err)
			}
			s.upstreams[string(k)] = &u
			return nil
		})
	}); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close flushes the working set and closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if err := s.Flush(); err != nil {
		s.db.Close()
		return err
	}
	return s.db.Close()
}

// Flush persists dirty upstreams and applies the retention caps.
func (s *Store) Flush() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.pruneLocked(time.Now().UTC())
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketUpstreams))
		for key := range s.dirty {
			u, ok := s.upstreams[key]
			if !ok {
				if err := b.Delete([]byte(key)); err != nil {
					return err
				}
				continue
			}
			data, err := json.Marshal(u)
			if err != nil {
				return err
			}
			if err := b.Put([]byte(key), data); err != nil {
				return err
			}
		}
		s.dirty = make(map[string]struct{})
		return nil
	})
}

// RecordSeen notes that an upstream advertisement was seen. It opens a new
// session if the previous one has ended.
func (s *Store) RecordSeen(pubkey, gatewayIP string, at time.Time) error {
	key := upstreamKey(pubkey, gatewayIP)
	if key == "" {
		return fmt.Errorf("reputation: upstream key is empty")
	}
	at = at.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.ensureLocked(key, pubkey, gatewayIP, at)
	u.LastSeen = at
	if u.currentSession() == nil {
		u.Sessions = append(u.Sessions, Session{Start: at})
	}
	s.dirty[key] = struct{}{}
	return nil
}

// RecordPayment notes a successful purchase from an upstream. The amount is
// what the payment cost in sats; allotment is what the upstream granted.
func (s *Store) RecordPayment(pubkey string, sats, allotment uint64, at time.Time) error {
	key := upstreamKey(pubkey, "")
	if key == "" {
		return fmt.Errorf("reputation: upstream key is empty")
	}
	at = at.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.ensureLocked(key, pubkey, "", at)
	u.LastSeen = at
	if u.currentSession() == nil {
		u.Sessions = append(u.Sessions, Session{Start: at})
	}
	session := u.currentSession()
	session.PaidSats += sats
	u.Packages = append(u.Packages, Package{
		ID:        fmt.Sprintf("%s/%d", key, len(u.Packages)+1),
		At:        at,
		PaidSats:  sats,
		Allotment: allotment,
		Served:    true,
	})
	s.dirty[key] = struct{}{}
	return nil
}

// RecordUsage notes one usage poll. A poll error after a successful poll is
// counted as a drop; the first successful poll marks the session reached and
// records its connect time.
func (s *Store) RecordUsage(pubkey string, usage, allotment uint64, pollErr error, at time.Time) error {
	key := upstreamKey(pubkey, "")
	if key == "" {
		return nil
	}
	at = at.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.upstreams[key]
	if !ok {
		return nil
	}
	session := u.currentSession()
	if session == nil {
		return nil
	}
	if pollErr != nil {
		if session.Reached {
			session.Drops++
		}
		s.dirty[key] = struct{}{}
		return nil
	}
	if allotment == 0 {
		return nil
	}
	if !session.Reached {
		session.Reached = true
		session.ConnectMS = uint64(at.Sub(session.Start).Milliseconds())
	}
	session.Usage = usage
	u.LastSeen = at
	s.dirty[key] = struct{}{}
	return nil
}

// EndSession closes the open session and marks its open packages over. It is
// the point at which the history is flushed.
func (s *Store) EndSession(pubkey, reason string, at time.Time) error {
	key := upstreamKey(pubkey, "")
	if key == "" {
		return nil
	}
	at = at.UTC()
	s.mu.Lock()
	u, ok := s.upstreams[key]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	if session := u.currentSession(); session != nil {
		session.End = at
		session.Seconds = uint64(at.Sub(session.Start).Seconds())
		session.Reason = reason
	}
	for i := range u.Packages {
		if !u.Packages[i].Over {
			u.Packages[i].Over = true
		}
	}
	s.dirty[key] = struct{}{}
	s.mu.Unlock()
	return s.Flush()
}

// MarkPackageUnserved records that a package that was paid for was not
// carried. It is the one input that can make a paid exit avoid.
func (s *Store) MarkPackageUnserved(pubkey, packageID string, seconds uint64) error {
	key := upstreamKey(pubkey, "")
	if key == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.upstreams[key]
	if !ok {
		return nil
	}
	for i := range u.Packages {
		if u.Packages[i].ID != packageID {
			continue
		}
		u.Packages[i].Served = false
		u.Packages[i].UnservedSeconds += seconds
		s.dirty[key] = struct{}{}
		return nil
	}
	return fmt.Errorf("reputation: package %q not found", packageID)
}

// Get returns a copy of one upstream.
func (s *Store) Get(pubkey string) (*Upstream, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.upstreams[pubkey]
	if !ok {
		return nil, false
	}
	cp := *u
	cp.Sessions = append([]Session(nil), u.Sessions...)
	cp.Packages = append([]Package(nil), u.Packages...)
	return &cp, true
}

// List returns copies of all upstreams, newest contact first.
func (s *Store) List() []Upstream {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Upstream, 0, len(s.upstreams))
	for _, u := range s.upstreams {
		cp := *u
		cp.Sessions = append([]Session(nil), u.Sessions...)
		cp.Packages = append([]Package(nil), u.Packages...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].Pubkey < out[j].Pubkey
		}
		return out[i].LastSeen.After(out[j].LastSeen)
	})
	return out
}

// Judge returns the current state for an upstream.
func (s *Store) Judge(pubkey string, now time.Time) State {
	u, ok := s.Get(pubkey)
	if !ok {
		return StateNothing
	}
	return Judge(u, now)
}

func (s *Store) ensureLocked(key, pubkey, gatewayIP string, at time.Time) *Upstream {
	u, ok := s.upstreams[key]
	if !ok {
		u = &Upstream{Pubkey: pubkey, KnownSince: at}
		s.upstreams[key] = u
	}
	if u.Pubkey == "" {
		u.Pubkey = pubkey
	}
	if gatewayIP != "" {
		u.GatewayIP = gatewayIP
	}
	return u
}

func (s *Store) pruneLocked(now time.Time) {
	sessionCutoff := now.Add(-sessionRetention)
	packageCutoff := now.Add(-packageRetention)
	for key, u := range s.upstreams {
		if !u.LastSeen.IsZero() && u.LastSeen.Before(sessionCutoff) {
			delete(s.upstreams, key)
			s.dirty[key] = struct{}{}
			continue
		}
		u.Sessions = pruneSessions(u.Sessions, sessionCutoff)
		u.Packages = prunePackages(u.Packages, packageCutoff)
	}
	if len(s.upstreams) <= maxUpstreams {
		return
	}
	type dated struct {
		key  string
		last time.Time
	}
	all := make([]dated, 0, len(s.upstreams))
	for key, u := range s.upstreams {
		all = append(all, dated{key: key, last: u.LastSeen})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].last.After(all[j].last) })
	for _, d := range all[maxUpstreams:] {
		delete(s.upstreams, d.key)
		s.dirty[d.key] = struct{}{}
	}
}

func pruneSessions(in []Session, cutoff time.Time) []Session {
	sort.SliceStable(in, func(i, j int) bool { return in[i].Start.Before(in[j].Start) })
	out := in[:0]
	for _, s := range in {
		if !s.Start.IsZero() && s.Start.Before(cutoff) {
			continue
		}
		out = append(out, s)
	}
	if len(out) > maxSessions {
		out = out[len(out)-maxSessions:]
	}
	return out
}

func prunePackages(in []Package, cutoff time.Time) []Package {
	sort.SliceStable(in, func(i, j int) bool { return in[i].At.Before(in[j].At) })
	out := in[:0]
	for _, p := range in {
		if !p.At.IsZero() && p.At.Before(cutoff) {
			continue
		}
		out = append(out, p)
	}
	if len(out) > maxPackages {
		out = out[len(out)-maxPackages:]
	}
	return out
}

func upstreamKey(pubkey, gatewayIP string) string {
	if pubkey != "" {
		return pubkey
	}
	return gatewayIP
}
