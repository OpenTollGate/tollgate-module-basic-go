package seller

import (
	"encoding/base64"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testService(t *testing.T, period uint64) *Service {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "seller.db"))
	require.NoError(t, err)
	t.Cleanup(func() { store.Close() })
	s := NewService(store)
	s.now = func() time.Time { return time.Unix(int64(period*exitproto.Period+100), 0) }
	return s
}

func blindedHeaders(t *testing.T, set *KeySet, paid uint64) (string, []string) {
	t.Helper()
	var headers []string
	for i, sat := range exitproto.Split(paid) {
		var key *Key
		for _, candidate := range set.Keys {
			if candidate.Sat == sat {
				key = candidate
				break
			}
		}
		require.NotNil(t, key, "no key for %d sat", sat)
		blinded := make([]byte, exitproto.Size)
		blinded[0] = byte(i + 1)
		id := key.KeyID()
		headers = append(headers, hex.EncodeToString(id[:])+":"+base64.StdEncoding.EncodeToString(blinded))
	}
	return set.KeySetID(), headers
}

func TestService_PrepareAndSignIsIdempotent(t *testing.T) {
	s := testService(t, 700)
	set, err := s.EnsurePeriod(700)
	require.NoError(t, err)

	keyset, headers := blindedHeaders(t, set, 350)
	req, err := s.Prepare("purchase-1", keyset, headers, 350)
	require.NoError(t, err)
	require.Len(t, req.Tokens, len(headers))

	first, err := s.Sign("purchase-1", req)
	require.NoError(t, err)
	require.Len(t, first, len(headers))
	for i, sig := range first {
		assert.Len(t, sig.Signature, exitproto.Size)
		assert.Equal(t, req.Tokens[i].KeyID, sig.KeyID)
	}

	second, err := s.Sign("purchase-1", req)
	require.NoError(t, err)
	require.Len(t, second, len(first))
	for i := range first {
		assert.Equal(t, first[i].Signature, second[i].Signature)
	}
}

func TestService_PrepareRejectsWrongPrice(t *testing.T) {
	s := testService(t, 700)
	set, err := s.EnsurePeriod(700)
	require.NoError(t, err)
	keyset, headers := blindedHeaders(t, set, 350)

	_, err = s.Prepare("purchase-2", keyset, headers, 100)
	assert.Error(t, err)
}

func TestService_PrepareRejectsUnknownKeySetAndBadHeader(t *testing.T) {
	s := testService(t, 700)
	_, err := s.Prepare("purchase-3", "deadbeef", []string{"aa:bb"}, 1)
	assert.Error(t, err)

	set, err := s.EnsurePeriod(700)
	require.NoError(t, err)
	keyset, headers := blindedHeaders(t, set, 10)
	headers[0] = "not-a-header"
	_, err = s.Prepare("purchase-4", keyset, headers, 10)
	assert.Error(t, err)
}

func TestService_CertificateTagsAreReadable(t *testing.T) {
	s := testService(t, 700)
	tags, err := s.CertificateTags(700)
	require.NoError(t, err)
	cert, err := exitproto.ReadCertificateTags(tags, exitproto.Made(700))
	require.NoError(t, err)
	assert.Equal(t, uint64(700), cert.Period)
	require.Len(t, cert.Keys, len(exitproto.Denominations))
}

func TestStore_KeySetRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seller.db")
	store, err := OpenStore(path)
	require.NoError(t, err)
	set, err := GenerateKeySet(701)
	require.NoError(t, err)
	require.NoError(t, store.SaveKeySet(set))
	require.NoError(t, store.Close())

	again, err := OpenStore(path)
	require.NoError(t, err)
	defer again.Close()
	loaded, ok, err := again.LoadKeySet(701)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, set.KeySetID(), loaded.KeySetID())
	require.Len(t, loaded.Keys, len(set.Keys))
}

func TestParseTokenHeader(t *testing.T) {
	blinded := make([]byte, exitproto.Size)
	blinded[0] = 1
	header := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:" + base64.StdEncoding.EncodeToString(blinded)
	key, got, err := parseTokenHeader(header)
	require.NoError(t, err)
	assert.Equal(t, byte(0xaa), key[0])
	assert.Equal(t, blinded, got)

	for _, bad := range []string{"", "aa:bb", "AA:" + base64.StdEncoding.EncodeToString(blinded), "zz:" + base64.StdEncoding.EncodeToString(blinded), "aaaa:!!!!"} {
		_, _, err := parseTokenHeader(bad)
		assert.Error(t, err, bad)
	}
}

func TestService_PrepareRejectsDifferentBlindedForSamePurchase(t *testing.T) {
	s := testService(t, 700)
	set, err := s.EnsurePeriod(700)
	require.NoError(t, err)
	keyset, headers := blindedHeaders(t, set, 10)
	_, err = s.Prepare("same-purchase", keyset, headers, 10)
	require.NoError(t, err)

	changed := append([]string(nil), headers...)
	changed[0] = changed[0][:len(changed[0])-4] + "AAAA"
	_, err = s.Prepare("same-purchase", keyset, changed, 10)
	assert.Error(t, err)
}

func TestService_PrepareAfterSignKeepsTheSignatures(t *testing.T) {
	s := testService(t, 700)
	set, err := s.EnsurePeriod(700)
	require.NoError(t, err)
	keyset, headers := blindedHeaders(t, set, 10)
	req, err := s.Prepare("purchase-again", keyset, headers, 10)
	require.NoError(t, err)
	first, err := s.Sign("purchase-again", req)
	require.NoError(t, err)
	require.Len(t, first, 1)

	// A retry re-prepares the same request; it must not wipe the signatures.
	req, err = s.Prepare("purchase-again", keyset, headers, 10)
	require.NoError(t, err)
	second, err := s.Sign("purchase-again", req)
	require.NoError(t, err)
	require.Len(t, second, 1)
	assert.Equal(t, first[0].Signature, second[0].Signature)
}
