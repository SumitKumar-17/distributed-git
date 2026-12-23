// Package storage defines the object store contract used by every durable
// component. The only coordination primitive is compare-and-swap on one key.
package storage

import (
	"context"
	"errors"
)

var (
	ErrNotFound           = errors.New("storage: not found")
	ErrPreconditionFailed = errors.New("storage: precondition failed")
	ErrUnavailable        = errors.New("storage: unavailable")
)

// Version is an opaque version token (an ETag). The empty Version means
// "the object must not exist" when used as a PutIf precondition.
type Version string

// Store is an S3-like object store with single-key CAS.
type Store interface {
	// Get returns the object and its version.
	Get(ctx context.Context, key string) ([]byte, Version, error)
	// GetIfChanged returns notModified=true (and no data) when the stored
	// version equals have. Otherwise it behaves like Get.
	GetIfChanged(ctx context.Context, key string, have Version) (data []byte, v Version, notModified bool, err error)
	// Put writes an object unconditionally. Used for immutable keys only.
	Put(ctx context.Context, key string, data []byte) (Version, error)
	// PutIf writes only if the current version equals expected (empty means
	// absent). Returns ErrPreconditionFailed otherwise.
	PutIf(ctx context.Context, key string, data []byte, expected Version) (Version, error)
	Delete(ctx context.Context, key string) error
	// List returns keys with the given prefix in lexical order.
	List(ctx context.Context, prefix string) ([]string, error)
}
