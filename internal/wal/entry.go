// Package wal defines the immutable write-ahead log entry written to object
// storage for every accepted push or maintenance operation.
//
// An entry is invisible until the repository index (package index) points to
// it. Sequence numbers are therefore assigned by the index, not stored here.
package wal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

func PackKey(repo, sha string) string { return "repos/" + repo + "/packs/" + sha + ".pack" }
func EntryKey(repo, id string) string { return "repos/" + repo + "/wal/" + id + ".wal" }
func IndexKey(repo string) string     { return "repos/" + repo + "/index.json" }
