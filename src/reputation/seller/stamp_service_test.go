package seller

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenTollGate/tollgate-module-basic-go/src/reputation/exitproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pendingProof(committed []byte, calendar string) []byte {
	out := append([]byte(exitproto.OTSHead()), committed...)
	out = append(out, 0x00)
	out = append(out, []byte(otsPendingTag)...)
	out = append(out, varbytesEncode(varbytesEncode([]byte(calendar)))...)
	return out
}

func bitcoinProof(committed []byte, height uint32) []byte {
	out := append([]byte(exitproto.OTSHead()), committed...)
	out = append(out, 0x00)
	out = append(out, []byte(otsBitcoinTag)...)
	h, _ := marshalVaruint(uint64(height))
	out = append(out, varbytesEncode(h)...)
	return out
}

func headerWithRoot(root []byte, when uint64) []byte {
	header := make([]byte, 80)
	copy(header[36:68], root)
	binary.LittleEndian.PutUint32(header[68:72], uint32(when))
	return header
}

func TestStamp_SubmitThenCalendarProof(t *testing.T) {
	oldHTTP, oldGET := stampHTTP, stampGET
	t.Cleanup(func() { stampHTTP, stampGET = oldHTTP, oldGET })
	stampHTTP = func(_ context.Context, _ string, body []byte, _ string) (int, []byte, error) {
		return 200, pendingProof(body, "https://alice.btc.calendar.opentimestamps.org"), nil
	}
	now := time.Now().UTC()
	header := headerWithRoot(nil, uint64(now.Unix()))
	height := uint32(900001)
	stampGET = func(context.Context, string, string) (int, []byte, error) {
		return 404, nil, nil
	}

	store, err := OpenStore(filepath.Join(t.TempDir(), "seller.db"))
	require.NoError(t, err)
	defer store.Close()
	svc := NewService(store)
	svc.Headers = fakeHeaders{height: height, header: header}

	var cert [32]byte
	cert[0] = 0xab
	proof, err := svc.Stamp(context.Background(), cert, exitproto.PeriodOf(uint64(now.Unix())), uint64(now.Unix()))
	require.NoError(t, err)
	assert.Nil(t, proof, "first pass only submits")

	// The calendar must answer with the committed digest, not zeros. Read it
	// back from the pending record and build the reply in stampGET.
	rec, ok, err := store.LoadStamp(hex.EncodeToString(cert[:]))
	require.NoError(t, err)
	require.True(t, ok)
	require.NotEmpty(t, rec.Committed)
	committed, err := hex.DecodeString(rec.Committed)
	require.NoError(t, err)
	header = headerWithRoot(committed, uint64(now.Unix()))
	svc.Headers = fakeHeaders{height: height, header: header}
	stampGET = func(_ context.Context, _ string, _ string) (int, []byte, error) {
		return 200, bitcoinProof(committed, height), nil
	}
	proof, err = svc.Stamp(context.Background(), cert, exitproto.PeriodOf(uint64(now.Unix())), uint64(now.Unix()))
	require.NoError(t, err)
	require.NotNil(t, proof)
	assert.Equal(t, height, proof.Height)
	parsed, err := exitproto.ReadOTS(proof.OTS)
	require.NoError(t, err)
	assert.Equal(t, height, parsed.Height)
	assert.Equal(t, committed, parsed.Message[:])
}

type fakeHeaders struct {
	height uint32
	header []byte
}

func (f fakeHeaders) Header(_ context.Context, height uint32) ([]byte, error) {
	if height != f.height {
		return nil, assert.AnError
	}
	return f.header, nil
}

func TestStamp_NoAggregatorIsWaiting(t *testing.T) {
	oldHTTP := stampHTTP
	t.Cleanup(func() { stampHTTP = oldHTTP })
	stampHTTP = func(context.Context, string, []byte, string) (int, []byte, error) {
		return 500, nil, assert.AnError
	}
	store, err := OpenStore(filepath.Join(t.TempDir(), "seller.db"))
	require.NoError(t, err)
	defer store.Close()
	svc := NewService(store)
	var cert [32]byte
	proof, err := svc.Stamp(context.Background(), cert, 700, uint64(time.Now().Unix()))
	require.NoError(t, err)
	assert.Nil(t, proof)
}

func TestLiveAggregator_AcceptsTheDigest(t *testing.T) {
	if os.Getenv("TOLLGATE_OTS_LIVE") != "1" {
		t.Skip("set TOLLGATE_OTS_LIVE=1 to ask the public aggregators")
	}
	oldHTTP := stampHTTP
	t.Cleanup(func() { stampHTTP = oldHTTP })
	store, err := OpenStore(filepath.Join(t.TempDir(), "seller.db"))
	require.NoError(t, err)
	defer store.Close()
	svc := NewService(store)
	var cert [32]byte
	cert[0] = 0x42
	now := time.Now().UTC()
	_, err = svc.Stamp(context.Background(), cert, exitproto.PeriodOf(uint64(now.Unix())), uint64(now.Unix()))
	require.NoError(t, err)
	rec, ok, err := store.LoadStamp(hex.EncodeToString(cert[:]))
	require.NoError(t, err)
	require.True(t, ok)
	assert.NotEmpty(t, rec.Committed)
	t.Logf("calendar=%s committed=%s", rec.Calendar, rec.Committed)
}
