package fipspurchase

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// IntentOwner serializes an invocation and its terminal transition. The returned
// store is scoped to the ownership lifetime and must not escape release.
// Custom durable stores must implement this contract for concurrent use.
type IntentOwner interface {
	Own(context.Context, string) (IntentStore, func(), error)
}

func ownIntent(ctx context.Context, s IntentStore, id string) (IntentStore, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if owner, ok := s.(IntentOwner); ok {
		return owner.Own(ctx, id)
	}
	// Legacy/test stores retain their existing single-owner contract.
	return s, func() {}, nil
}

// Own uses a persistent sidecar inode, never the atomically replaced JSON inode.
// Never unlink lock files: doing so can give two processes different lock inodes.
func (s FileIntentStore) Own(ctx context.Context, id string) (IntentStore, func(), error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\\x00") {
		return nil, nil, fmt.Errorf("fipspurchase: unsafe intent key")
	}
	if s.Dir == "" {
		return nil, nil, fmt.Errorf("fipspurchase: no state directory")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(s.Dir, 0700); err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, id+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			f.Close()
			return nil, nil, err
		}
		acquired, err := tryIntentLock(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		if acquired {
			return ownedFileStore{s}, func() { _ = f.Close() }, nil
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			f.Close()
			return nil, nil, ctx.Err()
		case <-timer.C:
		}
	}
}

type ownedFileStore struct{ FileIntentStore }

func (s ownedFileStore) Close(ctx context.Context, id string, action Action) error {
	return s.FileIntentStore.closeOwned(ctx, id, action)
}
