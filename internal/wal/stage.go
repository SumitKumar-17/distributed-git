package wal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

// Stage uploads the pack and the WAL entry. Both keys are deterministic
// (pack by content hash, entry by id) so retries and duplicates are harmless.
// Nothing staged is visible to readers until index.Publish succeeds.
func Stage(ctx context.Context, st storage.Store, repo, id, node string, pack []byte, updates []RefUpdate) (*Entry, error) {
	e := &Entry{Repo: repo, ID: id, Kind: KindPush, Node: node, CreatedAt: time.Now().UTC(), RefUpdates: updates}
	if len(pack) > 0 {
		h := sha256.Sum256(pack)
		sha := hex.EncodeToString(h[:])
		e.Pack = &PackRef{Key: PackKey(repo, sha), SHA256: sha, Size: int64(len(pack))}
		if _, err := st.Put(ctx, e.Pack.Key, pack); err != nil {
			return nil, err
		}
	}
	b, err := e.Encode()
	if err != nil {
		return nil, err
	}
	if _, err := st.Put(ctx, EntryKey(repo, id), b); err != nil {
		return nil, err
	}
	return e, nil
}

// Load fetches and verifies an entry.
func Load(ctx context.Context, st storage.Store, key string) (*Entry, error) {
	b, _, err := st.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	return Decode(b)
}
