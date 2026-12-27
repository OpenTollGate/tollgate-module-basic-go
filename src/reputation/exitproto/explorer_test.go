package exitproto

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func headerVector(t *testing.T) (header, hash string, height uint32) {
	t.Helper()
	raw := loadVectors(t, "stamps")
	var cases []struct {
		Header string `json:"header"`
		Hash   string `json:"hash"`
	}
	require.NoError(t, json.Unmarshal(raw["headers"], &cases))
	require.NotEmpty(t, cases)
	return cases[0].Header, cases[0].Hash, 900000
}

func explorerServer(t *testing.T, hash, header string, status int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, "nope", status)
			return
		}
		switch {
		case r.URL.Path == "/api/block-height/900000":
			_, _ = w.Write([]byte(hash))
		case r.URL.Path == "/api/block/"+hash+"/header":
			_, _ = w.Write([]byte(header))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestExplorer_AgreeingSources(t *testing.T) {
	header, hash, height := headerVector(t)
	a := explorerServer(t, hash, header, http.StatusOK)
	b := explorerServer(t, hash, header, http.StatusOK)
	defer a.Close()
	defer b.Close()
	got, err := (Explorer{Mempool: a.URL, Blockstream: b.URL}).Header(context.Background(), height)
	require.NoError(t, err)
	assert.Equal(t, header, Hex(got))
}

func TestExplorer_DisagreementIsAnError(t *testing.T) {
	header, hash, height := headerVector(t)
	other := "ff" + header[2:]
	a := explorerServer(t, hash, header, http.StatusOK)
	b := explorerServer(t, hash, other, http.StatusOK)
	defer a.Close()
	defer b.Close()
	_, err := (Explorer{Mempool: a.URL, Blockstream: b.URL}).Header(context.Background(), height)
	assert.Error(t, err)
}

func TestExplorer_HTTPFailureIsAnError(t *testing.T) {
	_, hash, height := headerVector(t)
	a := explorerServer(t, hash, "", http.StatusInternalServerError)
	defer a.Close()
	_, err := (Explorer{Mempool: a.URL, Blockstream: a.URL}).Header(context.Background(), height)
	assert.Error(t, err)
}
