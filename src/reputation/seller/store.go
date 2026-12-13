package seller

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	bolt "go.etcd.io/bbolt"
)

const (
	bucketPeriods  = "periods"
	bucketRequests = "requests"
	bucketStamps   = "stamps"
)

// Store keeps the period keys and the signatures already given for a
// purchase. It is a separate bbolt file from the wallet and the local
// history, and exactly one process owns it.
type Store struct {
	db *bolt.DB
}

// OpenStore opens or creates the seller database.
func OpenStore(path string) (*Store, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("seller: open %s: %w", path, err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		if _, err := tx.CreateBucketIfNotExists([]byte(bucketPeriods)); err != nil {
			return err
		}
		if _, err := tx.CreateBucketIfNotExists([]byte(bucketRequests)); err != nil {
			return err
		}
		_, err := tx.CreateBucketIfNotExists([]byte(bucketStamps))
		return err
	}); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

type keyRecord struct {
	Period uint64   `json:"period"`
	Keys   []string `json:"keys"` // PKCS#1 DER, base64
}

// SaveKeySet persists a period's private keys.
func (s *Store) SaveKeySet(set *KeySet) error {
	rec := keyRecord{Period: set.Period}
	for _, key := range set.Keys {
		rec.Keys = append(rec.Keys, base64.StdEncoding.EncodeToString(marshalPKCS1(key.Priv)))
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(bucketPeriods)).Put([]byte(fmt.Sprintf("%d", set.Period)), data)
	})
}

// LoadKeySet loads a period's keys, if any.
func (s *Store) LoadKeySet(period uint64) (*KeySet, bool, error) {
	var data []byte
	if err := s.db.View(func(tx *bolt.Tx) error {
		data = append([]byte(nil), tx.Bucket([]byte(bucketPeriods)).Get([]byte(fmt.Sprintf("%d", period)))...)
		return nil
	}); err != nil {
		return nil, false, err
	}
	if data == nil {
		return nil, false, nil
	}
	var rec keyRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, false, err
	}
	set := &KeySet{Period: rec.Period}
	for i, encoded := range rec.Keys {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, false, err
		}
		priv, err := parsePKCS1(raw)
		if err != nil {
			return nil, false, err
		}
		der, err := EncodeSPKI(&priv.PublicKey)
		if err != nil {
			return nil, false, err
		}
		sat := uint64(0)
		if i < len(exitproto.Denominations) {
			sat = exitproto.Denominations[i]
		}
		set.Keys = append(set.Keys, &Key{Sat: sat, DER: der, Priv: priv})
	}
	return set, true, nil
}

type stampRecord struct {
	Period    uint64 `json:"period"`
	Nonce     string `json:"nonce,omitempty"`
	Committed string `json:"committed,omitempty"`
	Calendar  string `json:"calendar,omitempty"`
	Since     uint64 `json:"since,omitempty"`
	Height    uint32 `json:"height,omitempty"`
	OTS       string `json:"ots,omitempty"`
	When      uint64 `json:"when,omitempty"`
}

// SaveStamp stores one certificate's pending or finished stamp.
func (s *Store) SaveStamp(certID string, rec *stampRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(bucketStamps)).Put([]byte(certID), data)
	})
}

// LoadStamp loads one certificate's stamp.
func (s *Store) LoadStamp(certID string) (*stampRecord, bool, error) {
	var data []byte
	if err := s.db.View(func(tx *bolt.Tx) error {
		data = append([]byte(nil), tx.Bucket([]byte(bucketStamps)).Get([]byte(certID))...)
		return nil
	}); err != nil {
		return nil, false, err
	}
	if data == nil {
		return nil, false, nil
	}
	var rec stampRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, false, err
	}
	return &rec, true, nil
}

type signatureRecord struct {
	Keyset     string   `json:"keyset"`
	Blinded    []string `json:"blinded"`
	Signatures []string `json:"signatures"`
}

// SaveRequest stores the blinded messages before the purchase is redeemed, so
// a crash after settlement can still sign on a retry. The same purchase key
// with different blinded messages is refused.
func (s *Store) SaveRequest(purchaseKey, keyset string, blinded [][]byte) error {
	rec := signatureRecord{Keyset: keyset}
	for _, b := range blinded {
		rec.Blinded = append(rec.Blinded, base64.StdEncoding.EncodeToString(b))
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketRequests))
		if existing := b.Get([]byte(purchaseKey)); existing != nil {
			var old signatureRecord
			if json.Unmarshal(existing, &old) == nil {
				if old.Blinded != nil && !sameStrings(old.Blinded, rec.Blinded) {
					return fmt.Errorf("seller: purchase %s already has different blinded messages", purchaseKey)
				}
				if len(old.Signatures) > 0 {
					return nil
				}
			}
		}
		return b.Put([]byte(purchaseKey), data)
	})
}

// SaveSignatures stores the signatures given for a purchase. It refuses to
// replace an existing record with different blinded messages: one purchase
// gets one set of signatures.
func (s *Store) SaveSignatures(purchaseKey, keyset string, blinded, signatures [][]byte) error {
	rec := signatureRecord{Keyset: keyset}
	for _, b := range blinded {
		rec.Blinded = append(rec.Blinded, base64.StdEncoding.EncodeToString(b))
	}
	for _, sig := range signatures {
		rec.Signatures = append(rec.Signatures, base64.StdEncoding.EncodeToString(sig))
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketRequests))
		if existing := b.Get([]byte(purchaseKey)); existing != nil {
			var old signatureRecord
			if json.Unmarshal(existing, &old) == nil && old.Blinded != nil && !sameStrings(old.Blinded, rec.Blinded) {
				return fmt.Errorf("seller: purchase %s already has different blinded messages", purchaseKey)
			}
		}
		return b.Put([]byte(purchaseKey), data)
	})
}

// LoadSignatures returns the signatures already given for a purchase.
func (s *Store) LoadSignatures(purchaseKey string) (keyset string, signatures [][]byte, ok bool, err error) {
	var data []byte
	if err := s.db.View(func(tx *bolt.Tx) error {
		data = append([]byte(nil), tx.Bucket([]byte(bucketRequests)).Get([]byte(purchaseKey))...)
		return nil
	}); err != nil {
		return "", nil, false, err
	}
	if data == nil {
		return "", nil, false, nil
	}
	var rec signatureRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return "", nil, false, err
	}
	for _, s := range rec.Signatures {
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return "", nil, false, err
		}
		signatures = append(signatures, raw)
	}
	return rec.Keyset, signatures, true, nil
}

func marshalPKCS1(priv *rsa.PrivateKey) []byte {
	return x509.MarshalPKCS1PrivateKey(priv)
}

func parsePKCS1(raw []byte) (*rsa.PrivateKey, error) {
	return x509.ParsePKCS1PrivateKey(raw)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
