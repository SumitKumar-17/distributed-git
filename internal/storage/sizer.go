package storage

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strconv"
)

// Sizer is an optional capability: report an object's size without reading
// its body. Callers fall back to Get when a store does not implement it.
type Sizer interface {
	Size(ctx context.Context, key string) (int64, error)
}

// SizeOf returns the size of key, using Sizer when available.
func SizeOf(ctx context.Context, st Store, key string) (int64, error) {
	if sz, ok := st.(Sizer); ok {
		return sz.Size(ctx, key)
	}
	b, _, err := st.Get(ctx, key)
	return int64(len(b)), err
}

func (m *Memory) Size(ctx context.Context, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return 0, ErrNotFound
	}
	return int64(len(o.data)), nil
}

func (f *FS) Size(ctx context.Context, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	p, err := f.path(key)
	if err != nil {
		return 0, err
	}
	fi, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func (s *S3) Size(ctx context.Context, key string) (int64, error) {
	resp, err := s.call(ctx, true, http.MethodHead, key, nil, nil, nil)
	if err != nil {
		return 0, s.wrapNet(ctx, err)
	}
	defer drain(resp)
	switch resp.StatusCode {
	case 200:
		return strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	case 404:
		return 0, ErrNotFound
	default:
		return 0, unavailable("head %s: status %d", key, resp.StatusCode)
	}
}
