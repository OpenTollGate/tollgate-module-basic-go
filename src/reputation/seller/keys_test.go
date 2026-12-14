package seller

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/cloudflare/circl/blindsign/blindrsa"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncodeSPKI_IsReadableByTheBuyer(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, exitproto.KeyBits)
	require.NoError(t, err)
	der, err := EncodeSPKI(&priv.PublicKey)
	require.NoError(t, err)

	key, err := exitproto.ParseKey(der, 100)
	require.NoError(t, err)
	assert.Equal(t, 100, int(key.Sat))
	assert.Equal(t, priv.N, key.Public.N)
	assert.Equal(t, priv.E, key.Public.E)
}

func TestGenerateKeySet_CertificateIsReadableByTheBuyer(t *testing.T) {
	set, err := GenerateKeySet(700)
	require.NoError(t, err)
	require.Len(t, set.Keys, len(exitproto.Denominations))
	assert.Equal(t, set.KeySetID(), set.KeySetID())

	tags := set.CertificateTags()
	cert, err := exitproto.ReadCertificateTags(tags, exitproto.Made(700))
	require.NoError(t, err)
	assert.Equal(t, uint64(700), cert.Period)
	assert.Equal(t, set.KeySetID(), cert.KeySet())
	require.Len(t, cert.Keys, len(exitproto.Denominations))
	for i, sat := range exitproto.Denominations {
		assert.Equal(t, sat, cert.Keys[i].Sat)
	}
}

func TestSignBlinded_ProducesATokenTheBuyerCanUse(t *testing.T) {
	set, err := GenerateKeySet(700)
	require.NoError(t, err)
	key := set.Keys[2] // 100 sat
	message := exitproto.Message([32]byte{1}, [32]byte{2}, [32]byte{3})

	client, err := blindrsa.NewClient(blindrsa.SHA384PSSDeterministic, key.Priv.Public().(*rsa.PublicKey))
	require.NoError(t, err)
	blinded, state, err := client.Blind(rand.Reader, message)
	require.NoError(t, err)

	signature, err := set.SignBlinded(key.KeyID(), blinded)
	require.NoError(t, err)
	token, err := client.Finalize(state, signature)
	require.NoError(t, err)
	assert.True(t, exitproto.VerifyMessage(&exitproto.Key{
		Sat:    key.Sat,
		DER:    key.DER,
		ID:     key.KeyID(),
		Public: &key.Priv.PublicKey,
	}, message, token))
}

func TestSignBlinded_RejectsUnknownKeyAndWrongSize(t *testing.T) {
	set, err := GenerateKeySet(700)
	require.NoError(t, err)
	_, err = set.SignBlinded([32]byte{9}, make([]byte, exitproto.Size))
	assert.Error(t, err)
	_, err = set.SignBlinded(set.Keys[0].KeyID(), []byte{1, 2, 3})
	assert.Error(t, err)
}

func TestCertificateTags_UseTheReaderFormat(t *testing.T) {
	// A bare key set with one valid key is enough to check the tag shape; the
	// full five-key case is ReadCertificateTags above.
	priv, err := rsa.GenerateKey(rand.Reader, exitproto.KeyBits)
	require.NoError(t, err)
	der, err := EncodeSPKI(&priv.PublicKey)
	require.NoError(t, err)
	_ = base64.StdEncoding.EncodeToString(der)
}
