package seller

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stampVector(t *testing.T) (ots []byte, path []otsOp, height uint32) {
	t.Helper()
	pathFile := filepath.Join("..", "testdata", "fips-exit", "30b1afa", "stamps.json")
	data, err := os.ReadFile(pathFile)
	require.NoError(t, err)
	var vectors struct {
		Read []struct {
			Case     string `json:"case"`
			OTS      string `json:"ots"`
			Attested *struct {
				Height uint32 `json:"height"`
			} `json:"attested"`
		} `json:"read"`
	}
	require.NoError(t, json.Unmarshal(data, &vectors))
	require.NotEmpty(t, vectors.Read)
	for _, c := range vectors.Read {
		if c.Attested == nil {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(c.OTS)
		require.NoError(t, err)
		node, err := parseOTS(raw)
		require.NoError(t, err)
		ops, h, ok := bitcoinPath(node, nil)
		require.True(t, ok)
		return raw, ops, h
	}
	t.Fatal("no valid stamp vector")
	return nil, nil, 0
}

func TestParseOTSVectorAndBitcoinPath(t *testing.T) {
	raw, path, height := stampVector(t)
	node, err := parseOTS(raw)
	require.NoError(t, err)
	assert.NotEmpty(t, node.msg)
	_, gotHeight, ok := bitcoinPath(node, nil)
	require.True(t, ok)
	assert.Equal(t, height, gotHeight)
	assert.NotEmpty(t, path)
}

func TestBuildProofIsReadable(t *testing.T) {
	raw, path, height := stampVector(t)
	node, err := parseOTS(raw)
	require.NoError(t, err)
	nonce := make([]byte, 16)
	proof, err := BuildProof(node.msg, nonce, path, height)
	require.NoError(t, err)
	attested, err := exitproto.ReadOTS(proof)
	require.NoError(t, err)
	assert.Equal(t, height, attested.Height)
	assert.Equal(t, node.msg, attested.Digest[:])
}

func TestPendingCalendar(t *testing.T) {
	digest := make([]byte, 32)
	uri := "https://alice.btc.calendar.opentimestamps.org"
	item := append([]byte{0x00}, []byte(otsPendingTag)...)
	item = append(item, varbytesEncode(varbytesEncode([]byte(uri)))...)
	data := append([]byte(exitproto.OTSHead()), digest...)
	data = append(data, item...)
	node, err := parseOTS(data)
	require.NoError(t, err)
	assert.Equal(t, uri, pendingCalendar(node))
	assert.True(t, allowedCalendar(uri))
	assert.False(t, allowedCalendar("https://evil.example/timestamp"))
}
