package wal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

// Stage uploads the pack and the WAL entry under keys unique to this attempt
// (see Attempt), so a retry never rewrites an object that garbage collection
// may be deleting. Idempotency is by entry id, resolved by the index at
// publication. Nothing staged is visible to readers until index.Publish
// succeeds, and the entry must be published within index.Options.MaxStageAge
// of its CreatedAt.
func Stage(ctx context.Context, st storage.Store, repo, id, node string, pack []byte, updates []RefUpdate) (*Entry, error) {
	at := NewAttempt()
	e := &Entry{Repo: repo, ID: id, Kind: KindPush, Node: node, CreatedAt: at.Stamp, RefUpdates: updates,
		Key: AttemptEntryKey(repo, id, at)}
	if len(pack) > 0 {
		h := sha256.Sum256(pack)
		sha := hex.EncodeToString(h[:])
		e.Pack = &PackRef{Key: AttemptPackKey(repo, sha, at), SHA256: sha, Size: int64(len(pack))}
		if _, err := st.Put(ctx, e.Pack.Key, pack); err != nil {
			return nil, err
		}
	}
	b, err := e.Encode()
	if err != nil {
		return nil, err
	}
	if _, err := st.Put(ctx, e.Key, b); err != nil {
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
	e, err := Decode(b)
	if err != nil {
		return nil, err
	}
	e.Key = key
	return e, nil
}
