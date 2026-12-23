package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"sync"
)

// Memory is an in-process Store, safe for concurrent use.
type Memory struct {
	mu   sync.Mutex
	objs map[string]memObj
}

type memObj struct {
	data []byte
	ver  Version
}

func NewMemory() *Memory { return &Memory{objs: map[string]memObj{}} }

func versionOf(data []byte) Version {
	h := sha256.Sum256(data)
	return Version(hex.EncodeToString(h[:16]))
}

func (m *Memory) Get(ctx context.Context, key string) ([]byte, Version, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return nil, "", ErrNotFound
	}
	return append([]byte(nil), o.data...), o.ver, nil
}

func (m *Memory) GetIfChanged(ctx context.Context, key string, have Version) ([]byte, Version, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[key]
	if !ok {
		return nil, "", false, ErrNotFound
	}
	if have != "" && o.ver == have {
		return nil, o.ver, true, nil
	}
	return append([]byte(nil), o.data...), o.ver, false, nil
}

func (m *Memory) Put(ctx context.Context, key string, data []byte) (Version, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v := versionOf(data)
	m.objs[key] = memObj{append([]byte(nil), data...), v}
	return v, nil
}

func (m *Memory) PutIf(ctx context.Context, key string, data []byte, expected Version) (Version, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.objs[key]
	switch {
	case expected == "" && ok:
		return "", ErrPreconditionFailed
	case expected != "" && (!ok || cur.ver != expected):
		return "", ErrPreconditionFailed
	}
	v := versionOf(data)
	m.objs[key] = memObj{append([]byte(nil), data...), v}
	return v, nil
}

func (m *Memory) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, key)
	return nil
}

func (m *Memory) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.objs {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}
