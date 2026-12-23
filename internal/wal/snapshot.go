package wal

import "time"

// Snapshot is the manifest of a compacted repository state: one complete pack
// plus the ref values at Seq. The pack is a separate immutable object.
type Snapshot struct {
	Version   int               `json:"version"`
	Repo      string            `json:"repo"`
	Seq       uint64            `json:"seq"`
	Refs      map[string]string `json:"refs"`
	Pack      *PackRef          `json:"pack,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}
