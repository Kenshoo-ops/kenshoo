package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// MemStore is an in-memory Store. It exists so other packages can test against object storage
// without a network, and it is not used in production.
type MemStore struct {
	// DownloadErr, when set, makes every Download fail with this error.
	DownloadErr error
	// PutErr, when set, makes every PutObject fail with this error.
	PutErr error
	// Clock gives the upload time PutObject records. Nil means time.Now.
	Clock func() time.Time

	mu      sync.Mutex
	objects map[string]memObject
}

type memObject struct {
	obj  Object
	data []byte
}

// NewMemStore returns an empty MemStore.
func NewMemStore() *MemStore {
	return &MemStore{objects: make(map[string]memObject)}
}

// Put stores data under key with the given modification time.
func (m *MemStore) Put(key string, data []byte, modified time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = memObject{
		obj:  Object{Key: key, Size: int64(len(data)), LastModified: modified},
		data: data,
	}
}

// SetReportedSize changes the size a stored object claims to have, without changing its data.
// Tests use it to simulate a truncated or corrupted upload.
func (m *MemStore) SetReportedSize(key string, size int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o := m.objects[key]
	o.obj.Size = size
	m.objects[key] = o
}

// Latest returns the newest object whose key starts with prefix and ends with suffix
// (any key if suffix is empty), or ErrNoBackup.
func (m *MemStore) Latest(ctx context.Context, prefix, suffix string) (Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var best Object
	found := false
	for _, o := range m.objects {
		if !strings.HasPrefix(o.obj.Key, prefix) || !strings.HasSuffix(o.obj.Key, suffix) {
			continue
		}
		if !found || isNewer(o.obj, best) {
			best, found = o.obj, true
		}
	}
	if !found {
		return Object{}, ErrNoBackup
	}
	return best, nil
}

// Recent summarizes the objects whose key starts with prefix and ends with suffix.
func (m *MemStore) Recent(ctx context.Context, prefix, suffix string, n int) (Listing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var l Listing
	for _, o := range m.objects {
		if strings.HasPrefix(o.obj.Key, prefix) && strings.HasSuffix(o.obj.Key, suffix) {
			l.add(o.obj, n)
		}
	}
	return l, nil
}

// Download writes the object's data to dst.
func (m *MemStore) Download(ctx context.Context, key string, dst io.Writer) error {
	if m.DownloadErr != nil {
		return m.DownloadErr
	}
	m.mu.Lock()
	o, ok := m.objects[key]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("object %q not found", key)
	}
	_, err := io.Copy(dst, bytes.NewReader(o.data))
	return err
}

// PutObject stores data under key. Like a real bucket, it replaces an object with the same key.
func (m *MemStore) PutObject(_ context.Context, key string, data []byte) error {
	if m.PutErr != nil {
		return m.PutErr
	}
	now := time.Now
	if m.Clock != nil {
		now = m.Clock
	}
	m.Put(key, append([]byte(nil), data...), now())
	return nil
}

// Keys returns every key in the store, in no particular order. Tests use it to see what was written.
func (m *MemStore) Keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.objects))
	for k := range m.objects {
		keys = append(keys, k)
	}
	return keys
}

// Data returns the bytes stored under key and whether the key exists.
func (m *MemStore) Data(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objects[key]
	return o.data, ok
}
