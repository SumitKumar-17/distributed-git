// Package index implements the durable per-repository index and the
// compare-and-swap publication protocol. The index is the single mutable
// object that linearizes all writes to a repository.
package index

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/storage"
	"github.com/SumitKumar-17/distributed-git/internal/wal"
)

const (
	Version     = 1
	maxRecentID = 256
)

// Pointer references one WAL entry. A plain push covers exactly Seq. A
// compaction pointer covers [From, Seq] and replaces the pointers it merged.
type Pointer struct {
	Seq    uint64 `json:"seq"`
	From   uint64 `json:"from,omitempty"`
	ID     string `json:"id"`
	Key    string `json:"key"`
	Size   int64  `json:"size"`
	Kind   string `json:"kind,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// Start is the first sequence number the pointer covers.
func (p Pointer) Start() uint64 {
	if p.From > 0 {
		return p.From
	}
	return p.Seq
}

type Index struct {
	Version int    `json:"version"`
	Repo    string `json:"repo"`
	LastSeq uint64 `json:"last_seq"`
	// Frontier is the highest sequence covered by a compaction pointer.
	Frontier  uint64            `json:"frontier"`
	Entries   []Pointer         `json:"entries"`
	Refs      map[string]string `json:"refs"`
	RecentIDs []string          `json:"recent_ids"`
	UpdatedAt time.Time         `json:"updated_at"`
	UpdatedBy string            `json:"updated_by"`
}

// RefConflict is returned when a push's expected old value no longer matches.
type RefConflict struct {
	Ref, Want, Have string
}

func (c *RefConflict) Error() string {
	return fmt.Sprintf("index: ref %s is %q, push expected %q", c.Ref, c.Have, c.Want)
}

var ErrTooManyRetries = errors.New("index: publish gave up after repeated CAS conflicts")

// ErrStageExpired rejects an entry that waited longer than MaxStageAge between
// staging and publication. Garbage collection may delete such an entry at any
// moment, so the caller must stage it again (a new attempt) and retry.
var ErrStageExpired = errors.New("index: staged entry is past its publish deadline, stage it again")

// ErrStagedMissing is returned by the optional VerifyStaged check when the
// entry or its pack is no longer in the object store.
var ErrStagedMissing = errors.New("index: staged entry or pack is missing, stage it again")

// DefaultMaxStageAge is the publish deadline: the longest time between the
// start of staging (Entry.CreatedAt) and the last index CAS attempt that may
// publish the entry. Collect refuses retention below compaction.MinRetention,
// which is a multiple of this value, so a collector never deletes an object
// that a conforming publisher can still publish.
const DefaultMaxStageAge = 5 * time.Minute

func empty(repo string) *Index {
	return &Index{Version: Version, Repo: repo, Refs: map[string]string{}}
}

// Load reads the index. A repository without an index yields an empty one
// with version "" (usable as the create-if-absent precondition).
func Load(ctx context.Context, st storage.Store, repo string) (*Index, storage.Version, error) {
	b, v, err := st.Get(ctx, wal.IndexKey(repo))
	if errors.Is(err, storage.ErrNotFound) {
		return empty(repo), "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return decode(b, v)
}

// LoadIfChanged is the freshness probe: notModified is true when the stored
// version still equals have.
func LoadIfChanged(ctx context.Context, st storage.Store, repo string, have storage.Version) (*Index, storage.Version, bool, error) {
	b, v, nm, err := st.GetIfChanged(ctx, wal.IndexKey(repo), have)
	if errors.Is(err, storage.ErrNotFound) {
		return empty(repo), "", have == "", nil
	}
	if err != nil || nm {
		return nil, v, nm, err
	}
	idx, v, err := decode(b, v)
	return idx, v, false, err
}

func decode(b []byte, v storage.Version) (*Index, storage.Version, error) {
	var idx Index
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, "", fmt.Errorf("index: decode: %w", err)
	}
	if idx.Refs == nil {
		idx.Refs = map[string]string{}
	}
	return &idx, v, nil
}

func (ix *Index) clone() *Index {
	c := *ix
	c.Entries = append([]Pointer(nil), ix.Entries...)
	c.RecentIDs = append([]string(nil), ix.RecentIDs...)
	c.Refs = make(map[string]string, len(ix.Refs))
	for k, v := range ix.Refs {
		c.Refs[k] = v
	}
	return &c
}

func (ix *Index) hasID(id string) (uint64, bool) {
	for _, p := range ix.Entries {
		if p.ID == id {
			return p.Seq, true
		}
	}
	for _, r := range ix.RecentIDs {
		if r == id {
			return 0, true
		}
	}
	return 0, false
}

// CheckRefs validates expected old values against current refs.
func (ix *Index) CheckRefs(updates []wal.RefUpdate) error {
	if err := wal.ValidateRefNames(updates); err != nil {
		return err
	}
	for _, u := range updates {
		cur := ix.Refs[u.Ref]
		if wal.IsZero(cur) && wal.IsZero(u.Old) {
			continue
		}
		if cur != u.Old {
			return &RefConflict{Ref: u.Ref, Want: u.Old, Have: cur}
		}
	}
	return nil
}

// Result describes a successful publication.
type Result struct {
	Seq       uint64
	Duplicate bool // the entry id was already published
	Attempts  int
	Index     *Index
	Version   storage.Version
}

type Options struct {
	Node        string
	MaxAttempts int
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	// MaxStageAge is the publish deadline measured from Entry.CreatedAt (zero
	// means DefaultMaxStageAge, negative disables the check). Entries with a
	// zero CreatedAt (not produced by wal.Stage) are never rejected.
	MaxStageAge time.Duration
	// VerifyStaged makes every publication confirm, right before the CAS,
	// that the entry object and its pack still exist (one LIST per distinct
	// key, issued concurrently, cached across CAS retries of one call). It
	// narrows the unbounded-clock-skew hole of the deadline argument: a
	// publisher whose clock is far behind a collector's can pass its own age
	// check after the collector deleted its objects. The check leaves only the
	// window between the LIST and the CAS. Zero value off here so low level
	// callers choose; refs.Manager turns it on by default.
	VerifyStaged bool
}

func (o *Options) defaults() {
	if o.MaxAttempts == 0 {
		o.MaxAttempts = 64
	}
	if o.BaseBackoff == 0 {
		o.BaseBackoff = 2 * time.Millisecond
	}
	if o.MaxBackoff == 0 {
		o.MaxBackoff = 100 * time.Millisecond
	}
	if o.MaxStageAge == 0 {
		o.MaxStageAge = DefaultMaxStageAge
	}
}

// exists reports whether key is present, using one LIST (no data transfer).
func exists(ctx context.Context, st storage.Store, key string) (bool, error) {
	keys, err := st.List(ctx, key)
	if err != nil {
		return false, err
	}
	for _, k := range keys {
		if k == key {
			return true, nil
		}
	}
	return false, nil
}

// BatchResult is the outcome for one entry of a PublishBatch call.
type BatchResult struct {
	*Result
	Err error
}

// Publish appends a staged WAL entry to the repository index using CAS. It
// returns *RefConflict if an expected old ref value is stale, which is the
// loser's outcome when two pushes race on the same ref. It is idempotent per
// entry id: a retry after a lost acknowledgement reports Duplicate.
func Publish(ctx context.Context, st storage.Store, e *wal.Entry, opt Options) (*Result, error) {
	rs, err := PublishBatch(ctx, st, []*wal.Entry{e}, opt)
	if err != nil {
		return nil, err
	}
	return rs[0].Result, rs[0].Err
}

// PublishBatch appends several staged entries with a single CAS (group
// commit). Entries are applied in order against the progressively updated
// refs, so two entries in one batch that expect the same old ref value behave
// exactly like two racing pushes: the first wins and the second gets a
// *RefConflict. Entries are accepted or rejected individually; a non-nil
// error return means the whole batch failed (outage, retries exhausted).
func PublishBatch(ctx context.Context, st storage.Store, entries []*wal.Entry, opt Options) ([]BatchResult, error) {
	opt.defaults()
	if len(entries) == 0 {
		return nil, nil
	}
	repo := entries[0].Repo
	key := wal.IndexKey(repo)
	var lastErr error
	verified := map[string]bool{}
	for attempt := 1; attempt <= opt.MaxAttempts; attempt++ {
		cur, ver, err := Load(ctx, st, repo)
		if err != nil {
			if !retryable(err) {
				return nil, err
			}
			lastErr = err
			if err := backoff(ctx, opt, attempt); err != nil {
				return nil, err
			}
			continue
		}
		next := cur.clone()
		results := make([]BatchResult, len(entries))
		accepted := 0
		inBatch := map[string]uint64{}
		var missing map[string]bool
		if opt.VerifyStaged {
			var need []*wal.Entry
			for _, e := range entries {
				if _, dup := next.hasID(e.ID); dup {
					continue
				}
				if opt.MaxStageAge > 0 && !e.CreatedAt.IsZero() && time.Since(e.CreatedAt) > opt.MaxStageAge {
					continue
				}
				need = append(need, e)
			}
			var err error
			if missing, err = verifyStaged(ctx, st, need, verified); err != nil {
				if !retryable(err) {
					return nil, err
				}
				lastErr = err
				if err := backoff(ctx, opt, attempt); err != nil {
					return nil, err
				}
				continue
			}
		}
		for i, e := range entries {
			if seq, dup := next.hasID(e.ID); dup {
				results[i] = BatchResult{Result: &Result{Seq: seq, Duplicate: true, Attempts: attempt}}
				continue
			}
			if seq, dup := inBatch[e.ID]; dup {
				results[i] = BatchResult{Result: &Result{Seq: seq, Duplicate: true, Attempts: attempt}}
				continue
			}
			if opt.MaxStageAge > 0 && !e.CreatedAt.IsZero() && time.Since(e.CreatedAt) > opt.MaxStageAge {
				results[i] = BatchResult{Err: ErrStageExpired}
				continue
			}
			if opt.VerifyStaged && missing[e.ID] {
				results[i] = BatchResult{Err: ErrStagedMissing}
				continue
			}
			if err := next.CheckRefs(e.RefUpdates); err != nil {
				results[i] = BatchResult{Err: err}
				continue
			}
			next.LastSeq++
			ptr := Pointer{Seq: next.LastSeq, ID: e.ID, Key: e.StoredKey(), Kind: string(e.Kind)}
			if e.Pack != nil {
				ptr.Size = e.Pack.Size
			}
			next.Entries = append(next.Entries, ptr)
			for _, u := range e.RefUpdates {
				if wal.IsZero(u.New) {
					delete(next.Refs, u.Ref)
				} else {
					next.Refs[u.Ref] = u.New
				}
			}
			next.RecentIDs = append(next.RecentIDs, e.ID)
			inBatch[e.ID] = next.LastSeq
			results[i] = BatchResult{Result: &Result{Seq: next.LastSeq, Attempts: attempt}}
			accepted++
		}
		if n := len(next.RecentIDs); n > maxRecentID {
			next.RecentIDs = next.RecentIDs[n-maxRecentID:]
		}
		if accepted == 0 {
			for i := range results {
				if results[i].Result != nil {
					results[i].Index, results[i].Version = cur, ver
				}
			}
			return results, nil // nothing to write: all duplicates or conflicts
		}
		next.UpdatedAt = time.Now().UTC()
		next.UpdatedBy = opt.Node
		b, err := json.Marshal(next)
		if err != nil {
			return nil, err
		}
		nv, err := st.PutIf(ctx, key, b, ver)
		if err == nil {
			for i := range results {
				if results[i].Result != nil {
					results[i].Index, results[i].Version = next, nv
				}
			}
			return results, nil
		}
		if !errors.Is(err, storage.ErrPreconditionFailed) && !retryable(err) {
			return nil, err
		}
		lastErr = err
		if err := backoff(ctx, opt, attempt); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("%w (last error: %v)", ErrTooManyRetries, lastErr)
}

// Exists reports whether key is present, using one LIST (no data transfer).
func Exists(ctx context.Context, st storage.Store, key string) (bool, error) {
	return exists(ctx, st, key)
}

// verifyStaged checks the entry object and pack of every entry, all distinct
// keys concurrently (one round trip of latency for the batch), and returns the
// ids of entries with a missing object. Positive answers are cached for the
// duration of one PublishBatch call (objects are immutable and the deadline
// bounds how long the cache can be trusted).
func verifyStaged(ctx context.Context, st storage.Store, es []*wal.Entry, cache map[string]bool) (map[string]bool, error) {
	var keys []string
	seen := map[string]bool{}
	for _, e := range es {
		ks := []string{e.StoredKey()}
		if e.Pack != nil {
			ks = append(ks, e.Pack.Key)
		}
		for _, k := range ks {
			if !cache[k] && !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	found := make([]bool, len(keys))
	errs := make([]error, len(keys))
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i, k := range keys {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			found[i], errs[i] = exists(ctx, st, k)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	for i, k := range keys {
		if found[i] {
			cache[k] = true
		}
	}
	missing := map[string]bool{}
	for _, e := range es {
		if !cache[e.StoredKey()] || (e.Pack != nil && !cache[e.Pack.Key]) {
			missing[e.ID] = true
		}
	}
	return missing, nil
}

func retryable(err error) bool {
	return errors.Is(err, storage.ErrUnavailable) || errors.Is(err, storage.ErrInjected)
}

func backoff(ctx context.Context, o Options, attempt int) error {
	d := o.BaseBackoff << min(attempt-1, 10)
	if d > o.MaxBackoff {
		d = o.MaxBackoff
	}
	d = d/2 + time.Duration(rand.Int63n(int64(d/2)+1))
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
