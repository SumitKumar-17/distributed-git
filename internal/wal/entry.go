// Package wal defines the immutable write-ahead log entry written to object
// storage for every accepted push or maintenance operation.
//
// An entry is invisible until the repository index (package index) points to
// it. Sequence numbers are therefore assigned by the index, not stored here.
package wal

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const Version = 1

// ZeroSHA is the all zero object id meaning "ref does not exist".
const ZeroSHA = "0000000000000000000000000000000000000000"

// IsZero reports whether an object id denotes absence.
func IsZero(sha string) bool { return sha == "" || strings.Trim(sha, "0") == "" }

type RefUpdate struct {
	Ref string `json:"ref"`
	Old string `json:"old"`
	New string `json:"new"`
}

type PackRef struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type Kind string

const (
	KindPush Kind = "push"
	// KindCompaction replaces a contiguous range of earlier entries with one
	// pack and the full ref state after the range.
	KindCompaction Kind = "compaction"
)

// Range is the inclusive span of sequence numbers a compaction entry covers.
type Range struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
}

type Entry struct {
	Version    int         `json:"version"`
	Repo       string      `json:"repo"`
	ID         string      `json:"id"`
	Kind       Kind        `json:"kind"`
	Node       string      `json:"node"`
	CreatedAt  time.Time   `json:"created_at"`
	Pack       *PackRef    `json:"pack,omitempty"`
	RefUpdates []RefUpdate `json:"ref_updates"`
	// Compaction entries only:
	Range     *Range            `json:"range,omitempty"`
	RefsAfter map[string]string `json:"refs_after,omitempty"`
	Checksum  string            `json:"checksum"`

	// Key is where this entry object lives. It is not part of the encoded
	// entry: Stage and Load fill it in. Empty means the legacy deterministic
	// key EntryKey(repo, id).
	Key string `json:"-"`
}

// StoredKey returns the storage key of the entry.
func (e *Entry) StoredKey() string {
	if e.Key != "" {
		return e.Key
	}
	return EntryKey(e.Repo, e.ID)
}

var ErrCorrupt = errors.New("wal: entry checksum mismatch")

func (e *Entry) sum() string {
	c := *e
	c.Checksum = ""
	b, _ := json.Marshal(&c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Encode serializes the entry, stamping its checksum.
func (e *Entry) Encode() ([]byte, error) {
	if e.Version == 0 {
		e.Version = Version
	}
	if e.ID == "" || e.Repo == "" {
		return nil, errors.New("wal: entry needs repo and id")
	}
	e.Checksum = e.sum()
	return json.Marshal(e)
}

// Decode parses and verifies an entry.
func Decode(b []byte) (*Entry, error) {
	var e Entry
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("wal: decode: %w", err)
	}
	if e.Version != Version {
		return nil, fmt.Errorf("wal: unsupported version %d", e.Version)
	}
	if e.Checksum != e.sum() {
		return nil, ErrCorrupt
	}
	return &e, nil
}

// PackKey and EntryKey are the legacy deterministic keys (content hash, push
// id). New writers use the attempt keys below, which are never written twice.
func PackKey(repo, sha string) string { return "repos/" + repo + "/packs/" + sha + ".pack" }
func EntryKey(repo, id string) string { return "repos/" + repo + "/wal/" + id + ".wal" }
func IndexKey(repo string) string     { return "repos/" + repo + "/index.json" }

// Attempt names one staging attempt. Every object an attempt writes carries
// its stamp and nonce in the key, so no key is ever written twice: a retry of
// the same push, an identical pack uploaded by another push, or a second
// compactor merging the same range all write fresh keys. That removes the
// delete-versus-rewrite race by construction: garbage collection can only
// delete a key whose single writer is long past its publish deadline.
type Attempt struct {
	Stamp time.Time
	Nonce string
}

// NewAttempt starts an attempt at the current time.
func NewAttempt() Attempt {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return Attempt{Stamp: time.Now().UTC(), Nonce: hex.EncodeToString(b[:])}
}

func (a Attempt) suffix() string {
	return strconv.FormatInt(a.Stamp.UnixMilli(), 10) + "-" + a.Nonce
}

// AttemptPackKey is the pack key for one attempt.
func AttemptPackKey(repo, sha string, a Attempt) string {
	return "repos/" + repo + "/packs/" + sha + "." + a.suffix() + ".pack"
}

// AttemptEntryKey is the entry key for one attempt.
func AttemptEntryKey(repo, id string, a Attempt) string {
	return "repos/" + repo + "/wal/" + id + "." + a.suffix() + ".wal"
}

// StagedAt extracts the attempt stamp from an attempt key. It reports false
// for legacy keys, which carry no stamp.
func StagedAt(key string) (time.Time, bool) {
	base := key
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	for _, ext := range []string{".wal", ".pack"} {
		if strings.HasSuffix(base, ext) {
			base = strings.TrimSuffix(base, ext)
			break
		}
	}
	i := strings.LastIndexByte(base, '.')
	if i < 0 {
		return time.Time{}, false
	}
	suf := base[i+1:]
	j := strings.IndexByte(suf, '-')
	if j <= 0 {
		return time.Time{}, false
	}
	ms, err := strconv.ParseInt(suf[:j], 10, 64)
	if err != nil || ms <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(ms).UTC(), true
}
