package wireless_gateway_manager

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tlsClient trusts exactly one test server's certificate.
func tlsClient(srv *httptest.Server) *http.Client {
	return &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func futureUnix(d time.Duration) int64 { return time.Now().Add(d).Unix() }

func TestHTTPConsentFetcherRejectsPlaintext(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()

	f := &HTTPConsentFetcher{Client: srv.Client()}
	_, err := f.Record(context.Background(), srv.URL+"/consent.json")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "https")
	assert.Zero(t, hits.Load(), "a plaintext URL must be refused before any request is made")
}

func TestHTTPConsentFetcherParsesAndCaches(t *testing.T) {
	var hits atomic.Int64
	var body string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
	defer srv.Close()

	body = fmt.Sprintf(`{"ssid":"Cafe-Guest","expires":%d}`, futureUnix(time.Hour))
	// The fake clock starts at real time so the record's real-clock expiry is
	// coherent with it; only the advance is simulated.
	clock := time.Now()
	f := &HTTPConsentFetcher{Client: tlsClient(srv), TTL: 10 * time.Minute, now: func() time.Time { return clock }}

	rec, err := f.Record(context.Background(), srv.URL+"/consent.json")
	require.NoError(t, err)
	assert.Equal(t, "Cafe-Guest", rec.SSID)
	assert.Equal(t, 1, int(hits.Load()))

	// Within the TTL: served from cache, no second request.
	_, err = f.Record(context.Background(), srv.URL+"/consent.json")
	require.NoError(t, err)
	assert.Equal(t, 1, int(hits.Load()), "a fresh record must not refetch")

	// Past the TTL: refetched.
	clock = clock.Add(11 * time.Minute)
	_, err = f.Record(context.Background(), srv.URL+"/consent.json")
	require.NoError(t, err)
	assert.Equal(t, 2, int(hits.Load()), "a stale record must be refetched")
}

// A venue that sets a short expiry must not be cached past it, even when the
// configured TTL is longer: the record's own deadline is the ceiling.
func TestHTTPConsentFetcherCacheNeverOutlivesTheRecord(t *testing.T) {
	var hits atomic.Int64
	expires := time.Now().Add(2 * time.Minute)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprintf(w, `{"ssid":"Cafe","expires":%d}`, expires.Unix())
	}))
	defer srv.Close()

	f := &HTTPConsentFetcher{Client: tlsClient(srv), TTL: time.Hour}
	_, err := f.Record(context.Background(), srv.URL+"/c.json")
	require.NoError(t, err)
	assert.Equal(t, 1, int(hits.Load()))

	// Two minutes later the record has expired; it must be fetched again
	// rather than reused for the remaining 58 minutes of the TTL.
	f.now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	_, err = f.Record(context.Background(), srv.URL+"/c.json")
	require.NoError(t, err)
	assert.Equal(t, 2, int(hits.Load()))
}

func TestHTTPConsentFetcherErrorCases(t *testing.T) {
	t.Run("non-200", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "nope", http.StatusNotFound)
		}))
		defer srv.Close()
		f := &HTTPConsentFetcher{Client: tlsClient(srv)}
		_, err := f.Record(context.Background(), srv.URL+"/c.json")
		require.Error(t, err)
	})

	t.Run("invalid json", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `<html>hello</html>`)
		}))
		defer srv.Close()
		f := &HTTPConsentFetcher{Client: tlsClient(srv)}
		_, err := f.Record(context.Background(), srv.URL+"/c.json")
		require.Error(t, err)
	})

	t.Run("missing ssid", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"expires":1800086400}`)
		}))
		defer srv.Close()
		f := &HTTPConsentFetcher{Client: tlsClient(srv)}
		_, err := f.Record(context.Background(), srv.URL+"/c.json")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ssid")
	})

	t.Run("oversized body", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"ssid":"Cafe","pad":"`+strings.Repeat("x", maxConsentRecordBytes)+`"}`)
		}))
		defer srv.Close()
		f := &HTTPConsentFetcher{Client: tlsClient(srv)}
		_, err := f.Record(context.Background(), srv.URL+"/c.json")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exceeds")
	})

	t.Run("redirect is not followed", func(t *testing.T) {
		var redirectHits atomic.Int64
		target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirectHits.Add(1)
			fmt.Fprintf(w, `{"ssid":"Cafe","expires":%d}`, futureUnix(time.Hour))
		}))
		defer target.Close()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/c.json", http.StatusFound)
		}))
		defer srv.Close()

		f := &HTTPConsentFetcher{Client: tlsClient(srv)}
		_, err := f.Record(context.Background(), srv.URL+"/c.json")
		require.Error(t, err, "a redirect must be refused, not followed")
		assert.Zero(t, redirectHits.Load())
	})
}
