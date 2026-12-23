package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
)

// FS stores objects as files under a root directory. Writes are atomic
// (temp file + rename). CAS is serialized by an flock on a lock file, so it is
// also correct across processes sharing the directory (for example containers
// mounting one volume).
type FS struct {
	root string
	mu   sync.Mutex // flock is per open file description; this orders in-process callers
}

func NewFS(root string) (*FS, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	return &FS{root: root}, nil
}

func (f *FS) path(key string) (string, error) {
	clean := filepath.Clean("/" + key)
	if strings.Contains(key, "..") || clean == "/" {
		return "", fmt.Errorf("storage: bad key %q", key)
	}
	return filepath.Join(f.root, "data", clean), nil
}

func (f *FS) lock() (func(), error) {
	f.mu.Lock()
	lf, err := os.OpenFile(filepath.Join(f.root, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		f.mu.Unlock()
		return nil, err
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		lf.Close()
		f.mu.Unlock()
		return nil, err
	}
	return func() { syscall.Flock(int(lf.Fd()), syscall.LOCK_UN); lf.Close(); f.mu.Unlock() }, nil
}

func (f *FS) read(key string) ([]byte, Version, error) {
	p, err := f.path(key)
	if err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	return b, versionOf(b), nil
}

func (f *FS) write(key string, data []byte) (Version, error) {
	p, err := f.path(key)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return "", err
	}
	return versionOf(data), nil
}

func (f *FS) Get(ctx context.Context, key string) ([]byte, Version, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return f.read(key)
}

func (f *FS) GetIfChanged(ctx context.Context, key string, have Version) ([]byte, Version, bool, error) {
	b, v, err := f.Get(ctx, key)
	if err != nil {
		return nil, "", false, err
	}
	if have != "" && v == have {
		return nil, v, true, nil
	}
	return b, v, false, nil
}

func (f *FS) Put(ctx context.Context, key string, data []byte) (Version, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return f.write(key, data)
}

func (f *FS) PutIf(ctx context.Context, key string, data []byte, expected Version) (Version, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	unlock, err := f.lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	_, cur, err := f.read(key)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return "", err
	}
	exists := err == nil
	if (expected == "" && exists) || (expected != "" && (!exists || cur != expected)) {
		return "", ErrPreconditionFailed
	}
	return f.write(key, data)
}

func (f *FS) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := f.path(key)
	if err != nil {
		return err
	}
	unlock, err := f.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (f *FS) List(ctx context.Context, prefix string) ([]string, error) {
	base := filepath.Join(f.root, "data")
	var out []string
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		rel, _ := filepath.Rel(base, p)
		if k := filepath.ToSlash(rel); strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}
