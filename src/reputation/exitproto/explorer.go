package exitproto

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Explorer fetches block headers from two independent explorers and requires
// them to agree. It implements HeaderSource.
type Explorer struct {
	// Mempool and Blockstream are base URLs; empty means the public host.
	Mempool     string
	Blockstream string
	Client      *http.Client
}

// Header returns the block header at height, checked against its hash and
// target, and agreed by both explorers.
func (e Explorer) Header(ctx context.Context, height uint32) ([]byte, error) {
	type source struct {
		name string
		base string
	}
	sources := []source{
		{"mempool.space", orDefault(e.Mempool, "https://mempool.space")},
		{"blockstream.info", orDefault(e.Blockstream, "https://blockstream.info")},
	}
	var first []byte
	for _, src := range sources {
		header, err := e.fetch(ctx, src.base, height)
		if err != nil {
			return nil, fmt.Errorf("explorer %s: %w", src.name, err)
		}
		if first == nil {
			first = header
			continue
		}
		if string(header) != string(first) {
			return nil, fmt.Errorf("explorer %s disagrees with the other explorer at height %d", src.name, height)
		}
	}
	if first == nil {
		return nil, fmt.Errorf("no explorer configured")
	}
	return first, nil
}

func (e Explorer) fetch(ctx context.Context, base string, height uint32) ([]byte, error) {
	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	base = strings.TrimRight(base, "/")
	hashBody, err := get(ctx, client, fmt.Sprintf("%s/api/block-height/%d", base, height))
	if err != nil {
		return nil, err
	}
	hash := strings.TrimSpace(string(hashBody))
	if len(hash) != 64 {
		return nil, fmt.Errorf("block height %d answered %q, not a hash", height, hash)
	}
	headerBody, err := get(ctx, client, fmt.Sprintf("%s/api/block/%s/header", base, hash))
	if err != nil {
		return nil, err
	}
	header, err := HexDecode(strings.TrimSpace(string(headerBody)))
	if err != nil {
		return nil, fmt.Errorf("header is not hex: %w", err)
	}
	if len(header) != 80 {
		return nil, fmt.Errorf("header is %d bytes, want 80", len(header))
	}
	gotHash, err := BlockHash(header)
	if err != nil {
		return nil, err
	}
	if Hex(gotHash[:]) != hash {
		return nil, fmt.Errorf("header hash %s does not match %s", Hex(gotHash[:]), hash)
	}
	most := MostTarget()
	if !ProofOfWork(header, &most) {
		return nil, fmt.Errorf("header at height %d does not have the work its target names", height)
	}
	return header, nil
}

func get(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<16))
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
